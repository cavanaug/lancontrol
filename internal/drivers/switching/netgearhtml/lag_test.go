package netgearhtml

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
)

func TestGS324TLACPRoleIsScopedToTheQualifiedProfile(t *testing.T) {
	for _, tc := range []struct {
		boot, wantRole string
		wantGroup      int
	}{
		{boot: "B1.0.0.5", wantRole: "active", wantGroup: 2},
		{boot: "B1.0.0.6"},
	} {
		t.Run(tc.boot, func(t *testing.T) {
			fixture := &rebootFixture{boot: tc.boot}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case lagConfigurationPath:
					fmt.Fprint(w, `<table id=tbl1 aid=1_1><tr><th id=1_1_3>LAG ID</th></tr>`)
					for slot := 8; slot >= 1; slot-- {
						mode, active := "Static", ""
						if slot == 2 {
							mode, active = "LACP", "g23"
						}
						fmt.Fprintf(w, `<tr><td id=1_1_3><input type=hidden value="l%d"></td>
<td id=1_1_9><input type=hidden value=%q></td><td id=1_1_10><input type=hidden value=%q></td></tr>`, slot, mode, active)
					}
					fmt.Fprint(w, `</table>`)
				case lagMembersPath:
					slot := r.URL.Query().Get("p")
					members := map[string]string{"2": "g23,g24", "3": "g5,g6"}
					number, err := strconv.Atoi(slot)
					if err != nil || number < 1 || number > 8 {
						http.Error(w, "invalid LAG slot", http.StatusBadRequest)
						return
					}
					fmt.Fprintf(w, `<form><select aid=lag name=lag><option selected>LAG %s</option></select>
<input type=hidden id=hiddenPortMem name=hiddenPortMem value=%q></form>`, slot, members[slot])
				default:
					fixture.serve(t, w, r)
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

			op := readsnapshot.Scope(t.Context())
			groups, err := conn.LAG.LinkAggregation(op)
			if err != nil || len(groups) != 2 {
				t.Fatalf("LinkAggregation = %+v, %v", groups, err)
			}
			lacp, static := groups[0], groups[1]
			if lacp.ID != "l2" || lacp.Mode != "lacp" || lacp.ChannelGroup != tc.wantGroup || string(lacp.LACPRole) != tc.wantRole ||
				!slices.Equal(lacp.Members, []string{"g23", "g24"}) || !slices.Equal(lacp.ActiveMembers, []string{"g23"}) {
				t.Errorf("unexpected configured LACP group: %+v", lacp)
			}
			if static.ID != "l3" || static.Mode != "static" || static.LACPRole != "" {
				t.Errorf("static group was interpreted as LACP: %+v", static)
			}
			groups[0].Members[0], groups[0].ActiveMembers[0] = "g1", "g1"
			groups, err = conn.LAG.LinkAggregation(op)
			if err != nil || !slices.Equal(groups[0].Members, []string{"g23", "g24"}) ||
				!slices.Equal(groups[0].ActiveMembers, []string{"g23"}) {
				t.Fatalf("caller modified the shared sample: %+v, %v", groups, err)
			}
		})
	}
}
