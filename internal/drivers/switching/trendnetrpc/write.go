package trendnetrpc

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
)

// VLANIntent omits membership sets with nil pointers. A pointer to an empty
// set explicitly clears that membership.
type VLANIntent struct {
	ID               int
	Name             string
	Tagged, Untagged *[]int
	Expected         *VLAN // ID zero represents an absent VLAN.
}

type InterfaceIntent struct {
	Port              int
	PVID              *int
	Description       *string
	Enabled           *bool
	Admission         *string
	ExpectedPVID      *int
	ExpectedAdmission *string
}

// Transition describes one native row before and after a proposed or verified
// change. A nil row means the resource does not exist.
type Transition[T any] struct {
	Changed       bool
	Before, After *T
}

var (
	ErrInvalidIntent = errors.New("invalid TRENDnet write intent")
	ErrNotFound      = errors.New("TRENDnet resource not found")
	ErrConflict      = errors.New("TRENDnet write conflict")
)

const stateDir = ".local/state/trendnet"

// An IP address is used as the lock key so the provider and the Python
// driver coordinate writes to the same switch on this controller.
func (c *Client) change(ctx context.Context, apply bool, operation func(*session, State) error) error {
	return c.withWriteSession(ctx, apply, func(s *session) error {
		before, err := s.read(ctx)
		if err != nil {
			return err
		}
		return operation(s, before)
	})
}

