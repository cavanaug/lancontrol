package wificli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

type routedAP struct {
	fakeAP
	mutation wireless.Mutation
	change   wireless.Change
	err      error
	scan     string
}

func (*routedAP) Capabilities(context.Context) (wireless.Capabilities, error) {
	return wireless.Capabilities{
		WLANWrite: true, RadioWrite: true, Scan: true, Neighbors: true, Rotate: true,
		RegulatoryWrite: true, ClientDisconnect: true,
		Bands: []wireless.Band{wireless.Band5GHz},
	}, nil
}

func (ap *routedAP) Mutate(_ context.Context, mutation wireless.Mutation, apply bool) (wireless.Change, error) {
	ap.mutation = mutation
	if apply && ap.change.Changed {
		ap.writes++
	}
	return ap.change, ap.err
}

func (*routedAP) Neighbors(context.Context) (wireless.Scan, error) {
	return wireless.Scan{Cached: true}, nil
}

func (ap *routedAP) Scan(_ context.Context, radio string, frequencies ...int) (wireless.Scan, error) {
	ap.scan = radio
	return wireless.Scan{RadioID: radio, RequestedMHz: frequencies}, nil
}

func TestCanonicalWiFiMutations(t *testing.T) {
	const wlan = `{"ssid":"Fixture","security":"wpa2-personal","bands":["5ghz"],"vlan":2,"credentials":[{"passphrase":"fixture-private-passphrase"}]}`
	file := filepath.Join(t.TempDir(), "request.json")
	if err := os.WriteFile(file, []byte(wlan), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, operation, id, stdin string
		flags                              []string
	}{
		{"POST", "/wlans", "wlan.create", "Fixture", "", []string{"--data-file", file}},
		{"PATCH", "/wlans/Guest%2FLab%252F", "wlan.update", "Guest/Lab%2F", `{"security":"wpa2-personal","bands":["5ghz"]}`, []string{"--data-file", "-"}},
		{"DELETE", "/wlans/%2E", "wlan.delete", ".", "", nil},
		{"patch", "/wlans/Lab/credentials", "wlan.rotate-credentials", "Lab", `{"security":"wpa2-personal","bands":["5ghz"],"vlan":2,"credentials":[{"passphrase":"fixture-private-passphrase"}]}`, []string{"--data-file", "-"}},
		{"PATCH", "/radios/Radio%2B1", "radio.update", "Radio+1", "", []string{"-d", `{"channel":36}`}},
		{"PATCH", "/radios/radio1", "radio.update", "radio1", "", []string{"--data", `{"channel":36}`}},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			ap := &routedAP{change: wireless.Change{Resource: "fixture", Changed: true}}
			cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
			var out bytes.Buffer
			args := append([]string{"api", tc.method, tc.path, "--host", "ap", "--dry-run"}, tc.flags...)
			exit := cli.Run(t.Context(), args, strings.NewReader(tc.stdin), &out, io.Discard)
			got := ap.mutation
			id := got.SSID
			switch {
			case got.Operation == wireless.CreateWLAN && got.WLAN != nil:
				id = got.WLAN.SSID
			case got.Radio != nil:
				id = got.Radio.ID
			}
			if exit != 0 || got.Operation != tc.operation || id != tc.id || ap.writes != 0 ||
				strings.Contains(out.String(), "fixture-private-passphrase") {
				t.Fatalf("exit %d, operation %q, id %q, writes %d: %s", exit, got.Operation, id, ap.writes, &out)
			}
			if got.WLAN != nil && got.WLAN.SSID != tc.id {
				t.Fatalf("desired SSID %q, want %q", got.WLAN.SSID, tc.id)
			}
		})
	}
}

