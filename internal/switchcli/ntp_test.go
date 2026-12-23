package switchcli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

type consoleNTPFixture struct {
	state  switches.NTPConfig
	writes int
}

func (d *consoleNTPFixture) MutateNTP(_ context.Context, intent switches.NTPIntent, apply bool) (switches.Result, error) {
	result, err := intent.Plan(d.state, switches.NTPServer{}, 0)
	if err == nil && apply && result.Changed {
		d.writes++
		d.state = result.After.(switches.NTPConfig)
	}
	return result, err
}

func TestNTPConsoleRequiresStagedCommit(t *testing.T) {
	var out bytes.Buffer
	d := &consoleNTPFixture{state: switches.NTPConfig{Mode: "local", Servers: []switches.NTPServer{}}}
	c := &console{device: &switches.Connection{Services: switches.Services{NTPWrite: d}}, out: &out}
	for _, text := range []string{"configure terminal", "ntp server time.example.test", "end",
		"configure session ntp", "ntp server time.example.test", "show session-config diffs", "commit --dry-run", "commit"} {
		handled, err := c.configure(t.Context(), text, strings.Fields(text))
		if text == "ntp server time.example.test" && c.liveConfig {
			if !handled || err == nil || d.writes != 0 {
				t.Fatalf("configure terminal did not reject NTP: handled=%t, writes=%d, err=%v", handled, d.writes, err)
			}
			continue
		}
		if !handled || err != nil {
			t.Fatalf("%q: handled=%t, err=%v", text, handled, err)
		}
		if text != "commit" && d.writes != 0 {
			t.Fatalf("%q performed a write", text)
		}
	}
	if d.writes != 1 || len(d.state.Servers) != 1 || d.state.Servers[0].Host != "time.example.test" {
		t.Fatalf("committed state = %+v; writes=%d", d.state, d.writes)
	}
}
