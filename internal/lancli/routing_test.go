package lancli

import (
	"context"
	"io"
	"testing"
)

func TestConnectedCommandOwnership(t *testing.T) {
	wired := &testDomain{commands: []string{"show interfaces status", "configure terminal", "configure session [NAME]", "show capabilities"}}
	wifi := &testDomain{commands: []string{"show wlans", "show rf [RADIO] [detail]", "configure session", "show capabilities"}}
	for _, tc := range []struct {
		name  string
		words []string
		want  domain
	}{
		{"interface", []string{"show", "interfaces", "status"}, wired},
		{"WLAN", []string{"show", "wlans"}, wifi},
		{"RF with arguments", []string{"show", "rf", "radio0", "detail"}, wifi},
		{"shared identity", []string{"show", "capabilities"}, wired},
		{"unknown is not a probe", []string{"show", "nonexistent"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := connectedCommand(tc.words, wired, wifi); got != tc.want {
				t.Fatal("wrong command owner")
			}
		})
	}
}

type testDomain struct{ commands []string }

func (d *testDomain) Commands() []string                    { return d.commands }
func (*testDomain) Execute(context.Context, []string) error { return nil }
func (*testDomain) Prompt() string                          { return "fixture# " }
func (*testDomain) Pending() bool                           { return false }
func (*testDomain) Configuring() bool                       { return false }
func (*testDomain) Close()                                  {}

func TestStagedSessionDoesNotSwitchWritersAfterLeavingMode(t *testing.T) {
	wired := &draftDomain{entry: "vlan ID"}
	wifi := &draftDomain{entry: "wlan SSID"}
	s := commandSession{wired: wired, wifi: wifi, out: io.Discard}
	for _, words := range [][]string{{"configure", "session"}, {"wlan", "Lab"}, {"end"}} {
		if err := s.execute(t.Context(), words); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.execute(t.Context(), []string{"vlan", "40"}); err == nil || wired.calls != 0 || !s.pending() {
		t.Fatal("a WLAN draft escaped its qualified writer")
	}
	if err := s.execute(t.Context(), []string{"commit", "--dry-run"}); err != nil || !s.pending() || wifi.applies != 0 {
		t.Fatal("preview did not preserve the WLAN draft without applying")
	}
	if err := s.execute(t.Context(), []string{"commit"}); err != nil || s.pending() || wifi.applies != 1 || wired.calls != 0 {
		t.Fatal("commit did not consume exactly the WLAN draft")
	}
}

type draftDomain struct {
	testDomain
	entry                string
	configuring, pending bool
	calls, applies       int
}

func (d *draftDomain) Commands() []string { return []string{"configure session", d.entry} }
func (d *draftDomain) Configuring() bool  { return d.configuring }
func (d *draftDomain) Pending() bool      { return d.pending }
func (d *draftDomain) Execute(_ context.Context, words []string) error {
	d.calls++
	switch words[0] {
	case "configure":
		d.configuring = true
	case "wlan", "vlan":
		d.pending = true
	case "end":
		d.configuring = false
	case "commit":
		if len(words) == 1 {
			d.applies++
			d.pending = false
			d.configuring = false
		}
	}
	return nil
}
