package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestVerifiedOnlyManagementIPv4LimitsWriteScope(t *testing.T) {
	model := draftFixtureModel{"TEG-3102WS", "v1.0R", "v1.00.16", 8, 10, "v3.01.347"}
	p := withFixtureWriteDigest(profileForFixture(t, model))
	overrides := model.overrides(t)
	overrides["/"] = loginPage + fmt.Sprintf(`<script src="%s"></script>`, p.writeBundle.path)
	target, _ := newFixture(t, overrides)
	ctx := webmgmt.WithVerifiedOnly(t.Context())
	conn, err := connect(ctx, target, true, credentials(t), []profile{p})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.ManagementIPv4Write == nil {
		t.Fatal("missing hardware-verified management IPv4 writer")
	}
	before, err := conn.ManagementIPv4Read.ManagementIPv4(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result, err := conn.ManagementIPv4Write.ApplyManagementIPv4(ctx, switches.ManagementIPv4Intent{Address: &before.Configured.Address})
	if err != nil || result.Changed {
		t.Fatalf("no-op apply = %+v, %v", result, err)
	}
	for _, intent := range []switches.ManagementIPv4Intent{
		{Mode: new(switches.IPv4DHCP)},
		{Address: new("192.0.2.20/25")},
		{Gateway: new("192.0.2.2")},
		{NameServers: new([]string{"192.0.2.54"})},
	} {
		if _, err := conn.ManagementIPv4Write.ApplyManagementIPv4(t.Context(), intent); !errors.Is(err, switches.ErrUnsupported) {
			t.Errorf("unverified IPv4 apply = %v, want unsupported", err)
		}
	}
}

func TestManagementIPv4ReconnectWaitsForPublicPage(t *testing.T) {
	model := draftFixtureModel{"TEG-3102WS", "v1.0R", "v1.00.16", 8, 10, "v3.01.347"}
	p := withFixtureWriteDigest(profileForFixture(t, model))
	overrides := model.overrides(t)
	overrides["/"] = loginPage + fmt.Sprintf(`<script src="%s"></script>`, p.writeBundle.path)
	var probes, readbacks atomic.Int32
	target, fixture := newFixture(t, overrides, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.Host, "localhost:") {
			switch {
			case r.URL.Path == "/" && probes.Add(1) == 1:
				http.Error(w, "starting management service", http.StatusServiceUnavailable)
				return true
			case r.URL.Path == managementIPv4Path && readbacks.Add(1) == 1:
				fmt.Fprint(w, strings.ReplaceAll(overrides[managementIPv4Path], `"uplinkPort":"1"`, `"uplinkPort":""`))
				return true
			}
		}
		return false
	})
	original := strings.Replace(target, "127.0.0.1", "localhost", 1)
	connection, err := connect(t.Context(), original, true, credentials(t), []profile{p})
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	d := connection.Session.(*device)
	before, err := d.readManagementIPv4(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := d.verifyManagementIPv4(ctx, "127.0.0.1", before)
	want, _ := before.decode()
	if err != nil || !got.SameConfiguration(want) || probes.Load() != 2 || readbacks.Load() != 2 || fixture.login.Load() != 2 {
		t.Fatalf("reconnect = %v, probes=%d logins=%d reads=%d, want two probes, one new login and two readbacks",
			err, probes.Load(), fixture.login.Load(), readbacks.Load())
	}
}

