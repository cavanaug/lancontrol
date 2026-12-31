package switchcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/drivers/switching"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestPhysicalCommandsProduceTypedIntents(t *testing.T) {
	request, handled, err := parsePhysicalCommand("", strings.Fields("monitor session 2 source interface 4-5,7 rx"))
	if err != nil || !handled || request.Resource != "mirror_sessions" || request.Action != "update" ||
		request.Mirror == nil || request.Mirror.ID != 2 || request.Mirror.RXSourcePorts == nil ||
		!slices.Equal(*request.Mirror.RXSourcePorts, []string{"4", "5", "7"}) || request.Mirror.TXSourcePorts != nil ||
		request.Mirror.Enabled != nil || request.Mirror.DestinationPort != nil {
		t.Fatalf("RX source: %+v, handled=%t, err=%v", request.Mirror, handled, err)
	}
	request, handled, err = parsePhysicalCommand("", strings.Fields("monitor session 2 source 4"))
	if err != nil || !handled || request.Mirror.RXSourcePorts == nil || request.Mirror.TXSourcePorts == nil ||
		!slices.Equal(*request.Mirror.RXSourcePorts, []string{"4"}) || !slices.Equal(*request.Mirror.TXSourcePorts, []string{"4"}) {
		t.Fatalf("default direction: %+v, handled=%t, err=%v", request.Mirror, handled, err)
	}
	request, handled, err = parsePhysicalCommand("", strings.Fields("monitor session 2 destination 9"))
	if err != nil || !handled || request.Mirror.DestinationPort == nil || *request.Mirror.DestinationPort != "9" ||
		request.Mirror.RXSourcePorts != nil || request.Mirror.TXSourcePorts != nil || request.Mirror.DestinationIngress != nil {
		t.Fatalf("destination: %+v, handled=%t, err=%v", request.Mirror, handled, err)
	}
	request, handled, err = parsePhysicalCommand("", strings.Fields("no monitor session 2"))
	if err != nil || !handled || request.Mirror.Enabled == nil || *request.Mirror.Enabled {
		t.Fatalf("disable mirroring: %+v, handled=%t, err=%v", request.Mirror, handled, err)
	}
	for _, command := range []string{"poe disabled", "no poe disabled"} {
		request, handled, err = parsePhysicalCommand("4", strings.Fields(command))
		if err != nil || !handled || request.Resource != "poe_ports" || request.PoE == nil ||
			request.PoE.Port != "4" || request.PoE.Enabled == nil || *request.PoE.Enabled != strings.HasPrefix(command, "no ") {
			t.Fatalf("%s: %+v, handled=%t, err=%v", command, request.PoE, handled, err)
		}
	}
	request, handled, err = parsePhysicalCommand("4", strings.Fields("poe priority critical"))
	if err != nil || !handled || request.PoE == nil || request.PoE.Priority == nil ||
		*request.PoE.Priority != 3 || request.PoE.Enabled != nil || request.PoE.PowerLimitWatts != nil {
		t.Fatalf("PoE priority: %+v, handled=%t, err=%v", request.PoE, handled, err)
	}
	request, handled, err = parsePhysicalCommand("4", strings.Fields("poe limit 17 watts"))
	if err != nil || !handled || request.PoE == nil || request.PoE.PowerLimitWatts == nil ||
		*request.PoE.PowerLimitWatts != 17 || request.PoE.Enabled != nil || request.PoE.Priority != nil {
		t.Fatalf("PoE power limit: %+v, handled=%t, err=%v", request.PoE, handled, err)
	}
}

func TestPhysicalCommandsRejectInvalidModeAndSyntax(t *testing.T) {
	for _, tc := range []struct{ port, command string }{
		{"", "poe disabled"},
		{"4", "monitor session 1 destination 9"},
		{"", "monitor session 0 source 4"},
		{"", "monitor session 1 source 4 tx rx"},
		{"", "monitor session 1 source 4,4 tx"},
		{"", "monitor session 1 destination 8,9"},
		{"", "no monitor session 1 source 4"},
		{"4", "poe limit 0 watts"},
		{"4", "no poe limit"},
		{"4", "poe priority urgent"},
	} {
		if _, handled, err := parsePhysicalCommand(tc.port, strings.Fields(tc.command)); !handled || err == nil {
			t.Errorf("accepted %q in port mode %q: handled=%t err=%v", tc.command, tc.port, handled, err)
		}
	}
}

