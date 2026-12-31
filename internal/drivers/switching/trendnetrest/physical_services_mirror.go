package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const mirrorPath = "/api/mirroring"

type nativeMirror struct {
	ID                 int          `json:"id"`
	Enabled            *bool        `json:"sessionState"`
	DestinationPort    *json.Number `json:"destPort,omitempty"`
	DestinationIngress *bool        `json:"ingressState,omitempty"`
	RXSourcePorts      *string      `json:"srcRxPorts,omitempty"`
	TXSourcePorts      *string      `json:"srcTxPorts,omitempty"`
}

type mirrorTable struct {
	native   []nativeMirror
	sessions []switches.MirrorSession
}

func (d *device) PortMirroring(ctx context.Context) ([]switches.MirrorSession, error) {
	table, err := d.readMirrorTable(ctx)
	return table.sessions, err
}

func (d *device) readMirrorTable(ctx context.Context) (mirrorTable, error) {
	board, err := d.physicalBoard(ctx)
	if err != nil {
		return mirrorTable{}, err
	}
	if !board.supportsMirroring() {
		return mirrorTable{}, switches.ErrUnsupported
	}
	var reply struct {
		Rows []nativeMirror `json:"mirrorConfs"`
	}
	if err := d.get(ctx, mirrorPath, &reply); err != nil {
		return mirrorTable{}, err
	}
	if len(reply.Rows) != board.MirrorSessions {
		return mirrorTable{}, errors.New("TRENDnet mirror table does not match the board's session count")
	}
	table := mirrorTable{
		native:   make([]nativeMirror, len(reply.Rows)),
		sessions: make([]switches.MirrorSession, len(reply.Rows)),
	}
	for _, row := range reply.Rows {
		if row.ID < 1 || row.ID > len(reply.Rows) || table.sessions[row.ID-1].ID != 0 {
			return mirrorTable{}, errors.New("TRENDnet mirror table contains an invalid or duplicate session ID")
		}
		session, err := d.profile.decodeMirror(row)
		if err != nil {
			return mirrorTable{}, fmt.Errorf("TRENDnet mirror session %d: %w", row.ID, err)
		}
		table.native[row.ID-1], table.sessions[row.ID-1] = row, session
	}
	return table, nil
}

func (p profile) decodeMirror(row nativeMirror) (switches.MirrorSession, error) {
	if row.Enabled == nil || row.DestinationIngress == nil || row.RXSourcePorts == nil || row.TXSourcePorts == nil {
		return switches.MirrorSession{}, errors.New("configuration is incomplete")
	}
	session := switches.MirrorSession{ID: row.ID, Enabled: *row.Enabled, DestinationIngress: *row.DestinationIngress}
	if row.DestinationPort != nil && row.DestinationPort.String() != "0" {
		session.DestinationPort = row.DestinationPort.String()
	}
	rx, errRX := p.vlanMembers(*row.RXSourcePorts, p.portSet())
	tx, errTX := p.vlanMembers(*row.TXSourcePorts, p.portSet())
	if errRX != nil || errTX != nil {
		return switches.MirrorSession{}, errors.New("invalid RX or TX source list")
	}
	session.RXSourcePorts, session.TXSourcePorts = p.orderedPorts(rx), p.orderedPorts(tx)
	if err := p.validateMirrorSession(session); err != nil {
		return switches.MirrorSession{}, fmt.Errorf("invalid running configuration: %v", err)
	}
	return session, nil
}

func (p profile) validateMirrorSession(session switches.MirrorSession) error {
	sources := len(session.RXSourcePorts) + len(session.TXSourcePorts)
	if !session.Enabled {
		if session.DestinationPort != "" || session.DestinationIngress || sources != 0 {
			return fmt.Errorf("%w: disabled mirror session must have an empty configuration", switches.ErrInvalidRequest)
		}
		return nil
	}
	dest := p.portNumber(session.DestinationPort)
	if dest == 0 || dest > p.physicalPorts || sources == 0 {
		return fmt.Errorf("%w: enabled mirroring needs a physical destination and at least one source", switches.ErrInvalidRequest)
	}
	for _, ports := range [][]string{session.RXSourcePorts, session.TXSourcePorts} {
		seen := p.portSet()
		for _, port := range ports {
			number := p.portNumber(port)
			if number == 0 || number == dest || seen[number] {
				return fmt.Errorf("%w: invalid, duplicate, or destination port %q in mirror sources", switches.ErrInvalidRequest, port)
			}
			seen[number] = true
		}
	}
	return nil
}

func mirrorPorts(session switches.MirrorSession) []string {
	if !session.Enabled {
		return nil
	}
	ports := []string{session.DestinationPort}
	ports = append(ports, session.RXSourcePorts...)
	return append(ports, session.TXSourcePorts...)
}

