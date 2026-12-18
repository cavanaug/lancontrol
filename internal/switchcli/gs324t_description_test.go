package switchcli

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/switchctl/internal/drivers/switching/netgearhtml"
	"github.com/cavanaug/switchctl/internal/switches"
)

func TestGS324TLAGDescriptionShell(t *testing.T) {
	fixture := &gs324tDescriptionFixture{description: "Old label"}
	server := httptest.NewServer(fixture)
	defer server.Close()
	conn, err := netgearhtml.Connect(t.Context(), server.URL, true, func(bool) (string, string, error) {
		return "", "fixture-password", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var out bytes.Buffer
	c := console{out: &out, device: conn}
	execute := func(commands ...string) {
		t.Helper()
		for _, command := range commands {
			if err := c.execute(t.Context(), strings.Fields(command)); err != nil {
				t.Fatalf("%s: %v", command, err)
			}
		}
	}
	assertDescription := func(writes int, description string) {
		t.Helper()
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		if fixture.writes != writes || fixture.description != description {
			t.Fatalf("writes=%d description=%q; want %d and %q", fixture.writes, fixture.description, writes, description)
		}
	}

	execute("configure session label", "interface l2", "description Gateway uplink", "exit", "commit --dry-run")
	assertDescription(0, "Old label")
	if text := out.String(); !strings.Contains(text, "- description Old label") || !strings.Contains(text, "+ description Gateway uplink") {
		t.Fatalf("preview did not show the LAG description diff:\n%s", text)
	}
	execute("commit")
	assertDescription(1, "Gateway uplink")
	execute("configure session label", "interface l2", "description Gateway uplink", "exit", "commit")
	assertDescription(1, "Gateway uplink")
	execute("configure session label", "interface l2", "no description", "exit", "commit")
	assertDescription(2, "")

	execute("configure session label", "interface l2", "description New label", "exit")
	fixture.mu.Lock()
	fixture.description = "Concurrent edit"
	fixture.mu.Unlock()
	if err := c.execute(t.Context(), []string{"commit"}); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("commit should reject a changed description baseline: %v", err)
	}
	assertDescription(2, "Concurrent edit")
	execute("abort", "configure session label", "interface l2", "description New label", "exit")
	fixture.mu.Lock()
	fixture.ignoreWrite = true
	fixture.mu.Unlock()
	if err := c.execute(t.Context(), []string{"commit"}); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("commit should report uncertain apply after unchanged readback: %v", err)
	}
	assertDescription(3, "Concurrent edit")
}

type gs324tDescriptionFixture struct {
	mu          sync.Mutex
	description string
	writes      int
	ignoreWrite bool
}

func (f *gs324tDescriptionFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "GET /":
		io.WriteString(w, `<title>NETGEAR GS324T</title><form id="login-form" method="post" action="/base/cheetah_login.html">
<input type="hidden" name="CSRFToken" value="fixture-login"><input type="password" name="pwd"></form>`)
	case "POST /base/cheetah_login.html":
		io.WriteString(w, `<iframe name="maincontent"></iframe>`)
	case "GET /base/system/management/sysInfo.html":
		io.WriteString(w, `<table><tr><td>Model Name</td><td>Software Version</td></tr><tr><td>GS324T</td><td>1.0.0.43</td></tr>
<tr><td aid="1_10_1_left">Serial Number</td><td aid="1_10_1_right">FIXTURELAG2</td></tr></table>`)
	case "GET /base/status.html":
		io.WriteString(w, `<form method="post" action="/base/status.html"><input type="hidden" name="CSRFToken" value="fixture-logout"></form>`)
	case "POST /base/status.html":
		w.WriteHeader(http.StatusNoContent)
	case "GET /switching/lag/trunk_cfg.html":
		io.WriteString(w, `<form method="post"><select aid="lag" name="lag"><option selected value="2">LAG 2</option></select>
<input type="hidden" id="hiddenPortMem" name="hiddenPortMem" value="g23 g24"></form>`)
	case "GET /lagConfiguration.html":
		f.lagPage(w)
	case "POST /lagConfiguration.html/a1":
		if err := r.ParseForm(); err != nil || r.PostForm.Get("CSRFToken") != "fixture-lag" ||
			r.PostForm.Get("1.1.8.gecb_1_1") != "on" || r.PostForm.Get("submit_flag") != "8" ||
			r.PostForm.Get("v_2_1_4") != "Apply" {
			http.Error(w, "unexpected LAG submit controls", http.StatusBadRequest)
			return
		}
		for key, want := range map[string]string{
			"1": "gateway", "3": "l2", "4": "Enabled", "5": "fixture hash", "6": "Enable",
			"8": "Enable", "9": "Disable", "10": "g23, g24", "11": "Link Up",
		} {
			if r.PostForm.Get("1.1.8.v_1_1_"+key) != want {
				http.Error(w, "changed an unrelated LAG field", http.StatusBadRequest)
				return
			}
		}
		values := r.PostForm["1.1.8.v_1_1_2"]
		if len(values) != 1 || len(r.PostForm) != 18 {
			http.Error(w, "unexpected fields in LAG write", http.StatusBadRequest)
			return
		}
		f.writes++
		if !f.ignoreWrite {
			f.description = values[0]
		}
		f.lagPage(w)
	default:
		http.NotFound(w, r)
	}
}

func (f *gs324tDescriptionFixture) lagPage(w io.Writer) {
	io.WriteString(w, `<form method="post" action="/lagConfiguration.html/a1">
<input type="hidden" name="CSRFToken" value="fixture-lag">
<input type="hidden" name="submit_flag" value="0"><input type="hidden" name="submit_target" value="lagConfiguration.html">
<input type="hidden" name="err_flag" value="0"><input type="hidden" name="err_msg" value="">
<input type="hidden" name="clazz_information" value="lagConfiguration.html">
<table id="tbl1" aid="1_1"><tbody><tr><td id="1_1_2">Description</td><td id="1_1_3">LAG <br> ID</td></tr><tr id="g_1_1"></tr>`)
	for number := 1; number <= 8; number++ {
		prefix := fmt.Sprintf("1.%d.8.", number-1)
		fmt.Fprintf(w, `<tr><td><input type="checkbox" name="%sgecb_1_1"></td>`, prefix)
		fields := []string{fmt.Sprintf("ch%d", number), "", fmt.Sprintf("l%d", number), "Disabled", "fixture hash", "Enable", "Enable", "Enable", "", "Detach"}
		if number == 2 {
			fields = []string{"gateway", f.description, "l2", "Enabled", "fixture hash", "Enable", "Enable", "Disable", "g23, g24", "Link Up"}
		}
		for index, column := range []string{"1", "2", "3", "4", "5", "6", "8", "9", "10", "11"} {
			fmt.Fprintf(w, `<td id="1_1_%s"><input type="hidden" name="%sv_1_1_%s" value="%s"></td>`,
				column, prefix, column, html.EscapeString(fields[index]))
		}
		io.WriteString(w, "</tr>")
	}
	io.WriteString(w, `</tbody></table><table id="tbl1" aid="3_1"></table><input type="hidden" name="v_2_1_4" disabled></form>`)
}
