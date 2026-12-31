package hrui

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestSODOLAMirroring(t *testing.T) {
	for _, tc := range []struct {
		name, row string
		want      []switches.MirrorSession
	}{
		{"disabled", `<td>Disable</td><td>-</td><td>-</td>`,
			[]switches.MirrorSession{{ID: 1, RXSourcePorts: []string{}, TXSourcePorts: []string{}}}},
		{"both", `<td>BOTH</td><td>Port 9</td><td>Port 2, Port 3</td>`,
			[]switches.MirrorSession{{ID: 1, Enabled: true, DestinationPort: "9",
				RXSourcePorts: []string{"2", "3"}, TXSourcePorts: []string{"2", "3"}}}},
		{"invalid source", `<td>Tx</td><td>Port 1</td><td>Port 10</td>`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/port.cgi?page=mirroring" {
					t.Errorf("unexpected mirror request: %s %s", r.Method, r.URL.RequestURI())
					http.NotFound(w, r)
					return
				}
				io.WriteString(w, `<form action="/port.cgi?page=delete_mirror" method="post"><table>
<tr><td>Mirror Direction</td><td>Mirroring Port</td><td>Mirrored Port List</td></tr>
<tr>`+tc.row+`</tr></table></form>`)
			}))
			t.Cleanup(server.Close)
			origin, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			d := &Device{origin: origin, client: server.Client(), profile: &profiles[0]}
			services := d.profile.services(d)
			if services.MirroringRead == nil {
				t.Fatal("expected the stock mirroring reader")
			}
			got, err := services.MirroringRead.PortMirroring(t.Context())
			if tc.want == nil {
				if err == nil || got != nil {
					t.Fatalf("malformed mirror row returned %+v, %v", got, err)
				}
			} else if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("mirror sessions = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestStockMirrorWrite(t *testing.T) {
	for _, tc := range []struct {
		name, before, after, path, form string
		profile                         int
		apply, noChange, live           bool
		intent                          switches.MirrorIntent
		wantErr                         error
	}{
		{"rx plan", disabledMirrorRow, "", "", "", 0, false, false, false,
			mirrorIntent("2", []string{"1"}, nil), nil},
		{"rx apply", disabledMirrorRow, `<td>Rx</td><td>Port 2</td><td>Port 1</td>`, "/port.cgi?page=mirroring",
			"cmd=mirror&mirror_direction=1&mirrored_port=Port+1&mirroring_port=1", 0, true, false, false,
			mirrorIntent("2", []string{"1"}, nil), nil},
		{"tx apply", disabledMirrorRow, `<td>Tx</td><td>Port 3</td><td>Port 2</td>`, "/port.cgi?page=mirroring",
			"cmd=mirror&mirror_direction=2&mirrored_port=Port+2&mirroring_port=2", 1, true, false, false,
			mirrorIntent("3", nil, []string{"2"}), nil},
		{"both apply", disabledMirrorRow, `<td>BOTH</td><td>Port 6</td><td>Port 5</td>`, "/port.cgi?page=mirroring",
			"cmd=mirror&mirror_direction=3&mirrored_port=Port+5&mirroring_port=5", 2, true, false, false,
			mirrorIntent("6", []string{"5"}, []string{"5"}), nil},
		{"clear port list", `<td>BOTH</td><td>Port 6</td><td>Port 4, Port 5</td>`, disabledMirrorRow, "/port.cgi?page=delete_mirror",
			"cmd=del_mirror", 3, true, false, false, switches.MirrorIntent{ID: 1, Enabled: new(false)}, nil},
		{"disabled no op", disabledMirrorRow, "", "", "", 0, true, true, false,
			switches.MirrorIntent{ID: 1, Enabled: new(false)}, nil},
		{"unequal lists", disabledMirrorRow, "", "", "", 0, true, false, false,
			mirrorIntent("3", []string{"1"}, []string{"2"}), switches.ErrUnsupported},
		{"two sources", disabledMirrorRow, "", "", "", 0, true, false, false,
			mirrorIntent("3", []string{"1", "2"}, nil), switches.ErrUnsupported},
		{"live management path", disabledMirrorRow, "", "", "", 0, true, false, true,
			mirrorIntent("2", []string{"1"}, nil), switches.ErrConflict},
		{"unchanged readback", disabledMirrorRow, disabledMirrorRow, "/port.cgi?page=mirroring",
			"cmd=mirror&mirror_direction=1&mirrored_port=Port+1&mirroring_port=1", 0, true, false, false,
			mirrorIntent("2", []string{"1"}, nil), switches.ErrApplyUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := &profiles[tc.profile]
			var mu sync.Mutex
			var writes int
			row := tc.before
			d := topologyFixture(t, profile, tc.live, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodGet && r.URL.RequestURI() == "/port.cgi?page=mirroring":
					io.WriteString(w, mirrorFixturePage(profile.ports, row))
				case r.Method == http.MethodPost && r.URL.Path == "/port.cgi":
					writes++
					body, _ := io.ReadAll(r.Body)
					if r.URL.RequestURI() != tc.path || string(body) != tc.form {
						t.Errorf("native request = %s %s, want %s %s", r.URL.RequestURI(), body, tc.path, tc.form)
					}
					row = tc.after
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.RequestURI())
					http.NotFound(w, r)
				}
			})
			writer := profile.services(d).MirroringWrite
			if writer == nil {
				t.Fatal("stock mirror writer is not bound")
			}
			result, err := writer.SetPortMirroring(t.Context(), tc.intent, tc.apply)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("result = %+v, err = %v; want %v", result, err, tc.wantErr)
			}
			if err == nil && result.Changed == tc.noChange {
				t.Errorf("unexpected changed flag: %+v", result)
			}
			mu.Lock()
			defer mu.Unlock()
			wantWrites := 0
			if tc.path != "" {
				wantWrites = 1
			}
			if writes != wantWrites {
				t.Errorf("native writes = %d, want %d", writes, wantWrites)
			}
		})
	}
}

