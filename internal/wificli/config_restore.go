package wificli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/display"
	"github.com/cavanaug/lancontrol/internal/lanconfig"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func (s *console) restoreConfig(ctx context.Context, req configCopyRequest, cipher *configCipher) error {
	if !s.supportsConfigRestore() {
		return wireless.Unsupported("this access point has no qualified guarded wireless restore path")
	}
	body, err := readWirelessBackup(req.path)
	if err != nil {
		return err
	}
	defer clear(body)
	plan, err := s.previewWirelessConfig(ctx, body, cipher, false)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(s.out, plan.Report); err != nil || plan.Apply == nil {
		return err
	}
	if !req.apply {
		_, err := fmt.Fprintln(s.out, "Preview only; no changes applied.")
		return err
	}
	return plan.Apply(ctx, s.out)
}

func (s *console) supportsConfigRestore() bool {
	_, ok := s.backend.(changeset.Service[wireless.Mutation])
	if policy, declared := s.backend.(interface{ SupportsConfigRestore() bool }); declared && !policy.SupportsConfigRestore() {
		return false
	}
	return ok && s.caps.ChangeSetWrite
}

// Drivers with a narrower file restore contract can bind their own guarded
// plan without extending API change sets to accept restore credentials. Even
// an empty operation list can require native verification of the comparison.
type guardedConfigRestore interface {
	PreviewConfigRestore(context.Context, []changeset.Operation[wireless.Mutation], wireless.RunningConfig) (changeset.Preview, error)
	CommitConfigRestore(context.Context, []changeset.Operation[wireless.Mutation], *changeset.Preview) (changeset.Result, error)
}

// A destination baseline need not be exportable. Drivers may supply a
// separate comparison reader when the guarded plan verifies keys natively.
type restoreConfigReader interface {
	RunningConfigForRestore(context.Context) (wireless.RunningConfig, error)
}

func (s *console) previewWirelessConfig(ctx context.Context, body []byte, cipher *configCipher, unified bool) (lanconfig.Plan, error) {
	var plan lanconfig.Plan
	if s.configuring || s.draft != nil {
		return plan, invalid("finish or abort the configuration session before merging a backup")
	}
	service, ok := s.backend.(changeset.Service[wireless.Mutation])
	reader, canRead := s.runningConfigReader()
	if !ok || !s.supportsConfigRestore() || !canRead {
		return plan, wireless.Unsupported("this access point has no qualified guarded wireless restore path")
	}
	desired, err := parseWirelessBackup(body, cipher)
	if err != nil {
		return plan, err
	}
	read := reader.RunningConfig
	commit := service.CommitChangeSet
	guarded, _ := s.backend.(guardedConfigRestore)
	private, _ := s.backend.(wireless.RunningConfigBackupReader)
	if guarded != nil {
		commit = guarded.CommitConfigRestore
		if restoreReader, ok := s.backend.(restoreConfigReader); ok {
			read = restoreReader.RunningConfigForRestore
		} else if private != nil {
			read = private.RunningConfigForBackup
		}
	}
	if (guarded == nil || private == nil) && slices.ContainsFunc(desired.WLANs, func(w backupWLAN) bool { return w.DefaultVLAN }) {
		return plan, wireless.Unsupported("destination cannot verify a backup WLAN's native default VLAN policy")
	}
	current, err := read(ctx)
	if err != nil {
		return plan, wirelessConfigDriverError(err, unified, "could not read wireless configuration")
	}
	ops, err := backupWLANOperations(desired, current, s.caps)
	if err != nil {
		return plan, err
	}
	if len(ops) == 0 && guarded == nil {
		plan.Report = "No WLAN changes needed.\n"
		return plan, nil
	}
	var preview changeset.Preview
	if guarded == nil {
		preview, err = service.PreviewChangeSet(ctx, ops)
	} else {
		preview, err = guarded.PreviewConfigRestore(ctx, ops, current)
	}
	if err != nil {
		return plan, wirelessConfigDriverError(err, unified, "wireless change set preview failed")
	}
	if len(preview.Steps) != len(ops) || (unified && preview.Baseline == nil) {
		return plan, wireless.OperationFailed("backup preview did not return all WLAN steps and a guarded baseline")
	}
	if len(ops) == 0 {
		plan.Report = "No WLAN changes needed.\n"
		return plan, nil
	}
	var report strings.Builder
	for i, step := range preview.Steps {
		if step.Step != ops[i].Step || (step.Status != "planned" && step.Status != "unchanged") {
			return plan, wireless.OperationFailed("backup preview did not return valid WLAN steps")
		}
		plan.Changed = plan.Changed || step.Status == "planned"
		w := ops[i].Mutation.WLAN
		wlan := display.Value(w.SSID)
		if unified {
			wlan = fmt.Sprintf("WLAN step %d", step.Step)
		}
		bandNames := make([]string, 0, len(w.Bands))
		for _, band := range w.Bands {
			bandNames = append(bandNames, string(band))
		}
		fmt.Fprintf(&report, "%s: %s %s; security %s, band %s, %d credential(s)", step.Status,
			ops[i].Mutation.Operation, wlan, w.Security, strings.Join(bandNames, ","), len(w.Credentials))
		for _, credential := range w.Credentials {
			if vlan := w.EffectiveVLAN(credential); vlan != nil {
				fmt.Fprintf(&report, " VLAN %d", *vlan)
			}
		}
		fmt.Fprintln(&report)
		for _, warning := range step.Warnings {
			fmt.Fprintf(&report, "  Warning: %s\n", display.Value(warning))
		}
	}
	plan.Report = report.String()
	plan.Apply = func(ctx context.Context, out io.Writer) error {
		return commitWirelessConfig(ctx, out, commit, ops, &preview, unified)
	}
	return plan, nil
}