func TestPhysicalMirrorDraftWaitsForCompleteCandidate(t *testing.T) {
	device := &physicalConsoleFixture{mirroring: switches.MirrorSession{ID: 1}}
	c := physicalConsole(device)

	configurePhysicalForTest(t, c, "monitor session 1 destination 9")
	if !c.pending() {
		t.Fatal("incomplete mirror candidate must remain pending")
	}
	if err := c.plan.Check(t.Context()); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("incomplete check: %v", err)
	}
	if device.mirrorWrites[0].Enabled != nil {
		t.Fatal("incomplete destination edit enabled mirroring")
	}
	configurePhysicalForTest(t, c, "monitor session 1 source 5 rx")
	configurePhysicalForTest(t, c, "monitor session 1 source 6 tx")
	if handled, err := c.configurePhysical(t.Context(), strings.Fields("monitor session 2 destination 10")); !handled || err == nil {
		t.Fatalf("moved pending draft to a different slot: handled=%t err=%v", handled, err)
	}
	if len(device.mirrorWrites) != 1 {
		t.Fatal("staging attempted a mutation")
	}
	delta := c.plan.Change()
	if delta.AfterSettings == nil || !slices.Equal(*delta.AfterSettings, []string{
		"monitor session 1 destination 9", "monitor session 1 source 5 rx", "monitor session 1 source 6 tx",
	}) {
		t.Fatalf("mirror diff: %+v", delta)
	}
	if err := c.plan.Check(t.Context()); err != nil {
		t.Fatalf("complete check: %v", err)
	}
	if changed, err := c.plan.Apply(t.Context()); err != nil || !changed {
		t.Fatalf("apply complete: changed=%t err=%v", changed, err)
	}
	check, apply := device.mirrorWrites[1], device.mirrorWrites[2]
	if !reflect.DeepEqual(check, apply) || !slices.Equal(device.applies, []bool{false, false, true}) ||
		apply.Enabled == nil || !*apply.Enabled || apply.Expected == nil || !apply.Expected.Equal(device.mirroring) {
		t.Fatalf("check/apply did not use the same enabled candidate and original baseline: %+v, %+v", check, apply)
	}
}

func TestPhysicalMirrorDraftDoesNotMoveOtherDirections(t *testing.T) {
	before := switches.MirrorSession{ID: 1, Enabled: true, DestinationPort: "9", DestinationIngress: true,
		RXSourcePorts: []string{"4"}, TXSourcePorts: []string{"5"}}
	device := &physicalConsoleFixture{mirroring: before}
	c := physicalConsole(device)

	configurePhysicalForTest(t, c, "monitor session 1 source 6 rx")
	configurePhysicalForTest(t, c, "monitor session 1 destination 10")
	if err := c.plan.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	last := device.mirrorWrites[0]
	if last.TXSourcePorts != nil || last.DestinationIngress != nil || last.Expected == nil || !last.Expected.Equal(before) {
		t.Fatalf("edited directions or baseline that were not requested: %+v", last)
	}
	configurePhysicalForTest(t, c, "no monitor session 1")
	if err := c.plan.Check(t.Context()); err != nil {
		t.Fatalf("disable retained previous fields: %v", err)
	}
	configurePhysicalForTest(t, c, "monitor session 1 source 7 rx")
	if err := c.plan.Check(t.Context()); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("restored old destination after staged disable: %v", err)
	}
	configurePhysicalForTest(t, c, "monitor session 1 destination 10")
	if err := c.plan.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	last = device.mirrorWrites[len(device.mirrorWrites)-1]
	if last.TXSourcePorts == nil || len(*last.TXSourcePorts) != 0 ||
		last.DestinationIngress == nil || *last.DestinationIngress {
		t.Fatalf("restored old TX or destination ingress after staged disable: %+v", last)
	}
}

func TestPhysicalMirrorEditPreservesClearSemantics(t *testing.T) {
	var out bytes.Buffer
	device := &physicalConsoleFixture{mirroring: switches.MirrorSession{
		ID: 1, Enabled: true, DestinationPort: "7", RXSourcePorts: []string{"2"},
	}}
	c := physicalConsole(device)
	c.out = &out
	c.device.Session = device
	c.device.MirroringRetainsConfig = true
	if handled, err := c.configurePhysical(t.Context(), strings.Fields("no monitor session 1")); !handled ||
		!errors.Is(err, switches.ErrUnsupported) || !strings.Contains(err.Error(), "PATCH /mirror-sessions/{id}") {
		t.Fatalf("clear: handled=%t, err=%v", handled, err)
	}
	if c.pending() || len(device.mirrorWrites) != 0 {
		t.Fatal("rejected clear created a draft or dispatched a write")
	}
	for _, command := range c.configurationCommands() {
		if strings.HasPrefix(command, "no monitor session") {
			t.Fatalf("unsupported clear appeared in EOS completion: %q", command)
		}
	}
	configurePhysicalForTest(t, c, "monitor session 1 destination 8")
	if !c.pending() {
		t.Fatal("destination edit did not create a mirror draft")
	}
	if err := c.showCapabilities(false, false); err != nil {
		t.Fatal(err)
	}
	if text := out.String(); !strings.Contains(text, "Configure mirror sessions") || !strings.Contains(text, "show monitor session") {
		t.Fatalf("unexpected mirror capabilities: %q", text)
	}
}

