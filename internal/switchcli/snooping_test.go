package switchcli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestSnoopingCommandScopes(t *testing.T) {
	for _, tt := range []struct {
		command   string
		port      string
		resource  string
		scope     string
		id        int
		enabled   bool
		wantError bool
		unhandled bool
	}{
		{command: "IP IGMP SNOOPING", resource: "igmp_config", scope: "global", enabled: true},
		{command: "no ip igmp snooping vlan 42", resource: "igmp_config", scope: "vlan", id: 42},
		{command: "ipv6 mld snooping vlan 44", resource: "mld_config", scope: "vlan", id: 44, enabled: true},
		{command: "no mld snooping", resource: "mld_config", scope: "global"},
		{command: "ip dhcp snooping", resource: "dhcp_snooping", scope: "global", enabled: true},
		{command: "no ip dhcp snooping mac verification", resource: "dhcp_snooping", scope: "mac"},
		{command: "ip dhcp snooping vlan 66", resource: "dhcp_snooping", scope: "vlan", id: 66, enabled: true},
		{command: "no ip dhcp snooping trust", port: "4", resource: "dhcp_snooping", scope: "trust"},
		{command: "ip dhcp snooping trust", wantError: true},
		{command: "ip dhcp snooping vlan 3", port: "4", wantError: true},
		{command: "ip igmp snooping", port: "4", wantError: true},
		{command: "ip igmp snooping vlan 4095", wantError: true},
		{command: "ip dhcp snooping mac", wantError: true},
		{command: "no", unhandled: true},
		{command: "ip dhcp relay", unhandled: true},
	} {
		t.Run(tt.command+"/"+tt.port, func(t *testing.T) {
			req, handled, err := parseSnoopingCommand(tt.port, strings.Fields(tt.command))
			if handled == tt.unhandled || (err != nil) != tt.wantError {
				t.Fatalf("handled=%t, err=%v", handled, err)
			}
			if !handled || err != nil {
				return
			}
			if req.Resource != tt.resource || req.Action != "update" {
				t.Fatalf("wrong mutation: %+v", req)
			}
			var enabled *bool
			var id int
			switch req.Resource {
			case "igmp_config", "mld_config":
				i := req.IGMPConfig
				if req.Resource == "mld_config" {
					i = req.MLDConfig
				}
				if i == nil || i.Validate() != nil {
					t.Fatalf("invalid multicast intent: %+v", i)
				}
				if tt.scope == "global" && i.Global != nil {
					enabled = i.Global.Enabled
				} else if tt.scope == "vlan" && i.VLAN != nil {
					enabled, id = i.VLAN.Enabled, i.VLAN.ID
				}
			case "dhcp_snooping":
				i := req.DHCPSnooping
				if i == nil || i.Validate() != nil {
					t.Fatalf("invalid DHCP intent: %+v", i)
				}
				switch tt.scope {
				case "global":
					enabled = i.Global.Enabled
				case "mac":
					enabled = i.Global.MACVerify
				case "vlan":
					enabled, id = i.VLAN.Enabled, i.VLAN.ID
				case "trust":
					enabled = i.Port.Trusted
					if i.Port.Port != tt.port {
						t.Fatalf("wrong port: %q", i.Port.Port)
					}
				}
			}
			if enabled == nil || *enabled != tt.enabled || id != tt.id {
				t.Fatalf("wrong intent: enabled=%v VLAN=%d", enabled, id)
			}
		})
	}
}

func TestSnoopingDraftMergesDHCPGlobalSettingsFromOriginalBaseline(t *testing.T) {
	ctx := t.Context()
	service := &snoopingConsoleFixture{}
	c := &console{device: &switches.Connection{Services: switches.Services{
		DHCPConfigRead: service, DHCPConfigWrite: service,
		IGMPConfigRead: service, IGMPConfigWrite: service,
	}}}
	for _, command := range []string{"ip dhcp snooping", "ip dhcp snooping mac verification"} {
		if handled, err := c.configureSnooping(ctx, strings.Fields(command)); !handled || err != nil {
			t.Fatalf("%s: handled=%t, %v", command, handled, err)
		}
	}
	if handled, err := c.configureSnooping(ctx, strings.Fields("no ip dhcp snooping vlan 42")); !handled || err == nil {
		t.Fatalf("cross-scope edit: handled=%t, %v", handled, err)
	}
	if handled, err := c.configureSnooping(ctx, strings.Fields("ip igmp snooping")); !handled || err == nil {
		t.Fatalf("cross-protocol edit: handled=%t, %v", handled, err)
	}
	if change := c.plan.Change(); change.BeforeSettings == nil || change.AfterSettings == nil ||
		!strings.Contains(strings.Join(*change.AfterSettings, "\n"), "ip dhcp snooping mac verification") {
		t.Fatalf("missing candidate diff: %+v", change)
	}
	if service.reads != 1 || service.previews != 0 || service.applies != 0 {
		t.Fatalf("staging performed extra operations: %+v", service)
	}
	if err := c.plan.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if changed, err := c.plan.Apply(ctx); err != nil || !changed {
		t.Fatalf("apply changed=%t: %v", changed, err)
	}
	global := service.dhcp.Global
	if global == nil || global.Expected == nil || *global.Expected != (switches.DHCPSnoopingGlobal{}) ||
		global.Enabled == nil || !*global.Enabled || global.MACVerify == nil || !*global.MACVerify ||
		service.previews != 1 || service.applies != 1 {
		t.Fatalf("wrong staged mutation: %+v / %+v", service, global)
	}
}