func commitWirelessConfig(ctx context.Context, out io.Writer, commit func(context.Context, []changeset.Operation[wireless.Mutation], *changeset.Preview) (changeset.Result, error), ops []changeset.Operation[wireless.Mutation], preview *changeset.Preview, unified bool) error {
	result, err := commit(ctx, ops, preview)
	if err != nil {
		if unified && result.Attempted {
			return &wireless.Failure{Code: "apply_uncertain", Message: "the WLAN merge outcome is uncertain; reread the access point before retrying"}
		}
		return wirelessConfigDriverError(err, unified, "wireless change set apply failed")
	}
	if len(result.Steps) != len(ops) {
		return wireless.OperationFailed("the WLAN merge outcome is uncertain; reread the access point before retrying")
	}
	for i, step := range result.Steps {
		if step.Step != ops[i].Step || (step.Status != "verified" && (step.Status != "unchanged" || (unified && preview.Steps[i].Status != "unchanged"))) {
			return wireless.OperationFailed("the WLAN merge outcome is uncertain; reread the access point before retrying")
		}
	}
	_, err = fmt.Fprintln(out, "Wireless backup merged; no startup save was requested.")
	return err
}

func wirelessConfigDriverError(err error, unified bool, fallback string) error {
	if !unified {
		return err
	}
	// The typed wireless failure contract explicitly excludes native output
	// and request data. Do not return arbitrary transport/driver errors.
	var failure *wireless.Failure
	if errors.As(err, &failure) {
		return failure
	}
	return wireless.OperationFailed(fallback)
}

func readWirelessBackup(path string) ([]byte, error) {
	failure := invalid("could not read local wireless backup; provide a regular file no larger than 1 MiB")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxRequest {
		return nil, failure
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, failure
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, failure
	}
	body, err := io.ReadAll(io.LimitReader(file, maxRequest+1))
	if err != nil || len(body) > maxRequest {
		clear(body)
		return nil, failure
	}
	return body, nil
}

