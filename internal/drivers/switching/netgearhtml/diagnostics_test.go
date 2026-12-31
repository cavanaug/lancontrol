package netgearhtml

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/debuglog"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func tracedDiagnostic(t *testing.T, origin *url.URL) (*device, context.Context, *bytes.Buffer) {
	t.Helper()
	trace := new(bytes.Buffer)
	ctx, _, finish, err := debuglog.Start(t.Context(), []string{"--debug", "2", "--debug-output", "stderr"}, "fixture", trace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { finish(!t.Failed()) })
	client, err := webmgmt.Client(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return &device{origin: origin, client: client}, ctx, trace
}

func checkDiagnosticDescriptions(t *testing.T, trace *bytes.Buffer, descriptions ...string) {
	t.Helper()
	output := strings.Join(strings.Fields(trace.String()), " ")
	for _, want := range descriptions {
		if !strings.Contains(output, "http/get "+want) {
			t.Errorf("missing %q in trace:\n%s", want, trace.String())
		}
	}
	t.Logf("GS324T fixture trace:\n%s", trace.String())
}

func TestLegacyPortStatusReadsSFPModuleMedia(t *testing.T) {
	row := func(port, compliance string) string {
		return fmt.Sprintf(`<tr><td id="1_1_1"><input type="hidden" value="%s"></td>
<td id="1_1_9"><input type="hidden" value="%s"></td></tr>`, port, compliance)
	}
	for _, test := range []struct {
		name, rows  string
		unavailable bool
		first, last switches.SFPModule
	}{
		{name: "reported fiber and RJ45", rows: row("g26", "1000BASE-T") + row("g25", "1000BASE-SX"),
			first: switches.SFPModuleFiber, last: switches.SFPModuleRJ45},
		{name: "reported DAC and ambiguous copper", rows: row("g25", "10GBASE-CR") + row("g26", "1000BASE-CX"),
			first: switches.SFPModuleDAC},
		{name: "ignore ordinary copper and unknown module", rows: row("g2", "1000BASE-SX") + row("g25", "Unknown")},
		{name: "ambiguous port identity", rows: row("g25", "1000BASE-SX") + row("g25", "1000BASE-T")},
		{name: "empty page"},
		{name: "unavailable page", unavailable: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected method: %s", r.Method)
				}
				switch r.URL.Path {
				case statusPath:
					io.WriteString(w, `<table id="tbl1"><tr><th id="1_2_1">Port</th></tr>`)
					for i := 1; i <= physicalPorts; i++ {
						fmt.Fprintf(w, `<tr>
<td id="1_2_1"><input type="hidden" value="g%d"></td>
<td id="1_2_2"><input type="hidden" value=""></td>
<td id="1_2_4"><input type="hidden" value="Physical"></td>
<td id="1_2_6"><input type="hidden" value="Enable"></td>
<td id="1_2_17"><input type="hidden" value="Auto"></td>
<td id="1_2_18"><input type="hidden" value="Auto"></td>
<td id="1_2_9"><input type="hidden" value="1000"></td>
<td id="1_2_10"><input type="hidden" value="Link Up"></td>
<td id="1_2_20"><input type="hidden" value="Off"></td>
</tr>`, i)
					}
					io.WriteString(w, "</table>")
				case "/portsTransceiverInformation.html":
					if test.unavailable {
						http.NotFound(w, r)
						return
					}
					fmt.Fprintf(w, `<table id="tbl1"><tr><th id="1_1_1">Port</th><th id="1_1_9">Compliance</th></tr>%s</table>`, test.rows)
				default:
					t.Errorf("unexpected path: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			origin, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			d, ctx, trace := tracedDiagnostic(t, origin)
			rows, err := d.PortStatus(ctx)
			if err != nil || len(rows) != physicalPorts {
				t.Fatalf("port status: %v, %v", rows, err)
			}
			if rows[24].SFPModule != test.first || rows[25].SFPModule != test.last {
				t.Errorf("g25 module = %v, g26 module = %v; want %v, %v", rows[24].SFPModule, rows[25].SFPModule, test.first, test.last)
			}
			if rows[1].SFPModule != switches.SFPModuleUnknown || !*rows[24].LinkUp || rows[24].Negotiated != "1000" {
				t.Errorf("unexpected copper or link state: %+v, %+v", rows[1], rows[24])
			}
			checkDiagnosticDescriptions(t, trace, "Read port status url=/portsConfiguration.html",
				"Read transceivers url=/portsTransceiverInformation.html")
		})
	}
}