func TestSnoopingTrustDraftUsesSelectedPortBaseline(t *testing.T) {
	service := &snoopingConsoleFixture{config: switches.DHCPSnoopingConfig{
		Ports: []switches.DHCPSnoopingPort{{Port: "4", Trusted: true}, {Port: "5"}},
	}}
	c := &console{
		device:       &switches.Connection{Services: switches.Services{DHCPConfigRead: service, DHCPConfigWrite: service}},
		configMode:   "config-if",
		stagedTarget: "interface 4",
	}
	if handled, err := c.configureSnooping(t.Context(), strings.Fields("no ip dhcp snooping trust")); !handled || err != nil {
		t.Fatalf("handled=%t, %v", handled, err)
	}
	if c.stagedTarget != "interface 4" || !c.pending() {
		t.Fatalf("lost interface candidate: %q, pending=%t", c.stagedTarget, c.pending())
	}
	if err := c.plan.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	port := service.dhcp.Port
	expected := switches.DHCPSnoopingPort{Port: "4", Trusted: true}
	if port == nil || port.Port != "4" || port.Trusted == nil || *port.Trusted || port.Expected == nil || *port.Expected != expected {
		t.Fatalf("wrong interface mutation preview: %+v", port)
	}
}

func TestIGMPDraftRejectsUnsupportedSuppressionWithoutLosingEnableChange(t *testing.T) {
	service := &snoopingConsoleFixture{}
	c := &console{device: &switches.Connection{Services: switches.Services{
		IGMPConfigRead: service, IGMPConfigWrite: service,
	}}}
	if handled, err := c.configureSnooping(t.Context(), strings.Fields("ip igmp snooping")); !handled || err != nil {
		t.Fatalf("stage enable: %t, %v", handled, err)
	}
	if _, err := c.configureSnooping(t.Context(), strings.Fields("ip igmp snooping report-suppression 1")); err == nil {
		t.Fatal("unreported suppression setting was added to a valid draft")
	}
	draft := c.plan.(*settingsDraft)
	if i := draft.request.IGMPConfig.Global; i.Enabled == nil || !*i.Enabled || i.ReportSuppression != nil {
		t.Fatalf("wrong remaining IGMP intent: %+v", i)
	}
}

func TestSnoopingShowUsesTypedRows(t *testing.T) {
	var out bytes.Buffer
	zero, disabled := 0, false
	config := switches.MulticastSnoopingConfig{
		Global: switches.MulticastSnoopingGlobal{
			Enabled: true, Mode: "ip", ReportSuppression: &zero, ValidateIPv4Headers: &disabled,
		},
		VLANs: []switches.MulticastSnoopingVLAN{{ID: 42, Enabled: true, Version: 2}},
	}
	if err := showMulticastConfig(&out, "MLD", config); err != nil {
		t.Fatal(err)
	}
	if err := showMulticastGroups(&out, []switches.MulticastGroup{{VLAN: 42, Address: "ff02::1", Port: "t2"}}); err != nil {
		t.Fatal(err)
	}
	if err := showDHCPConfig(&out, switches.DHCPSnoopingConfig{
		Global: switches.DHCPSnoopingGlobal{MACVerify: true},
		VLANs:  []switches.DHCPSnoopingVLAN{{ID: 42}},
		Ports:  []switches.DHCPSnoopingPort{{Port: "4", Trusted: true}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := showDHCPBindings(&out, []switches.DHCPSnoopingBinding{{VLAN: 42, Port: "4", MAC: "02:00:00:00:00:04", IP: "192.0.2.4"}}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"MLD", "Report suppression: 0", "Validate IPv4 headers: disabled", "42", "Version", "ff02::1", "t2", "MAC verification: enabled", "trusted", "02:00:00:00:00:04", "192.0.2.4"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
}

func TestSnoopingShowOmitsUnreportedGlobalFields(t *testing.T) {
	var out bytes.Buffer
	if err := showMulticastConfig(&out, "IGMP", switches.MulticastSnoopingConfig{VLANsUnavailable: true}); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"Report suppression", "Validate IPv4 headers", "Mode"} {
		if strings.Contains(out.String(), field) {
			t.Errorf("unreported field %q in output: %s", field, out.String())
		}
	}
	if !strings.Contains(out.String(), "VLAN snooping configuration is unavailable.") {
		t.Errorf("unavailable VLAN policy shown as an empty table: %s", out.String())
	}
}

type snoopingConsoleFixture struct {
	reads, previews, applies int
	dhcp                     switches.DHCPSnoopingIntent
	config                   switches.DHCPSnoopingConfig
}

func (f *snoopingConsoleFixture) DHCPSnoopingConfig(context.Context) (switches.DHCPSnoopingConfig, error) {
	f.reads++
	return f.config, nil
}

func (f *snoopingConsoleFixture) UpdateDHCPSnooping(_ context.Context, i switches.DHCPSnoopingIntent, apply bool) (switches.Result, error) {
	f.dhcp = i
	if apply {
		f.applies++
	} else {
		f.previews++
	}
	return switches.Result{Changed: true}, nil
}

func (f *snoopingConsoleFixture) IGMPConfig(context.Context) (switches.MulticastSnoopingConfig, error) {
	f.reads++
	return switches.MulticastSnoopingConfig{}, nil
}

func (f *snoopingConsoleFixture) UpdateIGMP(context.Context, switches.MulticastSnoopingIntent, bool) (switches.Result, error) {
	return switches.Result{}, switches.ErrUnsupported
}
