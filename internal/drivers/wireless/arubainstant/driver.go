// Package arubainstant implements the exact Aruba AP-515 Instant SSH profile.
package arubainstant

import (
	"context"
	"regexp"
	"strings"
	"sync"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/transport/sshmgmt"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const (
	showVersion = "show version"
	showMode    = "show swarm mode"
	showAPs     = "show aps"
	showNetwork = "show network"
	showBSS     = "show ap bss-table"
)

var (
	versionRE = regexp.MustCompile(`(?m)^AOS-8 \(MODEL: 515\), Version 8\.13\.2\.0 LSR[\t ]*$`)
	buildRE   = regexp.MustCompile(`(?m)^Compiled on [^\n]+ \(build 95415\) by [^\n]+$`)
	modeRE    = regexp.MustCompile(`(?im)^Swarm Mode\s*:[\t ]*([^\n]+)$`)
)

type session interface {
	sshmgmt.Commander
	Close()
}

type AP struct {
	ssh          session
	mu           sync.Mutex
	id           wireless.Device
	serial       string
	mode         string
	verifiedOnly bool
	closed       bool
	snapshots    readsnapshot.Cache
}

func (ap *AP) command(ctx context.Context, description, native string) (string, error) {
	return ap.ssh.Command(ctx, description, native)
}

func qualify(ctx context.Context, ssh session, verifiedOnly bool) (_ *AP, err error) {
	defer func() {
		if err != nil {
			ssh.Close()
		}
	}()
	out, err := ssh.Command(ctx, "Identify device", showVersion)
	if err != nil {
		return nil, err
	}
	if !versionRE.MatchString(out) || !buildRE.MatchString(out) {
		return nil, wireless.Unsupported("unsupported Aruba Instant model or firmware build")
	}
	ap := &AP{ssh: ssh, id: wireless.Device{Vendor: "Aruba", Model: "AP-515", Firmware: "8.13.2.0 LSR (build 95415)"}, verifiedOnly: verifiedOnly}
	ap.mode, err = readMode(ctx, ssh)
	if err != nil {
		return nil, err
	}
	if ap.mode == "Standalone" {
		inventory, err := ap.command(ctx, "Read AP identity", showAPs)
		if err != nil {
			return nil, err
		}
		local, err := parseLocalAP(inventory)
		if err != nil {
			return nil, err
		}
		ap.id.Hostname = local.name
		ap.serial = local.serial
		// The shell can reuse initial admission for its first ports pane.
		if _, err := readsnapshot.Get(ctx, &ap.snapshots, memberSnapshot, 0, func(context.Context) (localAP, error) { return local, nil }); err != nil {
			return nil, err
		}
	}
	return ap, nil
}

func readMode(ctx context.Context, ssh session) (string, error) {
	out, err := ssh.Command(ctx, "Read operating mode", showMode)
	if err != nil {
		return "", err
	}
	matches := modeRE.FindAllStringSubmatch(out, -1)
	if len(matches) == 1 {
		switch strings.ToLower(strings.TrimSpace(matches[0][1])) {
		case "standalone", "stand alone", "stand-alone":
			return "Standalone", nil
		case "cluster":
			return "Cluster", nil
		case "single ap", "single-ap":
			return "Single AP", nil
		}
	}
	return "", wireless.Unsupported("Aruba Instant did not report a recognized operating mode")
}

func (ap *AP) Device(context.Context) (wireless.Device, error) { return ap.id, nil }
func (ap *AP) OperatingMode() string                           { return ap.mode }
func (ap *AP) Close() {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	ap.closed = true
	ap.snapshots.Invalidate()
	ap.ssh.Close()
}

func (ap *AP) OperatingModeRestriction() string {
	if ap.mode != "Standalone" {
		return "Aruba Instant " + ap.mode + " mode supports identity diagnostics only"
	}
	return ""
}

func (ap *AP) Capabilities(context.Context) (wireless.Capabilities, error) {
	caps := wireless.Capabilities{Bands: []wireless.Band{}}
	if ap.OperatingModeRestriction() == "" {
		caps.Bands = []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}
		caps.Radios, caps.WLANs = true, true
		caps.Clients, caps.Neighbors, caps.Regulatory = true, true, true
		caps.Survey = true
		// These are coarse API capabilities. Local MPSK is draft and only
		// its guarded create operation admits per-credential VLANs.
		caps.WLANWrite = true
		caps.ChangeSetWrite = true
		caps.PPSK, caps.CredentialVLAN = !ap.verifiedOnly, !ap.verifiedOnly
	}
	return caps, nil
}

func (ap *AP) localInventory(ctx context.Context) (localAP, error) {
	if reason := ap.OperatingModeRestriction(); reason != "" {
		return localAP{}, wireless.Unsupported(reason)
	}
	mode, err := readMode(ctx, ap.ssh)
	if err != nil {
		return localAP{}, err
	}
	if mode != ap.mode {
		return localAP{}, wireless.Unsupported("Aruba Instant mode changed to " + mode + "; reconnect")
	}
	raw, err := ap.command(ctx, "Read AP inventory", showAPs)
	if err != nil {
		return localAP{}, err
	}
	member, err := parseLocalAP(raw)
	if err != nil {
		return localAP{}, err
	}
	if member.name != ap.id.Hostname {
		return localAP{}, wireless.OperationFailed("Aruba Instant AP identity changed; reconnect")
	}
	return member, nil
}

func (ap *AP) inventory(ctx context.Context) (localAP, []activeBSS, error) {
	member, err := ap.displayMember(ctx)
	if err != nil {
		return localAP{}, nil, err
	}
	bsses, err := readsnapshot.Get(ctx, &ap.snapshots, bssSnapshot, 0, func(ctx context.Context) ([]activeBSS, error) {
		raw, err := ap.command(ctx, "Read BSS inventory", showBSS)
		if err != nil {
			return nil, err
		}
		return parseBSS(raw, member)
	})
	return member, bsses, err
}

func (ap *AP) Radios(ctx context.Context) ([]wireless.Radio, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	member, bsses, err := ap.inventory(ctx)
	if err != nil {
		return nil, err
	}
	radios, err := member.radios(bsses)
	if err != nil {
		return nil, err
	}
	auto := ap.runningAutoChannels(ctx, member)
	for i := range radios {
		if auto[radios[i].Band] {
			radios[i].Config.Channel = "auto"
		}
	}
	return radios, nil
}

func (ap *AP) WLANs(ctx context.Context) ([]wireless.WLANState, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	_, bsses, err := ap.inventory(ctx)
	if err != nil {
		return nil, err
	}
	raw, err := ap.command(ctx, "List WLANs", showNetwork)
	if err != nil {
		return nil, err
	}
	wlans, err := parseNetworks(raw, bsses)
	if err != nil {
		return nil, err
	}
	ap.appendWLANVLANInventory(ctx, raw, wlans)
	return wlans, ctx.Err()
}