func TestStockManagementIPv4ApplyKeepsNativeFields(t *testing.T) {
	models := append([]draftFixtureModel{{"TEG-3102WS", "v1.0R", "v1.00.16", 8, 10, "v3.01.347"}}, draftFixtureModels...)
	for _, model := range models {
		if model.protocol == "" {
			continue
		}
		t.Run(model.model, func(t *testing.T) {
			p := withFixtureWriteDigest(profileForFixture(t, model))
			overrides := model.overrides(t)
			overrides["/"] = loginPage + fmt.Sprintf(`<script src="%s"></script>`, p.writeBundle.path)
			var mu sync.Mutex
			mode, mask, gateway, writes := "static", "255.255.255.0", "192.0.2.1", 0
			target, _ := newFixture(t, overrides, func(w http.ResponseWriter, r *http.Request) bool {
				mu.Lock()
				defer mu.Unlock()
				switch r.URL.Path {
				case p.writeBundle.path:
					fmt.Fprint(w, fixtureBundle)
				case managementIPv4Path:
					fmt.Fprintf(w, `{"restful_res":{"errCode":0,"mgmtInterface":{"vlanID":1,"configuration":%q,"IP":"192.0.2.20","submask":%q,"defaultGateway":%q,"dns1IP":"192.0.2.53","dns2IP":"0.0.0.0","uplinkPort":"1","dhcpOption43":"","dnsSuffix":"fixture.example"}}}`, mode, mask, gateway)
				case managementIPv4Path + "_autosave":
					writes++
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
						r.Method != http.MethodPatch || r.Header.Get("Authorization") != "Bearer fixture-token" {
						t.Errorf("invalid authenticated management PATCH: %v", err)
					}
					mode, mask, gateway = "static", "255.255.255.128", "192.0.2.2"
					if writes == 2 {
						mode = "dhcp"
					}
					want := map[string]any{"vlanID": float64(1), "configuration": mode, "IP": "192.0.2.20",
						"submask": mask, "defaultGateway": gateway, "dns1IP": "192.0.2.53", "dns2IP": "0.0.0.0"}
					if !reflect.DeepEqual(body, want) {
						t.Errorf("body = %v, want %v", body, want)
					}
					fmt.Fprint(w, `{"restful_res":{"errCode":0}}`)
				default:
					return false
				}
				return true
			})
			connection, err := connect(t.Context(), target, true, credentials(t), []profile{p})
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Close()
			for _, intent := range []*switches.ManagementIPv4Intent{
				{Address: new("192.0.2.20/25"), Gateway: new("192.0.2.2")},
				{Mode: new(switches.IPv4DHCP)},
			} {
				got, err := connection.Mutate(t.Context(), switches.Mutation{
					Resource: "management_ipv4", Action: "update", ManagementIPv4: intent,
				}, true)
				if err != nil || !got.Changed || got.Verification != "verified" {
					t.Fatalf("apply = %+v, %v", got, err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if writes != 2 {
				t.Fatalf("writes = %d, want 2", writes)
			}
		})
	}
}

func TestStockManagementIPv4Preview(t *testing.T) {
	models := append([]draftFixtureModel{{"TEG-3102WS", "v1.0R", "v1.00.16", 8, 10, "v3.01.347"}}, draftFixtureModels...)
	for _, model := range models {
		if model.protocol == "" {
			continue
		}
		t.Run(model.model, func(t *testing.T) {
			conn := connectStockReadFixture(t, model, model.overrides(t), nil)
			if conn.ManagementIPv4Plan == nil {
				t.Fatal("missing management IPv4 preview")
			}
			before, err := conn.ManagementIPv4Read.ManagementIPv4(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			address := "192.0.2.21/24"
			noDNS := []string{}
			result, err := conn.ManagementIPv4Plan.PlanManagementIPv4(t.Context(), switches.ManagementIPv4Intent{
				Address: &address, NameServers: &noDNS, Expected: &before,
			})
			want := switches.ManagementIPv4{
				Interface: "Vlan1", Mode: switches.IPv4Static, NameServers: []string{},
				Configured: &switches.IPv4Network{Address: address, Gateway: "192.0.2.1"},
			}
			if err != nil || !result.Changed || !reflect.DeepEqual(result.Before, before) || !reflect.DeepEqual(result.After, want) {
				t.Fatalf("management preview = %#v, error %v", result, err)
			}
			current, err := conn.ManagementIPv4Read.ManagementIPv4(t.Context())
			if err != nil || !reflect.DeepEqual(current, before) {
				t.Fatalf("running state after preview = %#v, error %v", current, err)
			}

			dhcp := switches.IPv4DHCP
			result, err = conn.ManagementIPv4Plan.PlanManagementIPv4(t.Context(), switches.ManagementIPv4Intent{Mode: &dhcp})
			want = switches.ManagementIPv4{Interface: "Vlan1", Mode: dhcp, NameServers: []string{}}
			if err != nil || !result.Changed || !reflect.DeepEqual(result.After, want) {
				t.Fatalf("DHCP preview = %#v, error %v", result, err)
			}
		})
	}
}

func TestStockManagementIPv4PreviewRejectsInvalidOrStaleSettings(t *testing.T) {
	model := draftFixtureModels[0]
	conn := connectStockReadFixture(t, model, model.overrides(t), nil)
	if conn.ManagementIPv4Plan == nil {
		t.Fatal("missing management IPv4 preview")
	}
	static, dhcp := switches.IPv4Static, switches.IPv4DHCP
	otherSubnet, subnetID, broadcast := "198.51.100.20/24", "192.0.2.0/24", "192.0.2.255/24"
	selfGateway := "192.0.2.20"
	threeDNS := []string{"192.0.2.53", "192.0.2.54", "192.0.2.55"}
	dns := []string{"192.0.2.53"}
	for _, tc := range []struct {
		name   string
		intent switches.ManagementIPv4Intent
		err    error
	}{
		{"preserved gateway on different subnet", switches.ManagementIPv4Intent{Address: &otherSubnet}, switches.ErrInvalidRequest},
		{"network address", switches.ManagementIPv4Intent{Address: &subnetID}, switches.ErrInvalidRequest},
		{"broadcast address", switches.ManagementIPv4Intent{Address: &broadcast}, switches.ErrInvalidRequest},
		{"same address gateway", switches.ManagementIPv4Intent{Gateway: &selfGateway}, switches.ErrInvalidRequest},
		{"three name servers", switches.ManagementIPv4Intent{NameServers: &threeDNS}, switches.ErrInvalidRequest},
		{"manual DNS while DHCP", switches.ManagementIPv4Intent{Mode: &dhcp, NameServers: &dns}, switches.ErrInvalidRequest},
		{"stale baseline", switches.ManagementIPv4Intent{Mode: &static, Expected: &switches.ManagementIPv4{Mode: dhcp}}, switches.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := conn.ManagementIPv4Plan.PlanManagementIPv4(t.Context(), tc.intent); !errors.Is(err, tc.err) {
				t.Fatalf("preview error = %v, want %v", err, tc.err)
			}
		})
	}
}

func TestStockManagementIPv4PreviewFromDHCPDoesNotAssumeRetainedValues(t *testing.T) {
	model := draftFixtureModels[0]
	overrides := model.overrides(t)
	overrides[managementIPv4Path] = strings.Replace(managementReply, `"static"`, `"dhcp"`, 1)
	conn := connectStockReadFixture(t, model, overrides, nil)
	if conn.ManagementIPv4Plan == nil {
		t.Fatal("missing management IPv4 preview")
	}
	static, address, clearGateway := switches.IPv4Static, "192.0.2.20/24", ""
	clearDNS := []string{}
	intent := switches.ManagementIPv4Intent{Mode: &static, Address: &address}
	if _, err := conn.ManagementIPv4Plan.PlanManagementIPv4(t.Context(), intent); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("preview accepted an implicit gateway and DNS: %v", err)
	}
	intent.Gateway, intent.NameServers = &clearGateway, &clearDNS
	result, err := conn.ManagementIPv4Plan.PlanManagementIPv4(t.Context(), intent)
	want := switches.ManagementIPv4{
		Interface: "Vlan1", Mode: static, Configured: &switches.IPv4Network{Address: address}, NameServers: []string{},
	}
	if err != nil || !result.Changed || !reflect.DeepEqual(result.After, want) {
		t.Fatalf("static preview = %#v, error %v", result, err)
	}
}