func TestCanonicalWiFiRejectsInputBeforeConnecting(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		flags              []string
	}{
		{"SSID override", "PATCH", "/wlans/Lab", []string{"--apply", "-d", `{"ssid":"Other","security":"wpa2-personal","bands":["5ghz"]}`}},
		{"radio ID override", "PATCH", "/radios/radio1", []string{"--apply", "-d", `{"id":"radio1","channel":36}`}},
		{"duplicate field", "PATCH", "/radios/radio1", []string{"--apply", "-d", `{"channel":36,"channel":40}`}},
		{"unpaired surrogate", "PATCH", "/radios/radio1", []string{"--apply", "-d", `{"channel":"\ud800"}`}},
		{"body on DELETE", "DELETE", "/wlans/Lab", []string{"--apply", "-d", `{}`}},
		{"missing body", "PATCH", "/radios/radio1", []string{"--apply"}},
		{"competing sources", "PATCH", "/radios/radio1", []string{"--apply", "-d", `{"channel":36}`, "--data-file", "-"}},
		{"method override", "DELETE", "/wlans/Lab", []string{"--apply", "-X", "DELETE"}},
		{"missing mode", "DELETE", "/wlans/Lab", nil},
		{"competing modes", "DELETE", "/wlans/Lab", []string{"--apply", "--dry-run"}},
		{"path normalization", "DELETE", "/wlans/../Lab", []string{"--apply"}},
		{"scan GET", "GET", "/scan", []string{"--radio", "radio1"}},
		{"scan without radio", "POST", "/scan", nil},
		{"scan JSON body", "POST", "/scan", []string{"--radio", "radio1", "-d", `{}`}},
		{"frequency on read", "GET", "/neighbors", []string{"--frequency", "2412"}},
		{"invalid frequency", "POST", "/scan", []string{"--radio", "radio0", "--frequency", "6GHz"}},
		{"duplicate frequency", "POST", "/scan", []string{"--radio", "radio0", "--frequency", "2412", "--frequency", "2412"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) {
				t.Fatal("invalid request reached connector")
				return nil, nil
			}}
			var out bytes.Buffer
			args := append([]string{"api", tc.method, tc.path, "--host", "ap"}, tc.flags...)
			exit := cli.Run(t.Context(), args, strings.NewReader(""), &out, io.Discard)
			if exit != 1 || !strings.Contains(out.String(), `"code":"invalid_request"`) {
				t.Fatalf("exit %d, expected an invalid_request: %s", exit, &out)
			}
		})
	}
}

func TestCanonicalWiFiReadsAndExplicitScan(t *testing.T) {
	ap := &routedAP{}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	var out bytes.Buffer
	if exit := cli.Run(t.Context(), []string{"api", "GET", "/neighbors", "--host", "ap"}, nil, &out, io.Discard); exit != 0 ||
		ap.scan != "" || !strings.Contains(out.String(), `"cached":true`) {
		t.Fatalf("cached read: exit %d, scan %q: %s", exit, ap.scan, &out)
	}
	out.Reset()
	if exit := cli.Run(t.Context(), []string{"api", "POST", "/scan", "--host", "ap", "--radio", "Radio+1"}, nil, &out, io.Discard); exit != 0 ||
		ap.scan != "Radio+1" || !strings.Contains(out.String(), `"radio_id":"Radio+1"`) {
		t.Fatalf("scan: exit %d, radio %q: %s", exit, ap.scan, &out)
	}
	out.Reset()
	if exit := cli.Run(t.Context(), []string{"api", "POST", "/scan", "--host", "ap", "--radio", "radio0",
		"--frequency", "2412", "--frequency", "2462"}, nil, &out, io.Discard); exit != 0 ||
		ap.scan != "radio0" || !strings.Contains(out.String(), `"requested_mhz":[2412,2462]`) {
		t.Fatalf("selected scan: exit %d, radio %q: %s", exit, ap.scan, &out)
	}
}