func TestPhysicalMirrorRestagesIdenticalRetainedSession(t *testing.T) {
	base := newAPITRENDnet(t)
	base.lagDescriptions = map[int]string{}
	var writes, readbacks atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(data any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]int{"code": 0}, "result": data})
		}
		switch r.URL.Path {
		case "/main.html":
			_, _ = io.WriteString(w, `<script src="/static/js/app.d38fe595.gzip.js"></script><script>var chunks={"chunk-1d46bba2":"15b084f4"}</script>`)
			return
		case "/iss/specific/phyInfEntry.js":
			ports := make([]map[string]any, 0, 28)
			for port := 1; port <= 28; port++ {
				media := "1"
				if port > 24 {
					media = "2"
				}
				ports = append(ports, map[string]any{
					"phyInfIndex": port, "phyInfMediaType": media, "phyInfAdminStatus": "1",
					"phyInfLinkStatus": "2", "phyInfportDescription": "",
				})
			}
			reply(ports)
			return
		case "/iss/specific/rpc.js":
			raw, err := io.ReadAll(r.Body)
			form, formErr := url.ParseQuery(string(raw))
			var rpc struct {
				Method string
				Params map[string]string
			}
			if err == nil && formErr == nil && form.Get("Gambit") == "fixture-session-token" && json.Unmarshal([]byte(form.Get("RPC")), &rpc) == nil {
				switch rpc.Method + " " + rpc.Params["Template"] {
				case "CommonGet sysMirror":
					status := "2"
					if writes.Load() != 0 {
						status = "1"
						readbacks.Add(1)
					}
					reply(map[string]string{
						"mirrorStatus": status, "mirrorToPort": "7",
						"mirrorIngressPortList": "08:00:00:00:00:00:00:00",
						"mirrorEgressPortList":  "00:00:00:00:00:00:00:00",
					})
					return
				case "CommonGet multiIfMainEntry":
					reply([]map[string]string{{
						"multiIfMainIndex": "1", "multiIfIpBindVlanId": "1", "multiL3VlanIfName": "System",
						"multiIfMainRowStatus": "1", "multiIfMainAdminStatus": "1", "multiIfMainOperStatus": "1",
					}})
					return
				case "CommonGet multiIfIpEntry":
					reply([]map[string]string{{
						"multiIfIpIndex": "1", "multiIfIpAddrAllocMethod": "1",
						"multiIfIpAddr": "192.0.2.2", "multiIfIpSubnetMask": "255.255.255.0",
					}})
					return
				case "CommonSet sysMirror":
					if len(rpc.Params) != 2 || rpc.Params["mirrorStatus"] != "1" {
						t.Errorf("unexpected mirror write: %v", rpc.Params)
						http.Error(w, "invalid mirror update", http.StatusBadRequest)
						return
					}
					writes.Add(1)
					reply(nil)
					return
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		base.ServeHTTP(w, r)
	}))
	defer server.Close()

	conn, err := switching.Open(t.Context(), server.URL, switching.Options{AllowHTTP: true},
		func(bool) (string, string, error) { return "fixture-user", "fixture-password", nil })
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var out bytes.Buffer
	c := console{out: &out, device: conn}
	execute := func(command string) {
		t.Helper()
		if err := c.execute(t.Context(), strings.Fields(command)); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	execute("configure session retained")
	if err := c.execute(t.Context(), strings.Fields("no monitor session 1")); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("retained session clear: %v", err)
	}
	execute("monitor session 1 source 5 rx")
	execute("monitor session 1 destination 7")
	execute("show session-config diffs")
	if got := out.String(); !strings.Contains(got, "disabled; settings retained") ||
		!strings.Contains(got, "+monitor session 1 source 5 rx\n") ||
		!strings.Contains(got, "+monitor session 1 destination 7\n") {
		t.Fatalf("reenabling the retained session did not produce a usable diff:\n%s", got)
	}
	execute("commit check")
	if writes.Load() != 0 || base.writeCount() != 0 || !strings.Contains(out.String(), "Commit check passed.") {
		t.Fatalf("native commit check: writes=%d, output=%s", writes.Load()+int32(base.writeCount()), &out)
	}
	execute("commit")
	if writes.Load() != 1 || base.writeCount() != 0 || readbacks.Load() == 0 {
		t.Fatalf("expected only a native enable and verified readback: writes=%d, readbacks=%d",
			writes.Load()+int32(base.writeCount()), readbacks.Load())
	}
}

