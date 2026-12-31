package netgear

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestGS308TSpanningTreeRootState(t *testing.T) {
	for _, test := range []struct {
		name, topology, root, port string
		enabled                    bool
		cost                       uint32
	}{
		{name: "logical root port", enabled: true, root: "00:00:02:00:00:00:00:02", port: "l2", cost: 20000,
			topology: `"desgRootBridgeId":"00:00:02:00:00:00:00:02","desgRootCost":20000,"desgRootPort":"l2",`},
		{name: "local root", enabled: true, root: "80:00:02:00:00:00:00:01",
			topology: `"desgRootBridgeId":"80:00:02:00:00:00:00:01","desgRootCost":0,"desgRootPort":"",`},
		{name: "disabled", topology: `"desgRootBridgeId":"00:00:00:00:00:00:00:00","desgRootCost":0,"desgRootPort":"",`},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected diagnostic request: %s %s", r.Method, r.URL)
				}
				switch r.URL.Query().Get("cmd") {
				case "stp_conf":
					fmt.Fprintf(w, `{"data":{%s"bridgeId":"80:00:02:00:00:00:00:01","state":%t,"operMode":"rstp","maxAge":20,"fwdDelay":15}}`, test.topology, test.enabled)
				case "stp_cstPortStatus":
					io.WriteString(w, `{"data":{"ports":[`)
					for i := range 16 {
						if i != 0 {
							io.WriteString(w, ",")
						}
						io.WriteString(w, `{"role":"Designated","state":"Forwarding","cstCost":20000,"p2p":true,"edge":false}`)
					}
					io.WriteString(w, `]}}`)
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
			d := &device{origin: origin, client: server.Client(), profile: profiles[0],
				portLabels: []string{"g1", "g2", "g3", "g4", "g5", "g6", "g7", "g8", "l1", "l2", "l3", "l4", "l5", "l6", "l7", "l8"}}
			stp, err := d.SpanningTree(t.Context())
			if err != nil || stp.BridgeID != "80:00:02:00:00:00:00:01" || stp.RootBridgeID != test.root ||
				stp.RootPort != test.port || len(stp.Ports) != 8 ||
				(test.enabled && (stp.RootPathCost == nil || *stp.RootPathCost != test.cost)) ||
				(!test.enabled && stp.RootPathCost != nil) {
				t.Fatalf("unexpected spanning tree status: %+v, %v", stp, err)
			}
			if port := stp.Ports[0]; port.RoleKind != switches.STPPortRoleDesignated || port.StateKind != switches.STPPortStateForwarding {
				t.Errorf("expected typed designated forwarding: %+v", port)
			}
		})
	}
}
