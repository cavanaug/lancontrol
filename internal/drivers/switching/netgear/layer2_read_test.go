package netgear

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestGS308TIGMPGroupTableAbsentVersusEmpty(t *testing.T) {
	for _, tc := range []struct {
		name, table string
		valid       bool
	}{
		{name: "explicit null", table: `{"status":null}`, valid: true},
		{name: "empty array", table: `{"status":[]}`, valid: true},
		{name: "missing", table: `{}`},
		{name: "invalid port", table: `{"status":[{"vlanId":1,"addr":"01:00:5e:00:00:01","intf":"g9"}]}`},
		{name: "duplicate member", table: `{"status":[{"vlanId":1,"addr":"01:00:5e:00:00:01","intf":"g1,g1"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Query().Get("cmd") != "mcast_igsTb" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				fmt.Fprintf(w, `{"data":%s}`, tc.table)
			}))
			t.Cleanup(server.Close)
			origin, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			d := &device{origin: origin, client: server.Client(), portLabels: []string{"g1", "g2", "g3", "g4", "g5", "g6", "g7", "g8",
				"l1", "l2", "l3", "l4", "l5", "l6", "l7", "l8"}, profile: profiles[0]}
			groups, err := d.IGMPGroups(t.Context())
			if tc.valid && (err != nil || groups == nil || len(groups) != 0) {
				t.Fatalf("known empty IGMP membership = %v, %v", groups, err)
			}
			if !tc.valid && (err == nil || groups != nil) {
				t.Fatalf("invalid IGMP membership accepted: %v, %v", groups, err)
			}
		})
	}
}

func TestGS308TLAGRefusesActivePortOutsideConfiguredMembership(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("cmd") {
		case "lag_cfg":
			io.WriteString(w, `{"data":{"ports":[{"id":"l1","admin":1,"lagType":1,"actPort":"g2"},`)
			for i := 2; i <= 8; i++ {
				if i != 2 {
					io.WriteString(w, ",")
				}
				fmt.Fprintf(w, `{"id":"l%d","admin":0,"lagType":0,"actPort":""}`, i)
			}
			io.WriteString(w, `]}}`)
		case "lag_mbr":
			if r.URL.Query().Get("lagId") != "0" {
				t.Errorf("unexpected slot request: %s", r.URL)
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, `{"data":{"selLag":0,"ports":[{"state":1},{"state":0},{"state":1},{"state":0},{"state":0},{"state":0},{"state":0},{"state":0}]}}`)
		default:
			t.Errorf("unexpected request: %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &device{origin: origin, client: server.Client(), portLabels: []string{"g1", "g2", "g3", "g4", "g5", "g6", "g7", "g8",
		"l1", "l2", "l3", "l4", "l5", "l6", "l7", "l8"}, profile: profiles[0]}
	if groups, err := d.LinkAggregation(t.Context()); err == nil || groups != nil {
		t.Fatalf("accepted active port outside configured LAG: %v, %v", groups, err)
	}
}
