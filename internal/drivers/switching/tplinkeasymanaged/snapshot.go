// Package tplinkeasymanaged implements draft TP-Link Easy Managed web profiles.
package tplinkeasymanaged

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	family   = "TP-Link Easy Managed"
	infoPage = "sys_SystemInfoRpm.html"
	ipPage   = "sys_Ipsetting.html"
	portPage = "sys_portsetting.html"
	portData = "portCur.xml"
	vlanPage = "vlan_8021q.html"
	vlanData = "vlanEntry.xml"
	maxPage  = 2 << 20
)

type profile struct {
	model, hardware, firmware string
	ports, lags               int
	omadaV2                   bool
}

var tlSG208EProfile = profile{"TL-SG208E", "1.0", "1.0.1 Build 20250609 Rel.75246", 8, 2, false}

var profiles = [...]profile{
	{"TL-SG205E", "1.0", "1.0.1 Build 20250609 Rel.75246", 5, 2, false},
	{"TL-SG205PE", "1.0", "1.0.1 Build 20250609 Rel.75246", 5, 2, false},
	tlSG208EProfile,
	{"TL-SG208PE", "1.0", "1.0.0 Build 20250610 Rel.54994", 8, 2, false},
	{"TL-SG216E", "1.0", "1.0.1 Build 20250609 Rel.76231", 16, 4, false},
	{"ES205G", "2.0", "2.0.0 Build 20260421 Rel.25651", 5, 2, true},
	{"ES208G", "2.0", "2.0.0 Build 20260421 Rel.25651", 8, 2, true},
	{"ES208GP", "2.0", "2.0.0 Build 20260516 Rel.11815", 8, 2, true},
}

func (p profile) identity() switches.Identity {
	return switches.Identity{Brand: "TP-Link", Model: p.model, Hardware: p.hardware, Firmware: p.firmware}
}

type pageReader func(context.Context, string) ([]byte, error)

// OpenSnapshot qualifies a complete local capture and exposes its typed state.
// Only the six named read pages are consumed; no scripts run, and no connection
// to the capture's source is opened. The capture is treated as untrusted input.
func OpenSnapshot(ctx context.Context, files fs.FS) (*switches.Connection, error) {
	if webmgmt.VerifiedOnly(ctx) {
		return nil, switches.ErrUnsupported
	}
	if files == nil {
		return nil, switches.ErrInvalidRequest
	}
	read := func(ctx context.Context, path string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file, err := files.Open(path)
		if err != nil {
			return nil, fmt.Errorf("open TP-Link snapshot page %s: %w", path, err)
		}
		defer file.Close()
		return readPage(file, path)
	}
	summary, err := readSummary(ctx, read)
	if err != nil {
		return nil, err
	}
	qualified, err := summary.qualify()
	if err != nil {
		return nil, err
	}
	state, err := qualified.readState(ctx, read)
	if err != nil {
		return nil, err
	}
	return (&snapshot{profile: qualified, state: state, summary: summary}).connection(), nil
}

func readPage(reader io.Reader, path string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxPage+1))
	if err != nil || len(data) > maxPage {
		return nil, fmt.Errorf("could not read complete TP-Link Easy Managed page %s", path)
	}
	return data, nil
}

func readIdentity(ctx context.Context, read pageReader) (profile, string, error) {
	summary, err := readSummary(ctx, read)
	if err != nil {
		return profile{}, "", err
	}
	p, err := summary.qualify()
	if err != nil {
		return profile{}, "", err
	}
	return p, summary.baseMAC(), nil
}

type systemSummary struct {
	Hardware []string `json:"hardwareStr"`
	Firmware []string `json:"firmwareStr"`
	MAC      []string `json:"macStr"`
	Name     []string `json:"sysnameStr"`
	Serial   []string `json:"serialNum"`
}

func readSummary(ctx context.Context, read pageReader) (systemSummary, error) {
	var summary systemSummary
	page, err := read(ctx, infoPage)
	if err != nil {
		return systemSummary{}, err
	}
	if err := parseData(page, "data_info", &summary); err != nil {
		return systemSummary{}, err
	}
	return summary, nil
}

func (summary systemSummary) qualify() (profile, error) {
	if len(summary.Hardware) != 1 || len(summary.Firmware) != 1 {
		return profile{}, fmt.Errorf("%w: incomplete TP-Link capture identity", switches.ErrUnsupported)
	}
	for _, candidate := range profiles {
		if summary.Hardware[0] != candidate.model+" "+candidate.hardware {
			continue
		}
		id := candidate.identity()
		id.Firmware = summary.Firmware[0]
		if err := id.CheckFirmware(); err != nil {
			return profile{}, err
		}
		if id.Firmware == candidate.firmware {
			return candidate, nil
		}
	}
	return profile{}, fmt.Errorf("%w: unqualified TP-Link capture hardware or firmware", switches.ErrUnsupported)
}

func (summary systemSummary) baseMAC() string {
	if len(summary.MAC) == 1 {
		if parsed, err := net.ParseMAC(summary.MAC[0]); err == nil && len(parsed) == 6 &&
			parsed[0]&1 == 0 && parsed.String() != "00:00:00:00:00:00" {
			return parsed.String()
		}
	}
	return ""
}

func (summary systemSummary) systemInfo() switches.SystemInfo {
	info := switches.SystemInfo{BaseMAC: summary.baseMAC()}
	if len(summary.Name) == 1 {
		name := summary.Name[0]
		info.Settings = &switches.SystemSettings{Name: &name}
	}
	if len(summary.Serial) == 1 {
		info.SerialNumber = summary.Serial[0]
	}
	return info
}

type snapshot struct {
	profile profile
	state   state
	summary systemSummary
}

func (s *snapshot) Identity() switches.Identity {
	return s.profile.identity()
}

func (s *snapshot) Close() {}

func (s *snapshot) SystemInfo(ctx context.Context) (switches.SystemInfo, error) {
	if err := ctx.Err(); err != nil {
		return switches.SystemInfo{}, err
	}
	return s.summary.systemInfo(), nil
}

func (s *snapshot) connection() *switches.Connection {
	return &switches.Connection{
		Session: s, Family: family + " (offline snapshot)", Draft: true,
		Services: switches.Services{
			Inventory: s, VLAN: s, PortVLAN: s, Status: s, LAG: s, ManagementIPv4Read: s, LoopPortsRead: s, SystemInfoRead: s,
		},
	}
}
