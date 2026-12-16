package netgearhtml

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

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
			d := &device{origin: origin, client: server.Client()}
			rows, err := d.PortStatus(t.Context())
			if err != nil || len(rows) != physicalPorts {
				t.Fatalf("port status: %v, %v", rows, err)
			}
			if rows[24].SFPModule != test.first || rows[25].SFPModule != test.last {
				t.Errorf("g25 module = %v, g26 module = %v; want %v, %v", rows[24].SFPModule, rows[25].SFPModule, test.first, test.last)
			}
			if rows[1].SFPModule != switches.SFPModuleUnknown || !*rows[24].LinkUp || rows[24].Negotiated != "1000" {
				t.Errorf("unexpected copper or link state: %+v, %+v", rows[1], rows[24])
			}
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
	diagnostics, ok := any(&device{origin: origin, client: server.Client()}).(switches.LLDPReader)
	if !ok {
		t.Fatal("GS324T does not expose LLDP neighbors")
	}
	neighbors, err := diagnostics.LLDPNeighbors(t.Context())
	if err != nil || len(neighbors) != 1 || neighbors[0].LocalPort != "g4" ||
		neighbors[0].RemotePort != "eth1" || neighbors[0].SystemName != "neighbor" {
		t.Fatalf("LLDP: %+v, %v", neighbors, err)
	}
}