func backupWLANOperations(desired wirelessBackup, current wireless.RunningConfig, caps wireless.Capabilities) ([]changeset.Operation[wireless.Mutation], error) {
	currentRadios := make(map[wireless.Band][]wireless.RunningRadioConfig, len(current.Radios))
	for _, radio := range current.Radios {
		currentRadios[radio.Band] = append(currentRadios[radio.Band], radio)
	}
	matchedRadios := make(map[wireless.Band]string, len(desired.Radios))
	for _, radio := range desired.Radios {
		matches := currentRadios[radio.Band]
		if len(matches) > 1 {
			return nil, wireless.Conflict("ambiguous_radio", "a backup band matches multiple destination radios")
		}
		if len(matches) == 0 {
			return nil, wireless.Unsupported("a backup band has no matching destination radio")
		}
		match := matches[0]
		matchedRadios[radio.Band], match.ID = match.ID, ""
		if !reflect.DeepEqual(radio, match) {
			return nil, wireless.Unsupported("radio settings in this backup must already match the destination; wireless copy only merges qualified WLAN settings")
		}
	}
	existing := make(map[string][]wireless.RunningWLANConfig, len(current.WLANs))
	currentBands := make(map[string]wireless.Band, len(current.Radios))
	for _, radio := range current.Radios {
		currentBands[radio.ID] = radio.Band
	}
	for _, wlan := range current.WLANs {
		existing[wlan.SSID] = append(existing[wlan.SSID], wlan)
	}
	var ops []changeset.Operation[wireless.Mutation]
	for _, entry := range desired.WLANs {
		matches := existing[entry.SSID]
		for _, band := range entry.Bands {
			if matchedRadios[band] == "" {
				return nil, wireless.Conflict("ambiguous_wlan", "a backup WLAN does not uniquely match the destination radio")
			}
		}
		seen := make(map[wireless.Band]bool, len(matches))
		for i, match := range matches {
			band := currentBands[match.RadioID]
			if band == "" || seen[band] || i != 0 && !sameNativeWLAN(matches[0], match) {
				return nil, wireless.Conflict("ambiguous_wlan", "a backup WLAN matches multiple destination profiles")
			}
			seen[band] = true
		}
		if len(matches) != 0 && !slices.ContainsFunc(entry.Bands, func(b wireless.Band) bool { return seen[b] }) {
			return nil, wireless.Conflict("ambiguous_wlan", "a backup WLAN does not share a band with the destination profile")
		}
		if entry.DefaultVLAN {
			if len(matches) == 0 || len(seen) != len(entry.Bands) || slices.ContainsFunc(entry.Bands, func(b wireless.Band) bool { return !seen[b] }) ||
				!matches[0].DefaultVLAN || matches[0].VLAN != nil || len(matches[0].Networks) != 0 || matches[0].Security != entry.Security || matches[0].NativeSecurity != "" ||
				!matches[0].CredentialPolicyKnown || matches[0].PPSK || len(matches[0].Credentials) != 1 || len(entry.Credentials) != 1 ||
				matches[0].Credentials[0].VLAN != nil || matches[0].Credentials[0].Passphrase != entry.Credentials[0].Passphrase {
				return nil, wireless.Conflict("default_vlan_wlan_mismatch", "a native default-VLAN WLAN in the backup must exactly match the destination")
			}
			continue
		}
		if len(entry.Credentials) == 0 {
			if len(matches) == 0 || len(seen) != len(entry.Bands) || slices.ContainsFunc(entry.Bands, func(b wireless.Band) bool { return !seen[b] }) ||
				!matches[0].CredentialPolicyKnown || matches[0].CredentialCount == nil || *matches[0].CredentialCount != 0 ||
				matches[0].Security != entry.Security || matches[0].NativeSecurity != "" || !reflect.DeepEqual(matches[0].VLAN, entry.VLAN) ||
				!slices.Equal(slices.Sorted(slices.Values(matches[0].Networks)), slices.Sorted(slices.Values(entry.Networks))) {
				return nil, wireless.Unsupported("a WLAN without a qualified personal credential can only be checked for an exact match")
			}
			continue
		}
		w := backupDesiredWLAN(entry.RunningWLANConfig, entry.Bands)
		mutation := wireless.Mutation{Version: 1, Operation: wireless.CreateWLAN, WLAN: &w}
		if len(matches) != 0 {
			mutation.Operation, mutation.SSID = wireless.UpdateWLAN, w.SSID
		}
		if err := mutation.Validate(); err != nil {
			return nil, err
		}
		if err := mutation.CheckCapabilities(caps); err != nil {
			return nil, err
		}
		ops = append(ops, changeset.Operation[wireless.Mutation]{Step: len(ops) + 1, Mutation: mutation})
	}
	return ops, nil
}

func backupDesiredWLAN(entry wireless.RunningWLANConfig, bands []wireless.Band) wireless.WLAN {
	// VLAN is the portable attachment selector. The named network is an
	// observation; the destination driver validates and resolves the VLAN.
	w := wireless.WLAN{SSID: entry.SSID, Security: entry.Security, Bands: slices.Clone(bands), VLAN: entry.VLAN}
	for _, key := range entry.Credentials {
		w.Credentials = append(w.Credentials, wireless.Credential{Passphrase: key.Passphrase, VLAN: key.VLAN})
	}
	return w
}