func TestRegulatoryPreviewIsOneShot(t *testing.T) {
	ap := &routedAP{change: wireless.Change{Resource: "regulatory", Changed: true, ProposedCountry: "US"}}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	var out bytes.Buffer
	if exit := cli.Run(t.Context(), []string{"api", "PATCH", "/regulatory", "--host", "ap", "--dry-run", "-d", `{"country":"US"}`},
		nil, &out, io.Discard); exit != 0 || !strings.Contains(out.String(), `"proposed_country":"US"`) {
		t.Fatalf("preview: exit %d, %s", exit, &out)
	}
	if ap.mutation.Regulatory == nil || ap.mutation.Regulatory.Country != "US" {
		t.Fatalf("country did not reach driver: %+v", ap.mutation)
	}
	if _, err := parseSessionMutation("PATCH", "/regulatory", []byte(`{"country":"US"}`), false); err == nil {
		t.Fatal("country changes must be applied separately from JSON Lines changesets")
	}
}

func TestClientDisconnectIsExplicitAndStandalone(t *testing.T) {
	ap := &routedAP{change: wireless.Change{Resource: "client_disconnect", Changed: true}}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	const path = "/clients/02:00:5e:00:53:01/disconnect"
	const body = `{"interface":"phy0-ap0"}`
	for _, mode := range []string{"--dry-run", "--apply"} {
		var out bytes.Buffer
		args := []string{"api", "POST", path, "--host", "ap", mode, "-d", body}
		if exit := cli.Run(t.Context(), args, nil, &out, io.Discard); exit != 0 ||
			!strings.Contains(out.String(), `"resource":"client_disconnect"`) {
			t.Fatalf("%s: exit %d: %s", mode, exit, &out)
		}
	}
	if ap.writes != 1 || ap.mutation.Operation != "client.disconnect" {
		t.Fatalf("unexpected dispatch: %s, %d applies", ap.mutation.Operation, ap.writes)
	}
	if _, err := parseSessionMutation("POST", path, json.RawMessage(body), false); err == nil {
		t.Fatal("a client disconnect cannot be staged")
	}
	for _, args := range [][]string{
		{"api", "POST", path, "--host", "ap", "-d", body},
		{"api", "POST", path, "--host", "ap", "--apply", "-d", `{"interface":"phy0-ap0","mac":"02:00:5e:00:53:02"}`},
		{"api", "POST", "/clients/ff:ff:ff:ff:ff:ff/disconnect", "--host", "ap", "--apply", "-d", body},
	} {
		var out bytes.Buffer
		if exit := cli.Run(t.Context(), args, nil, &out, io.Discard); exit != 1 ||
			!strings.Contains(out.String(), `"code":"invalid_request"`) || ap.writes != 1 {
			t.Fatalf("%v: exit %d, applies %d: %s", args, exit, ap.writes, &out)
		}
	}
	ap.change.ClientDisconnect = &wireless.ClientDisconnect{MAC: "02:00:5e:00:53:01", Interface: "phy0-ap0"}
	ap.change.ReconnectBlockSeconds = 60
	var out bytes.Buffer
	args := []string{"command", "--host", "ap", "disconnect", "client", "02:00:5e:00:53:01", "interface", "phy0-ap0", "--dry-run"}
	if exit := cli.Run(t.Context(), args, nil, &out, io.Discard); exit != 0 || ap.writes != 1 ||
		!strings.Contains(out.String(), "Would disconnect 02:00:5e:00:53:01 on phy0-ap0; reconnect block: 60 seconds.") {
		t.Fatalf("console preview: exit %d, writes %d: %s", exit, ap.writes, &out)
	}
}

func TestOneShotWiFiPreservesNativeSaveEvidence(t *testing.T) {
	ap := &routedAP{change: wireless.Change{
		Resource: "wlan", Changed: true, Applied: true, SavedConfigurationVerified: true,
	}}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	var out bytes.Buffer
	exit := cli.Run(t.Context(), []string{"api", "DELETE", "/wlans/Fixture", "--host", "ap", "--apply"}, nil, &out, io.Discard)
	if exit != 0 || !strings.Contains(out.String(), `"saved_configuration_verified":true`) ||
		strings.Contains(out.String(), `"startup_verification"`) {
		t.Fatalf("unexpected response: exit %d: %s", exit, &out)
	}
}

