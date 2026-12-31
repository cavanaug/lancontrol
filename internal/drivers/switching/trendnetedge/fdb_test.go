package trendnetedge

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockMACInventoryFollowsAllPages(t *testing.T) {
	first := make([]string, 20)
	for i := range first {
		first[i] = fmt.Sprintf("[1,'02-00-00-00-00-%02x',1,1]", i)
	}
	tests := []struct {
		name   string
		second string
		fail   bool
	}{
		{"complete", "var ds_DFT=[[6,'02-00-00-00-00-ff',10,0]]; var ds_CurrPage=2; var ds_TotalPage=2; var ds_FindPort=0;", false},
		{"repeated page", "var ds_DFT=[[6,'02-00-00-00-00-ff',10,0]]; var ds_CurrPage=1; var ds_TotalPage=2; var ds_FindPort=0;", true},
		{"filter changed", "var ds_DFT=[[6,'02-00-00-00-00-ff',10,0]]; var ds_CurrPage=2; var ds_TotalPage=2; var ds_FindPort=5;", true},
		{"invalid logical port", "var ds_DFT=[[7,'02-00-00-00-00-ff',10,0]]; var ds_CurrPage=2; var ds_TotalPage=2; var ds_FindPort=0;", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f, target := newFixture(t, 5)
			f.mu.Lock()
			f.fdbPages = []string{
				"var ds_DFT=[" + strings.Join(first, ",") + "]; var ds_CurrPage=1; var ds_TotalPage=2; var ds_FindPort=0;",
				test.second,
			}
			f.mu.Unlock()
			c := openFixture(t, target)
			if c.MAC == nil {
				t.Fatal("stock draft is missing MAC inventory")
			}
			rows, err := c.MAC.MACTable(t.Context())
			if test.fail {
				if err == nil || rows != nil {
					t.Fatalf("unstable or invalid forwarding table = %+v, %v", rows, err)
				}
				return
			}
			if err != nil || len(rows) != 21 ||
				rows[0] != (switches.MACEntry{Address: "02:00:00:00:00:00", Port: "1", VLAN: 1, Type: "Dynamic"}) ||
				rows[20] != (switches.MACEntry{Address: "02:00:00:00:00:ff", Port: "po1", VLAN: 10, Type: "Static"}) {
				t.Fatalf("MAC table = %+v, %v", rows, err)
			}
		})
	}
}

func TestStockMACInventoryValidatesEmptyPage(t *testing.T) {
	empty := "var ds_DFT=[]; var ds_CurrPage=0; var ds_TotalPage=0; var ds_FindPort=0;"
	wrongFilter := "var ds_DFT=[]; var ds_CurrPage=0; var ds_TotalPage=0; var ds_FindPort=1;"
	f, target := newFixture(t, 8)
	f.mu.Lock()
	f.fdbPages = []string{empty}
	f.mu.Unlock()
	c := openFixture(t, target)
	if rows, err := c.MAC.MACTable(t.Context()); err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("empty forwarding table = %+v, %v", rows, err)
	}
	f.mu.Lock()
	f.fdbPages[0] = wrongFilter
	f.mu.Unlock()
	if rows, err := c.MAC.MACTable(t.Context()); err == nil || rows != nil {
		t.Fatalf("invalid empty forwarding table = %+v, %v", rows, err)
	}
}

func TestEightPortStockMACInventoryCanExceedTwoThousandEntries(t *testing.T) {
	const pages, perPage = 129, 20
	f, target := newFixture(t, 8)
	f.mu.Lock()
	f.fdbPages = make([]string, pages)
	for page := range pages {
		rows := make([]string, perPage)
		for offset := range perPage {
			entry := page*perPage + offset
			rows[offset] = fmt.Sprintf("[1,'02-00-00-00-%02x-%02x',1,1]", entry>>8, entry&255)
		}
		f.fdbPages[page] = fmt.Sprintf("var ds_DFT=[%s]; var ds_CurrPage=%d; var ds_TotalPage=%d; var ds_FindPort=0;",
			strings.Join(rows, ","), page+1, pages)
	}
	f.mu.Unlock()
	conn := openFixture(t, target)
	rows, err := conn.MAC.MACTable(t.Context())
	if err != nil || len(rows) != pages*perPage || rows[len(rows)-1].Address != "02:00:00:00:0a:13" {
		t.Fatalf("returned %d forwarding rows, error %v", len(rows), err)
	}
}
