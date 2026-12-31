package trendnetrpc_test

import (
	"errors"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switchclient"
)

func TestRPCInterfaceStatusDoesNotReadConfiguration(t *testing.T) {
	f := newRSTPFixture(t)
	f.link = "1"
	f.portDescriptions = map[int]string{7: "uplink"}
	c := openNarrowReadClient(t, f)

	f.mu.Lock()
	for _, template := range []string{"dot1qVlanStaticEntry", "dot1qPortVlanEntry", "laPortChannelEntry"} {
		f.readOverrides[template] = nil // Native request fails.
	}
	var reads []string
	f.readPage = func(template string, _, _ int) any {
		reads = append(reads, template)
		return nil
	}
	f.mu.Unlock()

	rows, err := c.InterfaceStatus(t.Context())
	if err != nil || len(rows) != 28 {
		t.Fatalf("interface status: %d rows, %v", len(rows), err)
	}
	port := rows[6]
	if port.Port != "7" || port.Enabled == nil || !*port.Enabled || port.LinkUp == nil || !*port.LinkUp ||
		port.Description == nil || *port.Description != "uplink" {
		t.Fatalf("interface 7 status: %+v", port)
	}
	f.mu.Lock()
	if !slices.Equal(reads, []string{"sysSystemInfo"}) || f.physicalReads != 1 || len(f.writes) != 0 {
		t.Errorf("interface status reads = %v and %d physical table reads; writes = %v", reads, f.physicalReads, f.writes)
	}
	f.ports = 27
	f.mu.Unlock()
	if rows, err := c.InterfaceStatus(t.Context()); err == nil || rows != nil {
		t.Fatalf("incomplete physical table returned %d rows, %v", len(rows), err)
	}
}

func TestRPCPortVLANReadDoesNotReadUnrelatedTables(t *testing.T) {
	f := newRSTPFixture(t)
	f.admission = "2"
	c := openNarrowReadClient(t, f)
	var reads []string
	f.mu.Lock()
	f.readOverrides["dot1qVlanStaticEntry"] = nil
	f.readOverrides["laPortChannelEntry"] = nil
	f.readPage = func(template string, _, _ int) any {
		reads = append(reads, template)
		return nil
	}
	f.mu.Unlock()

	rows, err := c.PortVLANs(t.Context())
	if err != nil || len(rows) != 28 || rows[0].Port != "1" || rows[0].PVID != 1 || rows[0].Admission != "tagged-only" {
		t.Fatalf("port VLANs: %d rows, %v", len(rows), err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(reads, []string{"sysSystemInfo", "dot1qPortVlanEntry"}) || f.physicalReads != 0 || len(f.writes) != 0 {
		t.Errorf("port VLAN reads = %v, physical reads = %d, writes = %v", reads, f.physicalReads, f.writes)
	}
}

func TestRPCStaticVLANReadQualifiesNativeTable(t *testing.T) {
	for _, test := range []struct {
		name      string
		untagged  string
		firmware  string
		wantReads []string
	}{
		{"valid", "80:00:00:00:00:00:00:00", "1.00.003", []string{"sysSystemInfo", "dot1qVlanStaticEntry"}},
		{"untagged outside egress", "20:00:00:00:00:00:00:00", "1.00.003", []string{"sysSystemInfo", "dot1qVlanStaticEntry"}},
		{"unknown firmware", "80:00:00:00:00:00:00:00", "9.99.999", []string{"sysSystemInfo"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newRSTPFixture(t)
			c := openNarrowReadClient(t, f)

			f.mu.Lock()
			f.readOverrides["sysSystemInfo"] = map[string]string{
				"sysInfoDescr": f.model, "sysInfoFirmwareVersion": test.firmware, "sysInfoObjectID": f.objectID,
			}
			f.readOverrides["dot1qPortVlanEntry"] = nil
			f.readOverrides["laPortChannelEntry"] = nil
			var reads []string
			f.readPage = func(template string, from, to int) any {
				reads = append(reads, template)
				if template != "dot1qVlanStaticEntry" || from != 1 || to != 25 {
					return nil
				}
				return []map[string]string{
					{"Count": "2", "dot1qVlanStaticVlanId": "42", "dot1qVlanStaticName": "Lab",
						"dot1qVlanStaticEgressPorts": "c0:00:00:00:00:00:00:00", "dot1qVlanStaticUntaggedPorts": test.untagged},
					{"Count": "2", "dot1qVlanStaticVlanId": "1", "dot1qVlanStaticName": "DefaultVLAN",
						"dot1qVlanStaticEgressPorts": f.vlanBitmap, "dot1qVlanStaticUntaggedPorts": f.vlanBitmap},
				}
			}
			f.mu.Unlock()

			rows, err := c.StaticVLANs(t.Context())
			f.mu.Lock()
			if !slices.Equal(reads, test.wantReads) || f.physicalReads != 0 || len(f.writes) != 0 {
				t.Errorf("static VLAN reads = %v and %d physical table reads; writes = %v", reads, f.physicalReads, f.writes)
			}
			f.mu.Unlock()
			switch test.name {
			case "unknown firmware":
				if !errors.Is(err, switchclient.ErrUnsupported) || rows != nil {
					t.Fatalf("unqualified static VLANs = %+v, %v", rows, err)
				}
			case "untagged outside egress":
				if err == nil || rows != nil {
					t.Fatalf("malformed static VLANs = %+v, %v", rows, err)
				}
			default:
				if err != nil || len(rows) != 2 || rows[0].ID != 1 || rows[1].ID != 42 || rows[1].Name != "Lab" ||
					!slices.Equal(rows[1].Tagged, []string{"2"}) || !slices.Equal(rows[1].Untagged, []string{"1"}) {
					t.Fatalf("static VLANs = %+v, %v", rows, err)
				}
				if _, err := c.VLANs(t.Context()); err == nil {
					t.Fatal("full VLAN inventory read accepted the failed native PVID table")
				}
			}
		})
	}
}

func openNarrowReadClient(t *testing.T, f *rstpFixture) *switchclient.Client {
	t.Helper()
	return openRPCFixtureClient(t, f, true)
}

func openRPCFixtureClient(t *testing.T, f *rstpFixture, verifiedOnly bool) *switchclient.Client {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	client, err := switchclient.Connect(t.Context(), switchclient.Config{
		Host: server.URL, Username: "fixture-user", Password: "fixture-password", AllowHTTP: true, VerifiedOnly: verifiedOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}
