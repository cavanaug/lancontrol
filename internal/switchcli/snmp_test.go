package switchcli

import (
	"bytes"
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type snmpSessionFixture struct {
	testReadOnlySwitch
	config   switches.SNMPConfig
	requests []switches.SNMPProvisionIntent
	applies  []bool
}

func (f *snmpSessionFixture) SNMPConfig(context.Context) (switches.SNMPConfig, error) {
	return f.config, nil
}

func (f *snmpSessionFixture) ProvisionSNMP(_ context.Context, intent switches.SNMPProvisionIntent, apply bool) (switches.Result, error) {
	f.requests = append(f.requests, intent)
	f.applies = append(f.applies, apply)
	return switches.Result{Changed: true}, nil
}

func TestConsoleStagesRedactedNativeSNMP(t *testing.T) {
	before := switches.SNMPConfig{EngineID: "8000000001"}
	driver := &snmpSessionFixture{config: before}
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{
		Session: driver, Services: switches.Services{SNMPRead: driver, SNMPWrite: driver},
	}}
	run := func(command string) error { return c.execute(t.Context(), strings.Fields(command)) }
	for _, command := range []string{
		"show snmp", "configure session monitor", "snmp-server group monitor v3 priv read iso",
	} {
		if err := run(command); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	if err := run("commit --dry-run"); err == nil || len(driver.requests) != 0 {
		t.Fatal("incomplete SNMP group reached the driver")
	}
	if err := run("snmp-server user labpoll monitor v3 auth sha LiteralAuth priv aes LiteralPrivacy"); err == nil ||
		strings.Contains(err.Error(), "Literal") {
		t.Fatal("console did not safely reject literal passphrases")
	}
	if err := run("snmp-server user labpoll monitor v3 auth sha env:TEST_SNMP_AUTH priv aes env:TEST_SNMP_PRIV"); err != nil {
		t.Fatal(err)
	}
	if err := run("snmp-server group monitor v3 priv read invalid-view"); err == nil {
		t.Fatal("invalid view silently replaced the staged read view")
	}
	for _, command := range []string{"show session-config diffs", "commit --dry-run", "commit"} {
		if err := run(command); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	want := switches.SNMPProvisionIntent{
		Group: "monitor", User: "labpoll", ReadView: "iso",
		AuthEnv: "TEST_SNMP_AUTH", PrivacyEnv: "TEST_SNMP_PRIV", Expected: &before,
	}
	if !slices.Equal(driver.applies, []bool{false, true}) ||
		!reflect.DeepEqual(driver.requests, []switches.SNMPProvisionIntent{want, want}) {
		t.Fatal("preview and apply did not use the same staged SNMP candidate")
	}
	text := out.String()
	if !strings.Contains(text, "8000000001") || !strings.Contains(text, "labpoll") ||
		!strings.Contains(text, "<redacted>") || strings.Contains(text, "TEST_SNMP_") || strings.Contains(text, "Literal") {
		t.Fatalf("unexpected SNMP display: %s", text)
	}
}