func TestPhysicalPoEDraftRetainsProtectedConfiguration(t *testing.T) {
	before := switches.PoEConfig{Port: "4", Enabled: true, PowerLimitMode: "manual", PowerLimitWatts: 17, Priority: 2, ScheduleProfile: "night"}
	device := &physicalConsoleFixture{poe: switches.PoEPort{PoEConfig: before}}
	c := physicalConsole(device)
	c.configMode, c.stagedTarget = "config-if", "interface 4"
	configurePhysicalForTest(t, c, "poe disabled")
	configurePhysicalForTest(t, c, "poe priority critical")
	configurePhysicalForTest(t, c, "poe limit 15 watts")
	delta := c.plan.Change()
	if delta.AfterSettings == nil || !slices.Equal(*delta.AfterSettings, []string{
		"interface 4", " poe disabled", " poe priority critical", " poe limit 15 watts",
	}) {
		t.Fatalf("PoE diff: %+v", delta)
	}
	if err := c.plan.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if changed, err := c.plan.Apply(t.Context()); err != nil || !changed {
		t.Fatalf("PoE apply: changed=%t err=%v", changed, err)
	}
	for _, intent := range device.poeWrites {
		if intent.Expected == nil || *intent.Expected != before || intent.Enabled == nil || *intent.Enabled ||
			intent.Priority == nil || *intent.Priority != 3 || intent.PowerLimitWatts == nil || *intent.PowerLimitWatts != 15 {
			t.Fatalf("PoE did not preserve full baseline and merge all edits: %+v", intent)
		}
	}
}

func TestPhysicalShowSeparatesPoEAdministrativeAndEffectiveState(t *testing.T) {
	var out bytes.Buffer
	err := showPoEPorts(&out, []switches.PoEPort{{
		PoEConfig: switches.PoEConfig{Port: "4", Enabled: true, PowerLimitMode: "manual",
			PowerLimitWatts: 17, ScheduleProfile: "night"},
		Status: "Time-based off",
	}})
	if err != nil || !strings.Contains(out.String(), "Time-based off") {
		t.Fatalf("PoE show: %q, %v", out.String(), err)
	}
	_, row, _ := strings.Cut(out.String(), "\n")
	fields := strings.Fields(row)
	if len(fields) < 3 || !slices.Equal(fields[:3], []string{"4", "true", "false"}) {
		t.Fatalf("PoE show did not separate administrative and effective state: %q", out.String())
	}
	out.Reset()
	err = showMirrorSessions(&out, []switches.MirrorSession{{ID: 1, Enabled: true, DestinationPort: "9",
		DestinationIngress: true, RXSourcePorts: []string{"4"}, TXSourcePorts: []string{"5", "6"}}})
	_, row, _ = strings.Cut(out.String(), "\n")
	fields = strings.Fields(row)
	if err != nil || !slices.Equal(fields, []string{"1", "true", "9", "true", "4", "5,6"}) {
		t.Fatalf("mirroring show: %q, %v", out.String(), err)
	}
}

type physicalConsoleFixture struct {
	mirroring    switches.MirrorSession
	poe          switches.PoEPort
	mirrorWrites []switches.MirrorIntent
	poeWrites    []switches.PoEIntent
	applies      []bool
}

func (*physicalConsoleFixture) Identity() switches.Identity {
	return switches.Identity{Model: "TEG-3284WS", Firmware: "1.00.003"}
}

func (*physicalConsoleFixture) Close() {}

func physicalConsole(f *physicalConsoleFixture) *console {
	return &console{configuring: true, device: &switches.Connection{Services: switches.Services{
		MirroringRead: f, MirroringWrite: f, PoERead: f, PoEWrite: f,
	}}}
}

func configurePhysicalForTest(t *testing.T, c *console, command string) {
	t.Helper()
	if handled, err := c.configurePhysical(t.Context(), strings.Fields(command)); err != nil || !handled {
		t.Fatalf("%q: handled=%t err=%v", command, handled, err)
	}
}

func (f *physicalConsoleFixture) PortMirroring(context.Context) ([]switches.MirrorSession, error) {
	return []switches.MirrorSession{f.mirroring}, nil
}

func (f *physicalConsoleFixture) SetPortMirroring(_ context.Context, intent switches.MirrorIntent, apply bool) (switches.Result, error) {
	f.mirrorWrites = append(f.mirrorWrites, intent)
	f.applies = append(f.applies, apply)
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if !f.mirroring.Enabled && intent.Enabled == nil {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	return switches.Result{Changed: true}, nil
}

func (f *physicalConsoleFixture) PoE(context.Context) ([]switches.PoEPort, error) {
	return []switches.PoEPort{f.poe}, nil
}

func (f *physicalConsoleFixture) SetPoE(_ context.Context, intent switches.PoEIntent, _ bool) (switches.Result, error) {
	f.poeWrites = append(f.poeWrites, intent)
	return switches.Result{Changed: true}, intent.Validate()
}