func TestLegacyMACReaderReloadsCompleteView(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rows, start, end := 1, "", ""
		switch {
		case r.Method == "GET" && r.URL.Path == "/basicAddressTable.html":
		case r.Method == "POST" && r.URL.Path == "/basicAddressTable.html/a1":
			if r.ParseForm() != nil || r.Form.Get("submit_flag") != "1" ||
				r.Form.Get("CSRFToken") != "fixture-csrf" || r.Form.Get("v_1_5_2") != "1" ||
				r.Form.Get("v_1_5_3") != "2" || r.Form.Get("v_1_5_4") != "200" {
				t.Error("unexpected MAC table reload")
			}
			rows, start, end = 2, "1", "2"
		default:
			t.Errorf("unexpected MAC table request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `<form method="post" action="/basicAddressTable.html/a1">
<input type="hidden" name="CSRFToken" value="fixture-csrf">
<input type="hidden" name="err_flag" value="0"><input type="hidden" name="err_msg" value="">
<input type="hidden" name="v_1_5_1" value="2"><input type="hidden" name="v_1_5_2" value="%s"><input type="hidden" name="v_1_5_3" value="%s">
<table id="tbl1" aid="1_2"><thead><tr><th id="1_2_2">VLAN ID</th></tr></thead><tbody>`, start, end)
		for i := 1; i <= rows; i++ {
			fmt.Fprintf(w, `<tr><td id="1_2_2"><input type="hidden" value="42"></td>
<td id="1_2_3"><input type="hidden" value="02:00:00:00:00:0%d"></td>
<td id="1_2_4"><input type="hidden" value="g%d"></td><td id="1_2_5"><input type="hidden" value="Learned"></td></tr>`, i, i)
		}
		io.WriteString(w, `</tbody></table></form>`)
	}))
	defer server.Close()
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	reader, ok := any(&device{origin: origin, client: server.Client()}).(switches.MACReader)
	if !ok {
		t.Fatal("GS324T does not expose the MAC address table")
	}
	rows, err := reader.MACTable(t.Context())
	if err != nil || len(rows) != 2 || rows[1].Port != "g2" || rows[1].VLAN != 42 {
		t.Fatalf("incomplete MAC table: %+v, %v", rows, err)
	}
}

func TestLegacyLLDPDiagnostic(t *testing.T) {
	// The interface and identifiers are hidden values in the stock XUI table.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/lldpRemoteDevice.html" || r.Method != "GET" {
			t.Errorf("unexpected diagnostic request: %s %s", r.Method, r.URL.Path)
		}
		io.WriteString(w, `<form method="post" action="/lldpRemoteDevice.html/a1">
<table id="tbl1"><thead><tr><th id="1_1_1">MSAP Entry</th><th id="1_1_2">Local Port</th><th id="1_1_5">Chassis ID</th><th id="1_1_7">Port ID</th><th id="1_1_8">System Name</th></tr></thead>
<tbody><tr><td id="1_1_2"><input type="hidden" value="g4"></td><td id="1_1_5"><input type="hidden" value="02:00:00:00:00:42"></td><td id="1_1_7"><input type="hidden" value="eth1"></td><td id="1_1_8"><input type="hidden" value="neighbor"></td></tr></tbody>
</table></form>`)
	}))
	defer server.Close()
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d, ctx, trace := tracedDiagnostic(t, origin)
	diagnostics, ok := any(d).(switches.LLDPReader)
	if !ok {
		t.Fatal("GS324T does not expose LLDP neighbors")
	}
	neighbors, err := diagnostics.LLDPNeighbors(ctx)
	if err != nil || len(neighbors) != 1 || neighbors[0].LocalPort != "g4" ||
		neighbors[0].RemotePort != "eth1" || neighbors[0].SystemName != "neighbor" {
		t.Fatalf("LLDP: %+v, %v", neighbors, err)
	}
	checkDiagnosticDescriptions(t, trace, "Read LLDP neighbors url=/lldpRemoteDevice.html")
}

func TestGS324TIGMPGroupsAndGlobalConfig(t *testing.T) {
	var mixedRange atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			io.WriteString(w, `<title>NETGEAR GS324T</title><form id="login-form" method="post" action="/base/cheetah_login.html">
<input type="hidden" name="CSRFToken" value="fixture-token"><input type="password" name="pwd"></form>`)
		case loginPath:
			io.WriteString(w, `<iframe name="maincontent"></iframe>`)
		case identityPath:
			io.WriteString(w, `<table><tr><th>Model Name</th><th>Boot Version</th><th>Software Version</th></tr>
<tr><td>GS324T</td><td>B1.0.0.5</td><td>1.0.0.43</td></tr></table>`)
		case logoutPath:
			w.WriteHeader(http.StatusNoContent)
		case "/igmpSnoopingConfiguration.html":
			io.WriteString(w, `<form action="/igmpSnoopingConfiguration.html/a1">
<input type="hidden" name="v_1_2_1" value="Enable"></form>`)
		case "/igmpSnoopingTable.html":
			ports := "g25-g26,l1-l2"
			if mixedRange.Load() {
				ports = "g26-l2"
			}
			fmt.Fprintf(w, `<table id="tbl1"><thead><tr><th id="1_2_2">MAC Address</th></tr></thead><tbody>
<tr><td id="1_2_2"><input type="hidden" value="01:00:5E:00:00:42"></td>
<td id="1_2_3"><input type="hidden" value="42"></td>
<td id="1_2_7"><input type="hidden" value="%s"></td></tr>
</tbody></table>`, ports)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	conn, err := Connect(t.Context(), server.URL, true, func(bool) (string, string, error) {
		return "", "fixture-password", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	t.Run("groups", func(t *testing.T) {
		if conn.IGMPGroupsRead == nil {
			t.Fatal("IGMP group membership unavailable")
		}
		groups, err := conn.IGMPGroupsRead.IGMPGroups(t.Context())
		if err != nil || len(groups) != 4 || groups[0].Address != "01:00:5e:00:00:42" ||
			groups[0].VLAN != 42 || groups[0].Port != "g25" || groups[1].Port != "g26" ||
			groups[2].Port != "l1" || groups[3].Port != "l2" {
			t.Fatalf("unexpected IGMP groups: %+v, %v", groups, err)
		}
	})
	t.Run("rejects a range crossing physical and logical classes", func(t *testing.T) {
		mixedRange.Store(true)
		defer mixedRange.Store(false)
		groups, err := conn.IGMPGroupsRead.IGMPGroups(t.Context())
		if err == nil || groups != nil {
			t.Fatalf("accepted mixed-class IGMP membership: %+v, %v", groups, err)
		}
	})
	t.Run("global configuration", func(t *testing.T) {
		if conn.IGMPConfigRead == nil {
			t.Fatal("configured global IGMP state unavailable")
		}
		cfg, err := conn.IGMPConfigRead.IGMPConfig(t.Context())
		if err != nil || !cfg.Global.Enabled || cfg.VLANs == nil || len(cfg.VLANs) != 0 || !cfg.VLANsUnavailable {
			t.Fatalf("unexpected IGMP configuration: %+v, %v", cfg, err)
		}
	})
}

func TestGS324TRejectsUnqualifiedIsolationWrite(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unsupported field triggered a native request: %s %s", r.Method, r.URL)
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &device{origin: origin, client: server.Client()}
	_, err = d.Mutate(t.Context(), switches.Mutation{
		Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "g2", Isolated: new(true)},
	}, true)
	if !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("isolation write = %v, want unsupported", err)
	}
}

func TestGS324TSpanningTreeRootState(t *testing.T) {
	for _, test := range []struct {
		name, mode, topology, root, port string
		cost                             *uint32
	}{
		{name: "SFP root port", mode: "Enable", root: "0000.02:00:00:00:00:02", port: "g26", cost: new(uint32(20000)),
			topology: `<input type="hidden" name="v_5_5_1" value="0000.02:00:00:00:00:02">
<input type="hidden" name="v_5_6_1" value="20000"><input type="hidden" name="v_5_7_1" value="g26">`},
		{name: "local root", mode: "Enable", root: "8000.02:00:00:00:00:01", cost: new(uint32),
			topology: `<input type="hidden" name="v_5_5_1" value="8000.02:00:00:00:00:01">
<input type="hidden" name="v_5_6_1" value="0"><input type="hidden" name="v_5_7_1" value="0">`},
		{name: "disabled", mode: "Disable", topology: `<input type="hidden" name="v_5_6_1" value="0">`},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected diagnostic request: %s %s", r.Method, r.URL)
				}
				switch r.URL.Path {
				case "/stpConfiguration.html":
					fmt.Fprintf(w, `<form action="/stpConfiguration.html/a1"><input type="hidden" name="v_2_1_1" value="%s">
<input type="hidden" name="v_2_2_1" value="RSTP"><input type="hidden" name="v_5_1_1" value="8000.02:00:00:00:00:01">
<input type="hidden" name="v_5_8_1" value="20"><input type="hidden" name="v_5_9_1" value="15">%s</form>`, test.mode, test.topology)
				case "/cstPortStatus.html":
					io.WriteString(w, `<table id="tbl1"><thead><tr><th id="1_2_1">Interface</th></tr></thead><tbody>`)
					for i := 1; i <= physicalPorts; i++ {
						fmt.Fprintf(w, `<tr><td id="1_2_1"><input type="hidden" value="g%d"></td>
<td id="1_2_4"><input type="hidden" value="Designated"></td><td id="1_2_13"><input type="hidden" value="20000"></td>
<td id="1_2_10"><input type="hidden" value="No"></td><td id="1_2_11"><input type="hidden" value="Yes"></td>
<td id="1_2_17"><input type="hidden" value="Forwarding"></td></tr>`, i)
					}
					io.WriteString(w, `</tbody></table>`)
				default:
					t.Errorf("unexpected diagnostic request: %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			origin, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			d, ctx, trace := tracedDiagnostic(t, origin)
			stp, err := d.SpanningTree(ctx)
			if err != nil || stp.BridgeID != "8000.02:00:00:00:00:01" || stp.RootBridgeID != test.root ||
				stp.RootPort != test.port || len(stp.Ports) != physicalPorts ||
				(test.cost != nil && (stp.RootPathCost == nil || *stp.RootPathCost != *test.cost)) ||
				(test.cost == nil && stp.RootPathCost != nil) {
				t.Fatalf("unexpected spanning tree status: %+v, %v", stp, err)
			}
			if port := stp.Ports[0]; port.RoleKind != switches.STPPortRoleDesignated || port.StateKind != switches.STPPortStateForwarding {
				t.Errorf("expected typed designated forwarding: %+v", port)
			}
			checkDiagnosticDescriptions(t, trace, "Read STP url=/stpConfiguration.html", "Read STP ports url=/cstPortStatus.html")
		})
	}
}