func TestVerifiedOnlyKeepsStockMirrorRead(t *testing.T) {
	server := switchFixture(t, systemPage, vlanPage, portPage(false))
	ctx := webmgmt.WithVerifiedOnly(t.Context())
	conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) {
		return "lab-admin", "demo&=+#", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	if conn.Services.MirroringRead == nil || conn.Services.MirroringWrite != nil {
		t.Fatal("verified-only should retain stock mirroring reads and hide fixture-qualified writes")
	}
}

func TestStockMirrorReplaceVerifiesClearBeforeRecreate(t *testing.T) {
	profile := &profiles[0]
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("clear ignored=%v", fail), func(t *testing.T) {
			var mu sync.Mutex
			row := `<td>Rx</td><td>Port 3</td><td>Port 1</td>`
			var requests []string
			d := topologyFixture(t, profile, false, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodGet && r.URL.RequestURI() == "/port.cgi?page=mirroring":
					io.WriteString(w, mirrorFixturePage(profile.ports, row))
				case r.Method == http.MethodPost && r.URL.Path == "/port.cgi":
					body, _ := io.ReadAll(r.Body)
					requests = append(requests, r.URL.RequestURI()+" "+string(body))
					if strings.Contains(r.URL.RawQuery, "delete_mirror") && !fail {
						row = disabledMirrorRow
					} else if row == disabledMirrorRow {
						row = `<td>Tx</td><td>Port 3</td><td>Port 2</td>`
					}
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.RequestURI())
				}
			})
			_, err := profile.services(d).MirroringWrite.SetPortMirroring(t.Context(), mirrorIntent("3", nil, []string{"2"}), true)
			want := []string{"/port.cgi?page=delete_mirror cmd=del_mirror"}
			if fail {
				if !errors.Is(err, switches.ErrApplyUncertain) {
					t.Fatalf("unverified clear = %v, want uncertain", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				want = append(want, "/port.cgi?page=mirroring cmd=mirror&mirror_direction=2&mirrored_port=Port+2&mirroring_port=2")
			}
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(requests, want) {
				t.Errorf("requests = %v, want %v", requests, want)
			}
		})
	}
}

const disabledMirrorRow = `<td>Disable</td><td>-</td><td>-</td>`

func mirrorIntent(destination string, rx, tx []string) switches.MirrorIntent {
	return switches.MirrorIntent{ID: 1, Enabled: new(true), DestinationPort: &destination,
		RXSourcePorts: &rx, TXSourcePorts: &tx}
}

func mirrorFixturePage(ports int, row string) string {
	const header = `<tr><th>Mirror Direction</th><th>Mirroring Port</th><th>Mirrored Port List</th></tr>`
	var destinations, sources strings.Builder
	for port := 1; port <= ports; port++ {
		fmt.Fprintf(&destinations, `<option value="%d">Port %d</option>`, port-1, port)
		fmt.Fprintf(&sources, `<option value="Port %d">Port %d</option>`, port, port)
	}
	return `<form method="post" action="/port.cgi?page=mirroring"><table>` + header + `<tr>
<td><select name="mirror_direction"><option value="1">Rx</option><option value="2">Tx</option><option value="3">BOTH</option></select></td>
<td><select name="mirroring_port">` + destinations.String() + `</select></td>
<td><select name="mirrored_port">` + sources.String() + `</select></td></tr></table>
<input type="hidden" name="cmd" value="mirror"><input type="submit"></form>
<form method="post" action="/port.cgi?page=delete_mirror"><table>` + header + `<tr>` + row + `</tr></table>
<input type="hidden" name="cmd" value="del_mirror"><input type="submit"></form>`
}

func topologyFixture(t *testing.T, profile *modelProfile, live bool, handler http.HandlerFunc) *Device {
	t.Helper()
	const mac = "00:11:22:33:44:55"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.RequestURI() == "/info.cgi":
			fmt.Fprintf(w, `<table><tr><th>Device Model:</th><td>%s</td></tr>
<tr><th>Hardware Version:</th><td>%s</td></tr><tr><th>Firmware Version:</th><td>%s</td></tr>
<tr><th>MAC Address:</th><td>%s</td></tr></table>`, profile.identity.Model, profile.identity.Hardware, profile.identity.Firmware, mac)
		case r.Method == http.MethodGet && r.URL.RequestURI() == "/trunk.cgi":
			columns := "<th>Group ID</th><th>Type</th><th>Member port</th><th>Aggregated Port</th>"
			if profile.staticTrunks {
				columns = "<th>Group ID</th><th>Port</th><th>Select</th>"
			}
			fmt.Fprintf(w, "<table><tr>%s</tr></table>", columns)
		case r.Method == http.MethodGet && r.URL.RequestURI() == "/port.cgi":
			io.WriteString(w, `<table><tr><th>Port</th><th>State</th><th colspan="2">Speed/Duplex</th></tr>
<tr><th>Config</th><th>Actual</th></tr>`)
			for port := 1; port <= profile.ports; port++ {
				link := "Link Down"
				if live && port == 1 {
					link = "1000M/Full"
				}
				fmt.Fprintf(w, "<tr><td>Port %d</td><td>Enable</td><td>Auto</td><td>%s</td><td>Disable</td><td>-</td></tr>", port, link)
			}
			io.WriteString(w, "</table>")
		default:
			handler(w, r)
		}
	}))
	t.Cleanup(server.Close)
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &Device{origin: origin, client: server.Client(), profile: profile, identity: profile.identity, mac: mac}
}