func (c *Client) withWriteSession(ctx context.Context, apply bool, operation func(*session) error) error {
	address, err := netip.ParseAddr(c.origin.Hostname())
	if err != nil || address.Zone() != "" {
		return fmt.Errorf("%w: use a literal management IP for TRENDnet writes so all clients share the switch lock", ErrInvalidIntent)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if apply {
		lock, err := writeLock(address)
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	s, err := c.login(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	if _, err := s.identify(ctx); err != nil {
		return err
	}
	if err := s.checkWriteProfile(); err != nil {
		return err
	}
	return operation(s)
}

func writeLock(address netip.Addr) (*os.File, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, errors.New("could not locate the TRENDnet write lock")
	}
	dir := filepath.Join(home, stateDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, errors.New("could not create the TRENDnet write lock directory")
	}
	lock, err := os.OpenFile(filepath.Join(dir, address.Unmap().String()+".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, errors.New("could not open the TRENDnet write lock")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: another local TRENDnet apply is in progress", ErrConflict)
		}
		return nil, errors.New("could not acquire the TRENDnet write lock")
	}
	return lock, nil
}

func (c *Client) SetVLAN(ctx context.Context, input VLANIntent, create bool) (VLAN, error) {
	if !validVID(input.ID) || !printable(input.Name, 1, 32) {
		return VLAN{}, errors.New("VLAN ID must be 1–4094 and name must be 1–32 printable ASCII characters")
	}
	action := "update"
	if create {
		action = "create"
	}
	result, err := c.ChangeVLAN(ctx, input, action, true)
	if err != nil {
		return VLAN{}, err
	}
	return *result.After, nil
}

// ChangeVLAN previews or applies one VLAN edit with identical switch-side
// validation. An empty Name on update means preserve the current name.
func (c *Client) ChangeVLAN(ctx context.Context, input VLANIntent, action string, apply bool) (Transition[VLAN], error) {
	var result Transition[VLAN]
	if action == "delete" {
		return c.changeDeleteVLAN(ctx, input.ID, apply, input.Expected)
	}
	create := action == "create"
	if !create && action != "update" {
		return result, ErrInvalidIntent
	}
	if !validVID(input.ID) || (create || input.Name != "") && !printable(input.Name, 1, 32) {
		return result, fmt.Errorf("%w: VLAN ID must be 1–4094 and name must be 1–32 printable ASCII characters", ErrInvalidIntent)
	}
	err := c.change(ctx, apply, func(s *session, before State) error {
		old, present := before.VLANs[input.ID]
		if input.Expected != nil && !vlanEqual(old, *input.Expected) {
			return fmt.Errorf("%w: staged VLAN changed; abort and restage", ErrConflict)
		}
		if present && create {
			return fmt.Errorf("%w: VLAN already exists; import it instead of creating it", ErrConflict)
		}
		if !present && !create {
			return fmt.Errorf("%w: VLAN no longer exists; refresh before applying", ErrNotFound)
		}
		name := input.Name
		if name == "" {
			name = old.Name
		}
		if input.ID == 1 && old.Name != name {
			return fmt.Errorf("%w: the default VLAN cannot be renamed", ErrConflict)
		}
		desired := VLAN{ID: input.ID, Name: name, Tagged: old.Tagged, Untagged: old.Untagged}
		if input.Tagged != nil {
			desired.Tagged = slices.Clone(*input.Tagged)
			slices.Sort(desired.Tagged)
		}
		if input.Untagged != nil {
			desired.Untagged = slices.Clone(*input.Untagged)
			slices.Sort(desired.Untagged)
		}
		if err := s.profile.validateMembers(desired); err != nil {
			return err
		}
		if present {
			result.Before = &old
		}
		result.Changed, result.After = !vlanEqual(old, desired), &desired
		if !result.Changed {
			return nil
		}
		if !printable(desired.Name, 1, 32) {
			return fmt.Errorf("%w: existing VLAN name cannot be sent in a write", ErrConflict)
		}
		for _, port := range old.Untagged {
			if !slices.Contains(desired.Untagged, port) && before.Interfaces[port].PVID == input.ID {
				return fmt.Errorf("%w: move the PVID on port %d before removing its untagged membership", ErrConflict, port)
			}
		}
		affected := s.profile.changedPorts(old, desired)
		if err := s.preflight(ctx, before, affected); err != nil {
			return err
		}
		if s.profile.draft {
			if err := s.checkVLANBinding(ctx, desired.ID); err != nil {
				return err
			}
		}
		if !apply {
			return nil
		}
		row := map[string]string{
			"dot1qVlanStaticVlanId": strconv.Itoa(desired.ID), "dot1qVlanStaticName": desired.Name,
			"dot1qVlanStaticEgressPorts":   encodePorts(slices.Concat(desired.Tagged, desired.Untagged)),
			"dot1qVlanStaticUntaggedPorts": encodePorts(desired.Untagged),
		}
		// Creating a VLAN takes two BatchPost calls in the stock UI: reserve
		// the ID with CreateVlanAndWait, then set fields with TaggedVLAN_Add.
		if create {
			if err := s.action(ctx, "CreateVlanAndWait", map[string]string{"dot1qVlanStaticVlanId": row["dot1qVlanStaticVlanId"]}, true); err != nil {
				return attempted(err)
			}
			// A reserved ID is invisible to dot1qVlanStaticEntry until Add
			// activates it. Running VLAN and interface state should still
			// match the baseline; recheck link/LAG safety before activation.
			if err := s.checkFresh(ctx, before, affected); err != nil {
				return attempted(fmt.Errorf("VLAN %d may still be reserved but invisible: %w", desired.ID, err))
			}
		}
		action := "TaggedVLAN_Mod"
		if create {
			action = "TaggedVLAN_Add"
		}
		if err := s.action(ctx, action, row, true); err != nil {
			return attempted(err)
		}
		after, err := s.read(ctx)
		if err != nil {
			return attempted(err)
		}
		if !matchesVLANWrite(before, after, old, desired) {
			return attempted(errors.New("VLAN readback diverged from the requested change"))
		}
		verified := after.VLANs[input.ID]
		result.After = &verified
		return nil
	})
	return result, err
}

func (c *Client) DeleteVLAN(ctx context.Context, id int) error {
	_, err := c.changeDeleteVLAN(ctx, id, true, nil)
	return err
}

func (c *Client) changeDeleteVLAN(ctx context.Context, id int, apply bool, expected *VLAN) (Transition[VLAN], error) {
	var result Transition[VLAN]
	if !validVID(id) || id == 1 {
		return result, fmt.Errorf("%w: only non-default VLAN IDs 2–4094 can be deleted", ErrInvalidIntent)
	}
	err := c.change(ctx, apply, func(s *session, before State) error {
		old, exists := before.VLANs[id]
		if expected != nil && !vlanEqual(old, *expected) {
			return fmt.Errorf("%w: staged VLAN changed; abort and restage", ErrConflict)
		}
		if !exists {
			return nil
		}
		for _, port := range before.Interfaces {
			if port.PVID == id {
				return fmt.Errorf("%w: VLAN is still used as a PVID on port %d", ErrConflict, port.Port)
			}
		}
		if err := s.preflight(ctx, before, slices.Concat(old.Tagged, old.Untagged)); err != nil {
			return err
		}
		if err := s.checkVLANBinding(ctx, id); err != nil {
			return err
		}
		result.Changed, result.Before = true, &old
		if !apply {
			return nil
		}
		// Unlike other VLAN actions, TaggedVLAN_Del takes an object, not rows.
		if err := s.action(ctx, "TaggedVLAN_Del", map[string]string{"dot1qVlanStaticVlanId": strconv.Itoa(id)}, false); err != nil {
			return attempted(err)
		}
		delete(before.VLANs, id)
		_, err := s.verify(ctx, before)
		return err
	})
	return result, err
}

func (c *Client) SetInterface(ctx context.Context, in InterfaceIntent) (Interface, error) {
	result, err := c.ChangeInterface(ctx, in, true)
	if err != nil {
		return Interface{}, err
	}
	return *result.After, nil
}

// ChangeInterface previews or applies an update to a fixed hardware port.
func (c *Client) ChangeInterface(ctx context.Context, in InterfaceIntent, apply bool) (Transition[Interface], error) {
	var result Transition[Interface]
	if in.Port < 1 || in.Port > PortCount || in.PVID != nil && !validVID(*in.PVID) ||
		in.Description != nil && !printable(*in.Description, 0, 32) {
		return result, fmt.Errorf("%w: invalid port number, PVID or interface description", ErrInvalidIntent)
	}
	var admissionCode int
	if in.Admission != nil {
		if c.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
			return result, ErrUnsupportedProfile
		}
		admissionCode = slices.Index(frameAdmission[:], *in.Admission)
		if admissionCode < 1 {
			return result, fmt.Errorf("%w: invalid TRENDnet frame admission mode", ErrInvalidIntent)
		}
	}
	err := c.change(ctx, apply, func(s *session, before State) error {
		if !s.profile.validPort(in.Port) {
			return fmt.Errorf("%w: invalid port number", ErrInvalidIntent)
		}
		current := before.Interfaces[in.Port]
		if in.ExpectedPVID != nil && current.PVID != *in.ExpectedPVID {
			return fmt.Errorf("%w: staged PVID changed; abort and restage", ErrConflict)
		}
		if in.ExpectedAdmission != nil && current.Admission != *in.ExpectedAdmission {
			return fmt.Errorf("%w: staged frame admission changed; abort and restage", ErrConflict)
		}
		original := current
		desired := current
		if in.PVID != nil {
			desired.PVID = *in.PVID
		}
		if in.Description != nil {
			desired.Description = *in.Description
		}
		if in.Enabled != nil {
			desired.Enabled = *in.Enabled
		}
		if in.Admission != nil {
			if err := s.qualifyLayer2Chunk(ctx, `"chunk-2d0cc674":"5446a042"`); err != nil {
				return err
			}
			if current.Admission == "" || current.ingressFiltering == 0 {
				return fmt.Errorf("%w: TRENDnet frame admission or ingress filtering cannot be verified", ErrConflict)
			}
			desired.Admission = *in.Admission
		}
		result = Transition[Interface]{Changed: current != desired, Before: &original, After: &desired}
		if !result.Changed {
			return nil
		}
		changesPVID := current.PVID != desired.PVID
		changesAdmission := current.Admission != desired.Admission
		writesVLANPolicy := changesPVID || changesAdmission
		if changesPVID || changesAdmission && desired.Admission != "tagged-only" {
			target, exists := before.VLANs[desired.PVID]
			if !exists {
				return fmt.Errorf("%w: requested PVID VLAN does not exist", ErrNotFound)
			}
			if !slices.Contains(target.Untagged, in.Port) {
				return fmt.Errorf("%w: port must be an untagged member of the requested PVID VLAN", ErrConflict)
			}
		}
		if err := s.preflight(ctx, before, []int{in.Port}); err != nil {
			return err
		}
		writesPhysical := current.Description != desired.Description || current.Enabled != desired.Enabled
		// In a combined change, qualify the later physical write before
		// attempting the port-VLAN write. setPhysical rechecks before sending it.
		if writesPhysical && (!apply || writesVLANPolicy) {
			if _, err := s.physicalFields(ctx, current, desired); err != nil {
				return err
			}
		}
		if !apply {
			return nil
		}
		var verified State
		if writesVLANPolicy {
			rows, err := s.pvids(ctx)
			if err != nil {
				return err
			}
			row := rows[in.Port]
			var livePVID number
			if err := json.Unmarshal(row["dot1qPvid"], &livePVID); err != nil {
				return errors.New("TRENDnet did not return a valid PVID before apply")
			}
			var live Interface
			if err := live.readVLANPolicy(row); err != nil {
				return err
			}
			if int(livePVID) != current.PVID || live.Admission != current.Admission ||
				live.ingressFiltering != current.ingressFiltering {
				return fmt.Errorf("%w: TRENDnet port VLAN policy changed before apply; refresh and start a fresh plan", ErrConflict)
			}
			// TaggedVLAN_PVID needs the native row, preserving its other fields.
			if changesPVID {
				row["dot1qPvid"] = json.RawMessage(strconv.Quote(strconv.Itoa(desired.PVID)))
			}
			if changesAdmission {
				row["dot1qPortAcceptableFrameTypes"] = json.RawMessage(strconv.Quote(strconv.Itoa(admissionCode)))
			}
			row["FuncName"] = json.RawMessage(`"TaggedVLAN_PVID"`)
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.rpc(ctx, "BatchPost", []any{row}, nil); err != nil {
				return attempted(err)
			}
			current.PVID = desired.PVID
			current.Admission = desired.Admission
			before.Interfaces[in.Port] = current
			verified, err = s.verify(ctx, before)
			if err != nil {
				return err
			}
		}
		if current != desired {
			var err error
			verified, err = s.setPhysical(ctx, before, current, desired)
			if err != nil {
				var writeErr *AttemptedError
				if writesVLANPolicy && !errors.As(err, &writeErr) {
					return attempted(err)
				}
				return err
			}
		}
		actual := verified.Interfaces[in.Port]
		result.After = &actual
		return nil
	})
	return result, err
}

