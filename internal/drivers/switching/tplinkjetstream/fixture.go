package tplinkjetstream

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const maxFixtureResponse = 4 << 20

// OpenFixture opens the required inventory tables and any diagnostic tables
// present in a local demo capture. It reads only
// regular files of at most 4 MiB each and never writes to the directory.
// The resulting draft connection owns its in-memory state until Close.
func OpenFixture(ctx context.Context, directory string) (*switches.Connection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if webmgmt.VerifiedOnly(ctx) {
		return nil, fmt.Errorf("%w: --verified-only excludes JetStream fixtures", switches.ErrUnsupported)
	}
	if !filepath.IsAbs(directory) {
		return nil, fmt.Errorf("%w: TP-Link fixture directory must be absolute", switches.ErrInvalidRequest)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, fmt.Errorf("open TP-Link fixture directory: %w", err)
	}
	defer root.Close()

	var data Responses
	for _, file := range []struct {
		name string
		data *[]byte
	}{
		{"systemSummaryConfig.json", &data.SystemSummary},
		{"port.json", &data.Ports},
		{"swtPortCfg.json", &data.PortConfig},
		{"vlanPortCfg.json", &data.PortVLANs},
		{"vlanCfg.json", &data.VLANs},
		{"swtLagTableCfg.json", &data.LAGs},
		{"interface.json", &data.IPv4Interfaces},
	} {
		*file.data, err = readFixtureFile(ctx, root, file.name)
		if err != nil {
			return nil, fmt.Errorf("read TP-Link fixture %s: %w", file.name, err)
		}
	}
	state, err := decodeState(data)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	diagnostics, err := loadFixtureDiagnostics(ctx, root, state.profile)
	if err != nil {
		return nil, err
	}
	syslog, err := loadFixtureSyslog(ctx, root)
	if err != nil {
		return nil, err
	}
	mirror, err := loadFixtureMirroring(ctx, root, state.profile)
	if err != nil {
		return nil, err
	}
	d := &fixtureSession{identity: state.profile.identity(state.boot), responses: data, diagnostics: diagnostics, syslog: syslog, mirror: mirror}
	d.replay.read = d.read
	d.replay.send = d.write
	conn := &switches.Connection{
		Session:  d,
		Family:   "TP-Link JetStream local fixture",
		Draft:    true,
		Services: switches.Services{Inventory: d, VLAN: d, PortVLAN: d, Status: d, SystemInfoRead: d},
	}
	d.bindDiagnostics(conn)
	if syslog != nil {
		conn.SyslogRead = d
	}
	if mirror != nil {
		conn.MirroringRead = d
	}
	conn.VLANWrite, conn.InterfaceWrite = &d.replay, &d.replay
	conn.ChangeSet = &d.replay
	conn.ConfigCopyWrites = switches.CopyVLAN | switches.CopyPortPVID | switches.CopyPortAdmission | switches.CopyPortAdmin | switches.CopyPortDescription
	if state.profile.eosTrunkQualified() {
		conn.TrunkVLANRead, conn.TrunkVLANChangeSet = d, true
	}
	conn.PortEdit = fixturePortEditor{session: d}
	conn.BindStagedEdits()
	return conn, nil
}

type fixtureReader struct {
	ctx context.Context
	r   io.Reader
}

func (r fixtureReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func readFixtureFile(ctx context.Context, root *os.Root, name string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular file")
	}
	// Open without following a replacement link, then validate the opened handle.
	file, err := root.OpenFile(name, os.O_RDONLY|fixtureOpenFlags, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular file")
	}
	if info.Size() > maxFixtureResponse {
		return nil, fmt.Errorf("file exceeds %d bytes", maxFixtureResponse)
	}
	data, err := io.ReadAll(io.LimitReader(fixtureReader{ctx, file}, maxFixtureResponse+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFixtureResponse {
		return nil, fmt.Errorf("file exceeds %d bytes", maxFixtureResponse)
	}
	return data, ctx.Err()
}

type fixtureSession struct {
	identity    switches.Identity
	snapshots   readsnapshot.Cache
	replay      replayMutator
	diagnostics fixtureDiagnostics
	syslog      *switches.SyslogConfig
	mirror      []switches.MirrorSession

	// The replay lock guards responses and closed, including for typed reads.
	responses Responses
	closed    bool
}

func (s *fixtureSession) Identity() switches.Identity { return s.identity }

func (s *fixtureSession) Close() {
	s.replay.mu.Lock()
	defer s.replay.mu.Unlock()
	s.closed = true
	s.responses = Responses{}
	s.snapshots.Invalidate()
}

func (s *fixtureSession) read(context.Context) (Responses, error) {
	if s.closed {
		return Responses{}, switches.ErrSessionExpired
	}
	return s.responses, nil
}

func (s *fixtureSession) write(ctx context.Context, req replayRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	defer s.snapshots.Invalidate()
	next, err := applyReplayRequest(s.responses, req)
	if err != nil {
		return err
	}
	s.responses = next
	return nil
}

var inventorySnapshot = readsnapshot.NewKey[snapshotState]("inventory")

func (s *fixtureSession) snapshot(ctx context.Context) (snapshotState, error) {
	s.replay.mu.Lock()
	defer s.replay.mu.Unlock()
	return readsnapshot.Get(ctx, &s.snapshots, inventorySnapshot, 0, s.replay.snapshot)
}

func (s *fixtureSession) Inventory(ctx context.Context) (switches.Inventory, error) {
	state, err := s.snapshot(ctx)
	if err != nil {
		return switches.Inventory{}, err
	}
	return state.inventory(), nil
}

func (s *fixtureSession) VLANs(ctx context.Context) ([]switches.VLAN, error) {
	state, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return state.sortedVLANs(), nil
}

func (s *fixtureSession) PortVLANs(ctx context.Context) ([]switches.PortVLAN, error) {
	state, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]switches.PortVLAN, 0, state.profile.ports())
	for i := 1; i <= state.profile.ports(); i++ {
		port := portLabel(i)
		rows = append(rows, state.ports[port].portVLAN(port))
	}
	return rows, nil
}

func (s *fixtureSession) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	state, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]switches.PortStatus, 0, state.profile.ports())
	for i := 1; i <= state.profile.ports(); i++ {
		port := portLabel(i)
		rows = append(rows, state.ports[port].status(port))
	}
	return rows, nil
}
