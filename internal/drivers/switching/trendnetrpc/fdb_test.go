package trendnetrpc_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockRPCMACTableReadsEveryPage(t *testing.T) {
	f := newRSTPFixture(t)
	f.fdbChunk, f.fdbMode = "f5184ee2", "1"
	f.fdbPage = func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.Method != http.MethodGet || query.Get("Port") != "0" || query.Get("Gambit") != "fixture-token" {
			t.Error("expected an authenticated all-ports FDB read")
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		var first, last int
		switch {
		case query.Get("From") == "1" && query.Get("To") == "40":
			first, last = 1, 40
		case query.Get("From") == "41" && query.Get("To") == "80":
			first, last = 41, 41
		default:
			t.Error("unexpected FDB page")
			http.Error(w, "invalid page", http.StatusBadRequest)
			return
		}
		var rows []string
		for n := first; n <= last; n++ {
			port := 7
			if n == 41 {
				port = 29
			}
			row := fmt.Sprintf(`"FdbId":'42',"FdbMacAddr":'02-11-00-00-00-%02X',"FdbPort":%d,"FdbStatus":3`, n, port)
			if n == first {
				row = `"Count":'41',` + row
			}
			rows = append(rows, "{"+row+"}")
		}
		fmt.Fprint(w, `{"id":0,"error":{"code":0},"result":[`+strings.Join(rows, ",")+`]}`)
	}
	conn := f.open(t, true)
	if conn.MAC == nil {
		t.Fatal("stock MAC address table service missing")
	}
	rows, err := conn.MAC.MACTable(t.Context())
	if err != nil || len(rows) != 41 {
		t.Fatalf("MAC address table: rows=%d, %v", len(rows), err)
	}
	if rows[0] != (switches.MACEntry{Address: "02:11:00:00:00:01", Port: "7", VLAN: 42, Type: "dynamic"}) ||
		rows[40] != (switches.MACEntry{Address: "02:11:00:00:00:29", Port: "po1", VLAN: 42, Type: "dynamic"}) {
		t.Fatalf("unexpected first or last row: %+v / %+v", rows[0], rows[40])
	}
}

func TestStockRPCMACAddressTableSharedLearning(t *testing.T) {
	f := newRSTPFixture(t)
	f.fdbChunk, f.fdbMode = "f5184ee2", "2"
	f.fdbPage = func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"id":0,"error":{"code":0},"result":[{"Count":'1',"FdbId":'42',"FdbMacAddr":'02-11-00-00-00-01',"FdbPort":7,"FdbStatus":3}]}`)
	}
	conn := f.open(t, false)
	if conn.MAC == nil {
		t.Fatal("stock MAC address table service missing")
	}
	rows, err := conn.MAC.MACTable(t.Context())
	if err != nil || len(rows) != 1 || rows[0].VLAN != 0 {
		t.Fatalf("shared learning must omit VLAN: %+v, %v", rows, err)
	}
}

func TestStockRPCMACAddressTableEmptyAndIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name, page string
		wantError  bool
	}{
		{"empty sentinel", `[{"Count":'0',"FdbMacAddr":'00-00-00-00-00-00'}]`, false},
		{"incomplete page", `[{"Count":'2',"FdbId":'1',"FdbMacAddr":'02-11-00-00-00-01',"FdbPort":7,"FdbStatus":3}]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if conn := newRSTPFixture(t).open(t, true); conn.MAC != nil {
				t.Fatal("unmatched UI advertised the MAC address table")
			}
			f := newRSTPFixture(t)
			f.fdbChunk, f.fdbMode = "f5184ee2", "1"
			f.fdbPage = func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"error":{"code":0},"result":%s}`, tc.page)
			}
			conn := f.open(t, true)
			if conn.MAC == nil {
				t.Fatal("stock MAC address table service missing")
			}
			rows, err := conn.MAC.MACTable(t.Context())
			if tc.wantError {
				if err == nil || len(rows) != 0 {
					t.Fatalf("incomplete page returned data: %+v, %v", rows, err)
				}
			} else if err != nil || rows == nil || len(rows) != 0 {
				t.Fatalf("empty table: %+v, %v", rows, err)
			}
		})
	}
}