func (s *session) setPhysical(ctx context.Context, before State, current, desired Interface) (State, error) {
	if err := s.checkFresh(ctx, before, []int{current.Port}); err != nil {
		return State{}, err
	}
	fields, err := s.physicalFields(ctx, current, desired)
	if err != nil {
		return State{}, err
	}
	if err := s.action(ctx, "Port_Set", fields, true); err != nil {
		return State{}, attempted(err)
	}
	before.Interfaces[current.Port] = desired
	return s.verify(ctx, before)
}

func (s *session) physicalFields(ctx context.Context, current, desired Interface) (map[string]string, error) {
	var rows []struct {
		Port  number          `json:"phyInfIndex"`
		Media string          `json:"phyInfMediaType"`
		Link  json.RawMessage `json:"phyInfLinkStatus"`
	}
	if err := s.fields(ctx, "/iss/specific/phyInfEntry.js", &rows); err != nil {
		return nil, err
	}
	fields := map[string]string{"phyInfIndex": strconv.Itoa(current.Port)}
	for _, row := range rows {
		if int(row.Port) != current.Port {
			continue
		}
		if _, exists := fields["phyInfMediaType"]; exists {
			return nil, errors.New("duplicate native physical port row")
		}
		var link number
		if json.Unmarshal(row.Link, &link) != nil || link != linkDown && link != 1 {
			return nil, fmt.Errorf("%w: port %d link state is unknown", ErrConflict, current.Port)
		}
		if s.profile.draft && row.Media != "1" {
			return nil, errors.New("unexpected media field on TRENDnet writable port")
		}
		fields["phyInfMediaType"] = row.Media
	}
	if fields["phyInfMediaType"] == "" {
		return nil, errors.New("missing native port media field")
	}
	// Port_Set requires the index and media type, plus only changed fields.
	if current.Description != desired.Description {
		fields["phyInfportDescription"] = desired.Description
	}
	if current.Enabled != desired.Enabled {
		fields["phyInfAdminStatus"] = "2"
		if desired.Enabled {
			fields["phyInfAdminStatus"] = "1"
		}
	}
	return fields, nil
}