func TestOneShotWiFiConflictReadback(t *testing.T) {
	for _, tc := range []struct {
		args         []string
		body, reason string
	}{
		{[]string{"api", "DELETE", "/wlans/Guest%2FLab", "--host", "ap", "--apply"}, "", "state_changed"},
		{[]string{"api", "wlans", "-X", "DELETE", "--input", "-", "--host", "ap", "--apply"}, `{"api_version":1,"operation":"wlan.delete","ssid":"Guest/Lab"}`, ""},
	} {
		ap := &routedAP{err: wireless.Conflict(tc.reason, "configuration changed")}
		cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
		var out bytes.Buffer
		exit := cli.Run(t.Context(), tc.args, strings.NewReader(tc.body), &out, io.Discard)
		var reply struct {
			Error struct {
				Code, Reason      string
				AffectedResources []string `json:"affected_resources"`
				SuggestedReadback []string `json:"suggested_readback"`
			}
		}
		wantReason := tc.reason
		if wantReason == "" {
			wantReason = "state_conflict"
		}
		if err := json.Unmarshal(out.Bytes(), &reply); exit != 1 || err != nil || reply.Error.Code != "conflict" ||
			reply.Error.Reason != wantReason || !slices.Equal(reply.Error.AffectedResources, []string{"/wlans/Guest%2FLab"}) ||
			!slices.Equal(reply.Error.SuggestedReadback, []string{"/wlans"}) {
			t.Fatalf("%v: exit %d: %s", tc.args, exit, &out)
		}
	}
}

func TestWiFiOfflineOpenAPIDescribesCanonicalInvocations(t *testing.T) {
	var out bytes.Buffer
	exit := (CLI{}).Run(t.Context(), []string{"api", "openapi"}, nil, &out, io.Discard)
	var spec struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Content map[string]struct {
					Schema struct {
						Properties map[string]struct {
							Ref string `json:"$ref"`
						}
					}
				}
			}
			RequestBody struct {
				Required bool
				Content  map[string]struct {
					Schema struct {
						Properties map[string]any
					}
				}
			}
		}
		Legacy    json.RawMessage         `json:"x-cli"`
		Transport struct{ Argv []string } `json:"x-lanctl-transport"`
	}
	if err := json.Unmarshal(out.Bytes(), &spec); exit != 0 || err != nil {
		t.Fatalf("offline export exit %d, decode error %v", exit, err)
	}
	post := spec.Paths["/wlans"]["post"]
	patch := spec.Paths["/wlans/{ssid}"]["patch"]
	if !post.RequestBody.Required || !patch.RequestBody.Required ||
		post.RequestBody.Content["application/json"].Schema.Properties["ssid"] == nil ||
		patch.RequestBody.Content["application/json"].Schema.Properties["ssid"] != nil ||
		!slices.Equal(spec.Transport.Argv, []string{"api", "{method-lowercase}", "{resource-path}"}) ||
		len(spec.Legacy) != 0 {
		t.Fatalf("canonical body/argv missing or legacy discovery advertised")
	}
	for _, route := range []struct{ path, method, schema string }{
		{"/device", "get", "Device"}, {"/capabilities", "get", "Capabilities"},
		{"/wlans", "get", "WLANs"}, {"/radios", "get", "Radios"},
		{"/clients", "get", "Clients"}, {"/neighbors", "get", "Scan"},
		{"/survey", "get", "Survey"}, {"/rf", "get", "RFReport"},
		{"/regulatory", "get", "Regulatory"}, {"/scan", "post", "Scan"},
	} {
		got := spec.Paths[route.path][route.method].Responses["200"].Content["application/json"].Schema.Properties["data"].Ref
		if want := "#/components/schemas/" + route.schema; got != want {
			t.Errorf("%s %s data schema = %q, want %q", route.method, route.path, got, want)
		}
	}
}
