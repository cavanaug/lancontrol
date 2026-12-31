package arubainstant

import "testing"

func TestWiredStatusSharesQualifiedSession(t *testing.T) {
	for _, mode := range []string{"Standalone", "Cluster"} {
		t.Run(mode, func(t *testing.T) {
			f := stock(mode)
			f.extra = map[string]string{"show port status": wiredStatusFixture, "show port status details": wiredDetailsFixture}
			ap, err := qualify(t.Context(), f, true)
			if err != nil {
				t.Fatal(err)
			}
			defer ap.Close()
			wired := ap.WiredConnection()
			if mode == "Cluster" {
				if wired != nil || len(f.commands) != 2 {
					t.Fatalf("cluster admitted wired inventory: %v", f.commands)
				}
				return
			}
			if wired == nil || wired.Services.Status == nil || wired.Services.VLAN != nil || wired.Services.Inventory != nil || wired.Services.PortVLAN != nil || wired.Services.InterfaceWrite != nil {
				t.Fatal("incorrect wired capabilities")
			}
			ports, err := wired.Status.PortStatus(t.Context())
			if err != nil || len(ports) != 2 || ports[0].Port != "eth0" || ports[0].Negotiated != "2500 Mbps Full" || ports[1].Port != "eth1" {
				t.Fatalf("ports=%+v error=%v", ports, err)
			}
		})
	}
}