func (s *session) action(ctx context.Context, name string, fields map[string]string, array bool, timeout ...time.Duration) error {
	fields["FuncName"] = name
	var params any = fields
	if array {
		params = []any{fields}
	}
	if err := s.rpc(ctx, "BatchPost", params, nil, timeout...); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

type AttemptedError struct{ cause error }

func (e *AttemptedError) Error() string {
	return "TRENDnet apply stopped after a write was attempted; inspect running state before retrying: " + e.cause.Error()
}
func (e *AttemptedError) Unwrap() error { return e.cause }
func attempted(err error) error         { return &AttemptedError{cause: err} }

func (s *session) verify(ctx context.Context, expected State) (State, error) {
	after, err := s.read(ctx)
	if err != nil {
		return State{}, attempted(err)
	}
	if !sameConfig(expected, after) {
		return State{}, attempted(errors.New("running state does not match the requested change"))
	}
	return after, nil
}

func (s *session) checkWriteProfile() error {
	if s.profile.draft && !s.profile.draftWrites {
		return ErrUnsupportedProfile
	}
	return nil
}

func (s *session) qualifyWriteUI(ctx context.Context) error {
	if err := s.checkWriteProfile(); err != nil {
		return err
	}
	return s.qualifyWebUI(ctx)
}

func (s *session) qualifyWebUI(ctx context.Context) error {
	_, err := s.webUIPage(ctx)
	return err
}

func (s *session) webUIPage(ctx context.Context) ([]byte, error) {
	page, err := s.client.request(ctx, "/main.html", "", "")
	if err != nil {
		return nil, err
	}
	if !bytes.Contains(page, []byte("/static/js/app.d38fe595.gzip.js")) {
		return nil, fmt.Errorf("%w: unqualified TRENDnet web UI revision", ErrUnsupportedProfile)
	}
	return page, nil
}

func (s *session) preflight(ctx context.Context, before State, ports []int) error {
	if err := s.qualifyWriteUI(ctx); err != nil {
		return err
	}
	if _, err := s.startupBackup(ctx); err != nil {
		return err
	}
	return s.checkFresh(ctx, before, ports)
}

// NativeBackup downloads the currently selected startup slot.
func (c *Client) NativeBackup(ctx context.Context) ([]byte, error) {
	return readQualified(ctx, c, func(s *session) ([]byte, error) {
		if !s.profile.backup {
			return nil, ErrUnsupportedProfile
		}
		return s.startupBackup(ctx)
	})
}

func (s *session) checkVLANBinding(ctx context.Context, id int) error {
	var bindings []struct {
		VLAN number `json:"multiIfIpBindVlanId"`
	}
	// multiIfMainEntry contains VLANs bound to management/L3 interfaces.
	if err := s.get(ctx, "multiIfMainEntry", &bindings); err != nil {
		return err
	}
	if s.profile.draft && len(bindings) == 0 {
		return fmt.Errorf("%w: missing TRENDnet management VLAN bindings", ErrConflict)
	}
	for _, row := range bindings {
		if row.VLAN == 0 || int(row.VLAN) == id || s.profile.draft && !validVID(int(row.VLAN)) {
			return fmt.Errorf("%w: cannot change a VLAN bound to an IP interface or with an unknown binding", ErrConflict)
		}
	}
	return nil
}

func (s *session) startupBackup(ctx context.Context) ([]byte, error) {
	var config struct {
		Slot number `json:"configCurrStartUpConfigID"`
	}
	if err := s.get(ctx, "sysConfig", &config); err != nil {
		return nil, err
	}
	if config.Slot != 1 && config.Slot != 2 {
		return nil, errors.New("unrecognized TRENDnet startup slot")
	}
	// issN.conf is binary; validate the model marker and checksum without
	// persisting or exposing any of its contents.
	image, err := s.client.request(ctx, fmt.Sprintf("/iss%d.conf", config.Slot), url.Values{"Gambit": {s.token}}.Encode(), "")
	if err != nil {
		return nil, err
	}
	if err := validateStartupBackup(image, s.profile.model); err != nil {
		return nil, err
	}
	return image, nil
}

const MaxStartupBackupBytes = maxBody

// ValidateStartupBackup checks the TEG-3284WS model marker and checksum.
func ValidateStartupBackup(image []byte) error {
	return validateStartupBackup(image, Model)
}

func validateStartupBackup(image []byte, model string) error {
	if len(image) > MaxStartupBackupBytes || !validImage(image, model) {
		return errors.New("could not qualify the TRENDnet startup image")
	}
	return nil
}

func (s *session) checkFresh(ctx context.Context, before State, ports []int) error {
	fresh, err := s.freshConfig(ctx, before)
	if err != nil {
		return err
	}
	return s.profile.checkPorts(fresh, ports)
}

func (s *session) freshConfig(ctx context.Context, before State) (State, error) {
	if s.profile.draft {
		if _, err := s.identify(ctx); err != nil {
			return State{}, err
		}
	}
	fresh, err := s.read(ctx)
	if err != nil {
		return State{}, err
	}
	if !sameConfig(before, fresh) {
		return State{}, fmt.Errorf("%w: TRENDnet state changed before apply; refresh and start a fresh plan", ErrConflict)
	}
	return fresh, nil
}

func (p *profile) checkPorts(fresh State, ports []int) error {
	for _, port := range ports {
		if slices.Contains(p.protectedPorts, port) || !fresh.Interfaces[port].LinkKnown ||
			slices.ContainsFunc(fresh.LAGs, func(l LAG) bool { return slices.Contains(l.Members, port) }) {
			return fmt.Errorf("%w: cannot change aggregated or protected port %d or a port with unknown link state", ErrConflict, port)
		}
	}
	return nil
}

func validImage(data []byte, model string) bool {
	if len(data) < 56 || !bytes.HasPrefix(data, []byte(model+"\x00")) {
		return false
	}
	i := bytes.LastIndex(data, []byte("CKSUM:")) + len("CKSUM:")
	if i <= 48 || len(data)-i != 2 && (len(data)-i != 3 || data[len(data)-1] != 0) {
		return false
	}
	var sum uint64
	payload := data[48:i]
	for len(payload) >= 2 {
		sum += uint64(binary.BigEndian.Uint16(payload))
		payload = payload[2:]
	}
	if len(payload) == 1 {
		sum += uint64(payload[0]) << 8
	}
	for sum>>16 != 0 {
		sum = (sum & 0xffff) + sum>>16
	}
	return ^uint16(sum) == binary.BigEndian.Uint16(data[i:])
}

func printable(text string, min, max int) bool {
	if len(text) < min || len(text) > max {
		return false
	}
	for _, r := range text {
		if r < ' ' || r > '~' {
			return false
		}
	}
	return true
}

func (p *profile) validateMembers(vlan VLAN) error {
	seen := make(map[int]bool, len(vlan.Tagged)+len(vlan.Untagged))
	for _, port := range slices.Concat(vlan.Tagged, vlan.Untagged) {
		if !p.validPort(port) || seen[port] {
			return fmt.Errorf("%w: VLAN membership must use unique physical ports 1–%d with no tagged/untagged overlap", ErrInvalidIntent, p.ports)
		}
		seen[port] = true
	}
	return nil
}

func (p *profile) changedPorts(before, after VLAN) []int {
	var ports []int
	for port := 1; port <= p.ports; port++ {
		if slices.Contains(before.Tagged, port) != slices.Contains(after.Tagged, port) ||
			slices.Contains(before.Untagged, port) != slices.Contains(after.Untagged, port) {
			ports = append(ports, port)
		}
	}
	return ports
}

func vlanEqual(a, b VLAN) bool {
	return a.ID == b.ID && a.Name == b.Name && slices.Equal(a.Tagged, b.Tagged) && slices.Equal(a.Untagged, b.Untagged)
}

func sameConfig(a, b State) bool {
	return maps.EqualFunc(a.VLANs, b.VLANs, vlanEqual) &&
		slices.EqualFunc(a.LAGs, b.LAGs, func(x, y LAG) bool {
			return x.ID == y.ID && x.modeCode == y.modeCode && slices.Equal(x.Members, y.Members)
		}) &&
		maps.EqualFunc(a.Interfaces, b.Interfaces, func(x, y Interface) bool {
			x.LinkUp, y.LinkUp = false, false
			x.LinkKnown, y.LinkKnown = false, false
			return x == y
		})
}

func matchesVLANWrite(before, after State, old, desired VLAN) bool {
	before.VLANs[desired.ID] = desired
	for _, port := range desired.Untagged {
		if slices.Contains(old.Untagged, port) {
			continue
		}
		// This firmware may remove earlier untagged membership and move a
		// newly untagged port's PVID to the new VLAN. Permit only those
		// side effects for the ports explicitly added to this VLAN.
		original := before.Interfaces[port]
		if after.Interfaces[port].PVID == desired.ID {
			original.PVID = desired.ID
			before.Interfaces[port] = original
		}
		for id, vlan := range before.VLANs {
			if id != desired.ID && slices.Contains(vlan.Untagged, port) && !slices.Contains(after.VLANs[id].Untagged, port) {
				if after.Interfaces[port].PVID == id {
					return false // A PVID must not lose its untagged membership.
				}
				vlan.Untagged = slices.DeleteFunc(slices.Clone(vlan.Untagged), func(p int) bool { return p == port })
				before.VLANs[id] = vlan
			}
		}
	}
	return sameConfig(before, after)
}