func (p profile) overlayMirror(before switches.MirrorSession, intent switches.MirrorIntent) (switches.MirrorSession, error) {
	after := before
	if intent.Enabled != nil && !*intent.Enabled {
		return switches.MirrorSession{ID: before.ID, RXSourcePorts: []string{}, TXSourcePorts: []string{}}, nil
	}
	if intent.Enabled != nil {
		after.Enabled = *intent.Enabled
	}
	if intent.DestinationPort != nil {
		after.DestinationPort = *intent.DestinationPort
	}
	if intent.DestinationIngress != nil {
		after.DestinationIngress = *intent.DestinationIngress
	}
	if intent.RXSourcePorts != nil {
		after.RXSourcePorts = p.orderedPorts(append([]string{}, (*intent.RXSourcePorts)...))
	}
	if intent.TXSourcePorts != nil {
		after.TXSourcePorts = p.orderedPorts(append([]string{}, (*intent.TXSourcePorts)...))
	}
	return after, p.validateMirrorSession(after)
}

func mirrorPatchRows(table mirrorTable, after switches.MirrorSession) []nativeMirror {
	rows := slices.Clone(table.native)
	before := table.sessions[after.ID-1]
	if after.Enabled {
		row := &rows[after.ID-1]
		row.Enabled = &after.Enabled
		dest := json.Number(after.DestinationPort)
		row.DestinationPort, row.DestinationIngress = &dest, &after.DestinationIngress
		if !slices.Equal(before.RXSourcePorts, after.RXSourcePorts) {
			rx := strings.Join(after.RXSourcePorts, ",")
			row.RXSourcePorts = &rx
		}
		if !slices.Equal(before.TXSourcePorts, after.TXSourcePorts) {
			tx := strings.Join(after.TXSourcePorts, ",")
			row.TXSourcePorts = &tx
		}
	}
	for i, row := range rows {
		if !*row.Enabled || (row.ID == after.ID && !after.Enabled) {
			disabled := false
			rows[i] = nativeMirror{ID: row.ID, Enabled: &disabled}
		}
	}
	return rows
}

func (d *device) canWriteMirroring(ctx context.Context) bool {
	// The matched 3102, 3524 and 7124 stock UIs all PATCH the full mirror
	// table, using an ID-only reset for disabled sessions.
	return d.hasStockLayer2Reads() && d.layer2DraftWrites && d.mac != "" && !webmgmt.VerifiedOnly(ctx)
}

func (d *device) SetPortMirroring(ctx context.Context, intent switches.MirrorIntent, apply bool) (switches.Result, error) {
	if !d.canWriteMirroring(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkWriteIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	table, err := d.readMirrorTable(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.ID > len(table.sessions) {
		return switches.Result{}, switches.ErrNotFound
	}
	before := table.sessions[intent.ID-1]
	if intent.Expected != nil && !before.Equal(*intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: staged TRENDnet mirror session changed", switches.ErrConflict)
	}
	after, err := d.profile.overlayMirror(before, intent)
	if err != nil {
		return switches.Result{}, err
	}
	result := switches.Result{Changed: !before.Equal(after), Before: before, After: after}
	if !result.Changed {
		return result, nil
	}
	for _, sibling := range table.sessions {
		if sibling.ID == after.ID {
			continue
		}
		siblingPorts := mirrorPorts(sibling)
		for _, port := range mirrorPorts(after) {
			if slices.Contains(siblingPorts, port) {
				return switches.Result{}, fmt.Errorf("%w: TRENDnet mirror port %s is assigned to session %d", switches.ErrConflict, port, sibling.ID)
			}
		}
	}
	// Native LAG mirror sources can be read and preserved on other rows, but
	// checkPorts refuses changes involving a logical source or a LAG member.
	affected := append(mirrorPorts(before), mirrorPorts(after)...)
	affected = slices.Compact(d.profile.orderedPorts(affected))
	guard, err := d.physicalWriteState(ctx, affected)
	if err != nil {
		return switches.Result{}, err
	}
	if !apply {
		return result, nil
	}
	latest, err := d.readMirrorTable(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !slices.EqualFunc(table.sessions, latest.sessions, switches.MirrorSession.Equal) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet mirror table changed before apply", switches.ErrConflict)
	}
	fresh, err := d.physicalWriteState(ctx, affected)
	if err != nil {
		return switches.Result{}, err
	}
	if !guard.equalConfig(fresh) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet protected configuration changed before mirroring apply", switches.ErrConflict)
	}
	if err := d.patchConfig(ctx, mirrorPath, mirrorPatchRows(latest, after)); err != nil {
		return switches.Result{}, err
	}
	latest.sessions[intent.ID-1] = after
	actual, err := d.readMirrorTable(ctx)
	if err != nil || !slices.EqualFunc(actual.sessions, latest.sessions, switches.MirrorSession.Equal) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet mirror table could not be verified", switches.ErrApplyUncertain)
	}
	fresh, err = d.physicalWriteState(ctx, affected)
	if err != nil || !guard.equalConfig(fresh) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet mirroring port state could not be verified", switches.ErrApplyUncertain)
	}
	return result, nil
}
