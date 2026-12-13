package hrui

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestSODOLAProfileReturnsTypedDiagnostics(t *testing.T) {
	var incomplete atomic.Bool
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/login.cgi":
			if r.Method == http.MethodPost {
				io.WriteString(w, "<html>Signed in</html>")
			} else {
				io.WriteString(w, loginForm)
			}
		case "/info.cgi":
			io.WriteString(w, systemPage)
		case "/port.cgi?page=stats":
			io.WriteString(w, `<table><tr><th>Port</th><th>State</th><th>Link Status</th><th>TxGoodPkt</th><th>TxBadPkt</th><th>RxGoodPkt</th><th>RxBadPkt</th></tr>`)
			for port := 1; port <= 9; port++ {
				if incomplete.Load() && port == 9 {
					break
				}
				fmt.Fprintf(w, `<tr><td>Port %d</td><td>Enable</td><td>Link Down</td><td>104</td><td>1</td><td>300</td><td>2</td></tr>`, port)
			}
			io.WriteString(w, "</table>")
		case "/mac.cgi?page=fwd_tbl":
			io.WriteString(w, `<table><tr><th>No.</th><th>MAC Address</th><th>VLAN ID</th><th>Type</th><th>Port</th></tr>
<tr><td>1</td><td>02-11-22-33-44-55</td><td>42</td><td>Dynamic</td><td>Port 7</td></tr></table>`)
		case "/trunk.cgi":
			// The documented Aggregated Port column is a physical port list,
			// and it may be empty for a group with no active links.
			io.WriteString(w, `<table><tr><th>Group ID</th><th>Type</th><th>Member port</th><th>Aggregated Port</th><th>Select</th></tr>
<tr><td>Trunk1</td><td>static</td><td>1-2</td><td>1-2</td><td></td></tr>
<tr><td>Trunk2</td><td>LACP</td><td>5-6</td><td></td><td></td></tr></table>`)
		default:
			http.NotFound(w, r)
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	ctx := context.Background()
	connection, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) {
		return "lab", "fixture", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if connection.Counters == nil || connection.MAC == nil {
		t.Fatal("the approved SODOLA profile did not expose its diagnostic interfaces")
	}
	counters, err := connection.Counters.PortCounters(ctx)
	if err != nil || len(counters) != 9 || counters[6].Port != "7" ||
		counters[6].TXGood != 104 || counters[6].RXBad != 2 {
		t.Fatalf("unexpected counters: %+v, %v", counters, err)
	}
	incomplete.Store(true)
	if counters, err := connection.Counters.PortCounters(ctx); err == nil || counters != nil {
		t.Fatalf("expected an error for truncated counters, got %+v, %v", counters, err)
	}
	macs, err := connection.MAC.MACTable(ctx)
	if err != nil || len(macs) != 1 || macs[0].Address != "02:11:22:33:44:55" ||
		macs[0].VLAN != 42 || macs[0].Port != "7" {
		t.Fatalf("unexpected learned MAC: %+v, %v", macs, err)
	}
	groups, err := connection.LAG.LinkAggregation(ctx)
	if err != nil || len(groups) != 2 || groups[0].ID != "Trunk1" ||
		len(groups[0].Members) != 2 || len(groups[0].ActiveMembers) != 2 ||
		groups[1].Mode != "LACP" || len(groups[1].Members) != 2 || len(groups[1].ActiveMembers) != 0 {
		t.Fatalf("unexpected aggregation rows: %+v, %v", groups, err)
	}
}
