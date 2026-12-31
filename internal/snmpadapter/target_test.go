package snmpadapter

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type fixtureSession struct {
	device switchclient.Device
	system func(context.Context) (switchclient.SystemInfo, error)
	ports  func(context.Context) ([]switchclient.InterfaceStatus, error)
	closed func()
}

func (s fixtureSession) Device() switchclient.Device { return s.device }

func (s fixtureSession) SystemInfo(ctx context.Context) (switchclient.SystemInfo, error) {
	return s.system(ctx)
}

func (s fixtureSession) InterfaceStatus(ctx context.Context) ([]switchclient.InterfaceStatus, error) {
	return s.ports(ctx)
}

func (s fixtureSession) Close() {
	if s.closed != nil {
		s.closed()
	}
}

func startTarget(t *testing.T, opts RefreshOptions, connect dialSwitch) *Target {
	t.Helper()
	target, err := newTarget(t.Name(), filepath.Join(t.TempDir(), "indices.json"), opts, connect)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- target.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("target did not stop after cancellation")
		}
	})
	return target
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !condition() {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("target did not publish the expected state")
		}
	}
}

const countOID = ".1.3.6.1.2.1.2.1.0"
const descrOID = ".1.3.6.1.2.1.1.1.0"
const nameOID = ".1.3.6.1.2.1.1.5.0"

func TestTargetRejectsQualifiedNativeSNMPBeforeReading(t *testing.T) {
	var reads, closes atomic.Int32
	target := startTarget(t, DefaultRefreshOptions(), func(context.Context) (switchSession, error) {
		return fixtureSession{
			device: switchclient.Device{Brand: "NETGEAR", Model: "GS308T", Firmware: "1.0.5.12", Boot: "1.0.0.1"},
			ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
				reads.Add(1)
				return []switchclient.InterfaceStatus{{Port: "g1"}}, nil
			},
			closed: func() { closes.Add(1) },
		}, nil
	})
	target.Demand(PortGroup)
	waitFor(t, func() bool {
		return target.Health().ConnectionError != nil || target.View().Get(countOID).Status == Found
	})
	if err := target.Health().ConnectionError; err == nil || reads.Load() != 0 || closes.Load() != 1 {
		t.Fatalf("qualified native target: error=%v, reads=%d, closes=%d", err, reads.Load(), closes.Load())
	}
	if target.View().Get(countOID).Status != Unavailable || target.View().Get(descrOID).Status != Unavailable {
		t.Fatal("rejected switch published backend data")
	}
}

func TestTargetAdmitsNativeSNMPOnlyForOptInOrUnqualifiedIdentity(t *testing.T) {
	qualified := switchclient.Device{Brand: "NETGEAR", Model: "GS308T", Firmware: "1.0.5.12", Boot: "1.0.0.1"}
	otherBoot := qualified
	otherBoot.Boot = "1.0.0.2"
	partial := switchclient.Device{Brand: "TRENDnet", Model: "TEG-3102WS", Hardware: "v1.0R", Firmware: "v1.00.16"}

	for _, tc := range []struct {
		name   string
		device switchclient.Device
		optIn  bool
	}{
		{name: "explicit opt-in", device: qualified, optIn: true},
		{name: "different bootloader", device: otherBoot},
		{name: "incomplete native qualification", device: partial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, err := newTarget("access", filepath.Join(t.TempDir(), "indices.json"), DefaultRefreshOptions(),
				func(context.Context) (switchSession, error) {
					return fixtureSession{device: tc.device, ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
						return []switchclient.InterfaceStatus{{Port: "1"}}, nil
					}}, nil
				})
			if err != nil {
				t.Fatal(err)
			}
			target.allowNativeSNMPTargets = tc.optIn
			worker := targetWorker{target: target}
			defer worker.disconnect()
			worker.refreshGroups(t.Context(), PortGroup)
			if got := target.View().Get(countOID); got.Status != Found || got.Binding.Value != int32(1) {
				t.Fatalf("port count = %+v, connection error = %v", got, target.Health().ConnectionError)
			}
		})
	}
}

func TestTargetRefreshesOnlyRequestedGroupsAndCoalescesDemand(t *testing.T) {
	var connects, ports, system atomic.Int32
	opts := DefaultRefreshOptions()
	target := startTarget(t, opts, func(context.Context) (switchSession, error) {
		connects.Add(1)
		return fixtureSession{
			device: switchclient.Device{Model: "edge"},
			ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
				ports.Add(1)
				return []switchclient.InterfaceStatus{{Port: "9"}}, nil
			},
			system: func(context.Context) (switchclient.SystemInfo, error) {
				system.Add(1)
				return switchclient.SystemInfo{
					Device:     switchclient.Device{Model: "edge"},
					SystemInfo: switches.SystemInfo{Settings: &switches.SystemSettings{Name: new("closet")}},
				}, nil
			},
		}, nil
	})
	// Uptime and unsupported OIDs do not generate switch traffic.
	target.Demand(target.View().Get(".1.3.6.1.2.1.1.3.0").Demand)
	target.Demand(target.View().Get(".1.3.6.1.2.1.1.2.0").Demand)
	time.Sleep(20 * time.Millisecond)
	if connects.Load() != 0 {
		t.Fatal("a target with no backend demand connected to the switch")
	}

	for range 100 {
		target.Demand(target.View().Get(countOID).Demand)
	}
	waitFor(t, func() bool { return target.View().Get(countOID).Status == Found })
	if system.Load() != 0 {
		t.Fatal("a port query polled system metadata")
	}
	if got := target.View().Get(descrOID); got.Status != Found || got.Binding.Value != "edge" || got.Demand != 0 {
		t.Fatalf("sysDescr should already be cached from login: %+v", got)
	}
	if got := target.View().Get(nameOID); got.Status != Unavailable || got.Demand != SystemGroup {
		t.Fatalf("login should not make unread settings fresh: %+v", got)
	}

	for range 100 {
		view := target.View()
		target.Demand(view.Get(countOID).Demand | view.Get(nameOID).Demand)
	}
	waitFor(t, func() bool { return target.View().Get(nameOID).Binding.Value == "closet" })
	if connects.Load() != 1 || ports.Load() != 1 || system.Load() != 1 {
		t.Fatalf("poll burst made %d connects, %d port reads, %d system reads", connects.Load(), ports.Load(), system.Load())
	}
}

func TestTargetIdentityRequestNeedsOnlyLogin(t *testing.T) {
	target := startTarget(t, DefaultRefreshOptions(), func(context.Context) (switchSession, error) {
		// No physical port or settings reads are available on this fixture.
		return fixtureSession{device: switchclient.Device{Model: "edge"}}, nil
	})
	target.Demand(target.View().Get(descrOID).Demand)
	waitFor(t, func() bool { return target.View().Get(descrOID).Binding.Value == "edge" })
	if got := target.View().Get(nameOID); got.Status != Unavailable {
		t.Fatalf("sysName = %+v; only device identity was read", got)
	}
}

func TestTargetDropsDemandCoalescedDuringSlowRefresh(t *testing.T) {
	opts := DefaultRefreshOptions()
	opts.PortInterval = time.Millisecond
	started, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	target := startTarget(t, opts, func(context.Context) (switchSession, error) {
		return fixtureSession{
			ports: func(ctx context.Context) ([]switchclient.InterfaceStatus, error) {
				if reads.Add(1) == 1 {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return []switchclient.InterfaceStatus{{Port: "9"}}, nil
			},
			system: func(context.Context) (switchclient.SystemInfo, error) {
				return switchclient.SystemInfo{}, nil
			},
		}, nil
	})
	target.Demand(PortGroup)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first port read did not start")
	}
	// Queue another request after the refresh interval, while the first read
	// is still running. The system refresh confirms the worker handled it.
	time.Sleep(5 * opts.PortInterval)
	target.Demand(PortGroup | SystemGroup)
	close(release)
	waitFor(t, func() bool { return !target.Health().System.LastSuccess.IsZero() })
	if got := reads.Load(); got != 1 {
		t.Fatalf("one burst caused %d port reads", got)
	}
}

func TestTargetPinsSnapshotAndExpiresGroupsIndependently(t *testing.T) {
	opts := DefaultRefreshOptions()
	opts.PortInterval = time.Millisecond
	var reads atomic.Int32
	target := startTarget(t, opts, func(context.Context) (switchSession, error) {
		return fixtureSession{
			device: switchclient.Device{Model: "edge"},
			ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
				rows := []switchclient.InterfaceStatus{{Port: "9"}}
				switch reads.Add(1) {
				case 1:
				case 2:
					rows = append(rows, switchclient.InterfaceStatus{Port: "2"})
				default:
					return nil, errors.New("no newer port sample")
				}
				return rows, nil
			},
			system: func(context.Context) (switchclient.SystemInfo, error) {
				return switchclient.SystemInfo{
					Device:     switchclient.Device{Model: "edge"},
					SystemInfo: switches.SystemInfo{Settings: &switches.SystemSettings{Name: new("closet")}},
				}, nil
			},
		}, nil
	})
	target.Demand(PortGroup | SystemGroup)
	waitFor(t, func() bool {
		return target.View().Get(countOID).Status == Found && !target.Health().System.LastSuccess.IsZero()
	})
	first := target.View()
	waitFor(t, func() bool {
		if target.View().Get(countOID).Binding.Value == int32(2) {
			return true
		}
		target.Demand(PortGroup)
		return false
	})
	sampled := target.Health().Ports.LastSuccess
	if got := target.viewAt(sampled.Add(opts.PortMaxAge)).Get(countOID); got.Status != Unavailable {
		t.Errorf("port data at freshness deadline = %+v", got)
	}
	if got := target.viewAt(sampled.Add(opts.PortMaxAge)).Get(descrOID); got.Status != Found {
		t.Errorf("port expiry hid fresh system data: %+v", got)
	}
	if got := target.viewAt(sampled.Add(opts.PortMaxAge)).Get(nameOID).Binding.Value; got != "closet" {
		t.Errorf("port expiry hid fresh sysName: %v", got)
	}
	if got := first.Get(countOID).Binding.Value; got != int32(1) {
		t.Errorf("the first request now sees %v ports; want 1", got)
	}
}

func TestTargetReconnectionDoesNotBlockOtherSwitch(t *testing.T) {
	opts := DefaultRefreshOptions()
	opts.PortInterval = time.Millisecond
	opts.Timeout = 50 * time.Millisecond
	started, release := make(chan struct{}), make(chan struct{})
	var sessions atomic.Int32
	slow := startTarget(t, opts, func(context.Context) (switchSession, error) {
		first := sessions.Add(1) == 1
		return fixtureSession{
			ports: func(ctx context.Context) ([]switchclient.InterfaceStatus, error) {
				if first {
					close(started)
					select {
					case <-release:
						return nil, errors.New("expired session")
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return []switchclient.InterfaceStatus{{Port: "9"}, {Port: "10"}}, nil
			},
		}, nil
	})
	fast := startTarget(t, opts, func(context.Context) (switchSession, error) {
		return fixtureSession{ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
			return []switchclient.InterfaceStatus{{Port: "1"}}, nil
		}}, nil
	})
	slow.Demand(PortGroup)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first slow read never started")
	}
	fast.Demand(PortGroup)
	waitFor(t, func() bool { return fast.View().Get(countOID).Binding.Value == int32(1) })
	close(release)
	waitFor(t, func() bool { return slow.Health().Ports.LastError != nil })
	if got := slow.View().Get(countOID); got.Status != Unavailable {
		t.Fatalf("failed target returned inventory: %+v", got)
	}
	waitFor(t, func() bool {
		slow.Demand(PortGroup)
		return slow.View().Get(countOID).Binding.Value == int32(2)
	})
	if got := fast.View().Get(countOID).Binding.Value; got != int32(1) {
		t.Fatalf("second target replaced the first target's view: %v", got)
	}
}

func TestTargetFailedRefreshKeepsOnlyBoundedLastKnownGoodData(t *testing.T) {
	opts := DefaultRefreshOptions()
	opts.PortInterval = time.Millisecond
	var reads atomic.Int32
	target := startTarget(t, opts, func(context.Context) (switchSession, error) {
		return fixtureSession{
			ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
				if reads.Add(1) == 1 {
					return []switchclient.InterfaceStatus{{Port: "9"}}, nil
				}
				return nil, switchclient.ErrUnsupported
			},
		}, nil
	})
	target.Demand(PortGroup)
	waitFor(t, func() bool { return target.View().Get(countOID).Status == Found })
	firstSample := target.Health().Ports.LastSuccess
	waitFor(t, func() bool {
		if target.Health().Ports.LastError != nil {
			return true
		}
		target.Demand(PortGroup)
		return false
	})
	if got := target.Health().Ports.LastSuccess; got != firstSample {
		t.Fatalf("failed refresh reset the age of the old observation: %v", got)
	}
	if got := target.View().Get(countOID).Binding.Value; got != int32(1) {
		t.Fatalf("failed refresh replaced the prior count with %v", got)
	}
	if got := target.viewAt(firstSample.Add(opts.PortMaxAge)).Get(countOID); got.Status != Unavailable {
		t.Fatalf("expired inventory after failure = %+v", got)
	}
}

func TestMixedDemandDoesNotStarveSystemWhenPortReadsFail(t *testing.T) {
	opts := DefaultRefreshOptions()
	opts.PortInterval = time.Millisecond
	target := startTarget(t, opts, func(context.Context) (switchSession, error) {
		return fixtureSession{
			ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
				return nil, errors.New("port status is unavailable")
			},
			system: func(context.Context) (switchclient.SystemInfo, error) {
				return switchclient.SystemInfo{
					SystemInfo: switches.SystemInfo{Settings: &switches.SystemSettings{Name: new("edge")}},
				}, nil
			},
		}, nil
	})
	waitFor(t, func() bool {
		view := target.View()
		if view.Get(nameOID).Binding.Value == "edge" {
			return true
		}
		target.Demand(view.Get(countOID).Demand | view.Get(nameOID).Demand)
		return false
	})
	if got := target.View().Get(countOID); got.Status != Unavailable {
		t.Fatalf("failed port group was treated as fresh: %+v", got)
	}
}

type vlanFixtureSession struct {
	fixtureSession
	vlans func(context.Context) ([]switchclient.VLAN, error)
}

func (s vlanFixtureSession) MACTable(context.Context) ([]switches.MACEntry, error) {
	panic("unexpected MAC table read")
}

func (s vlanFixtureSession) LLDPLocal(context.Context) (switches.LLDPLocal, error) {
	return switches.LLDPLocal{}, switchclient.ErrUnsupported
}

func (s vlanFixtureSession) StaticVLANs(ctx context.Context) ([]switchclient.VLAN, error) {
	return s.vlans(ctx)
}

func TestTargetVLANRequestReusesPortInventory(t *testing.T) {
	var ports, vlans atomic.Int32
	target := startTarget(t, DefaultRefreshOptions(), func(context.Context) (switchSession, error) {
		return vlanFixtureSession{
			fixtureSession: fixtureSession{
				ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
					ports.Add(1)
					return []switchclient.InterfaceStatus{{Port: "7"}, {Port: "9"}}, nil
				},
			},
			vlans: func(context.Context) ([]switchclient.VLAN, error) {
				vlans.Add(1)
				return []switchclient.VLAN{{ID: 10, Untagged: []string{"7"}, Tagged: []string{"9"}}}, nil
			},
		}, nil
	})
	const egress = ".1.3.6.1.2.1.17.7.1.4.3.1.2.10"
	target.Demand(target.View().Get(egress).Demand)
	waitFor(t, func() bool { return target.View().Get(egress).Binding.Value == "\xc0" })
	if got := target.View().Get(countOID).Binding.Value; got != int32(2) {
		t.Fatalf("VLAN dependency did not cache the port count: %v", got)
	}
	if ports.Load() != 1 || vlans.Load() != 1 {
		t.Fatalf("one VLAN query made %d port reads and %d VLAN reads", ports.Load(), vlans.Load())
	}
}

type pvidFixtureSession struct {
	fixtureSession
	pvids []switches.PortVLAN
}

func (s pvidFixtureSession) PortVLANs(context.Context) ([]switches.PortVLAN, error) {
	return s.pvids, nil
}

func TestInvalidatedPortMappingRefreshesPVIDBeforeOldDeadline(t *testing.T) {
	for _, changed := range []string{"port mapping", "device identity"} {
		t.Run(changed, func(t *testing.T) {
			model, port := "old", "9"
			target, err := newTarget("test", filepath.Join(t.TempDir(), "indices.json"), DefaultRefreshOptions(),
				func(context.Context) (switchSession, error) {
					return pvidFixtureSession{
						fixtureSession: fixtureSession{
							device: switchclient.Device{Model: model},
							ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
								return []switchclient.InterfaceStatus{{Port: port}}, nil
							},
						},
						pvids: []switches.PortVLAN{{Port: "9", PVID: 100}, {Port: "7", PVID: 200}},
					}, nil
				})
			if err != nil {
				t.Fatal(err)
			}
			worker := targetWorker{target: target}
			defer worker.disconnect()
			const pvid = ".1.3.6.1.2.1.17.7.1.4.5.1.1.1"
			worker.refreshGroups(t.Context(), PVIDGroup)
			if got := target.View().Get(pvid).Binding.Value; got != uint32(100) {
				t.Fatalf("initial bridge port PVID = %v", got)
			}

			port = "7"
			if changed == "device identity" {
				model = "replacement"
				worker.disconnect()
				if !worker.ensureSession(t.Context()) {
					t.Fatal("replacement session unavailable")
				}
			} else {
				worker.portDue = time.Time{} // The port interval has elapsed, the PVID interval has not.
				worker.refreshGroups(t.Context(), PortGroup)
			}
			worker.refreshGroups(t.Context(), PVIDGroup)
			if got := target.View().Get(pvid).Binding.Value; got != uint32(200) {
				t.Fatalf("updated bridge port PVID = %v, want 200", got)
			}
		})
	}
}

func TestTargetPVIDUsesBridgePortNumberAndIndependentDemand(t *testing.T) {
	target := startTarget(t, DefaultRefreshOptions(), func(context.Context) (switchSession, error) {
		return pvidFixtureSession{
			fixtureSession: fixtureSession{
				ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
					return []switchclient.InterfaceStatus{{Port: "7"}, {Port: "9"}, {Port: "sfp1"}}, nil
				},
			},
			pvids: []switches.PortVLAN{{Port: "7", PVID: 4095}, {Port: "9", PVID: 100},
				{Port: "sfp1", PVID: 10}, {Port: "sfp1", PVID: 20}, {Port: "missing", PVID: 1}},
		}, nil
	})
	const pvid = ".1.3.6.1.2.1.17.7.1.4.5.1.1."
	lookup := target.View().Get(pvid + "3")
	if lookup.Status != Unavailable || lookup.Demand == 0 {
		t.Fatalf("cold PVID lookup did not request a refresh: %+v", lookup)
	}
	target.Demand(lookup.Demand)
	waitFor(t, func() bool { return target.View().Get(pvid+"3").Status == Found })
	view := target.View()
	if got := view.Get(pvid + "3").Binding; got.Syntax != Gauge32 || got.Value != uint32(100) {
		t.Fatalf("bridge port 3 (ifIndex 9) PVID = %+v", got)
	}
	for _, index := range []string{"1", "2", "4", "9"} {
		if got := view.Get(pvid + index); got.Status != NoSuchInstance {
			t.Fatalf("unqualified bridge port %s gained a PVID: %+v", index, got)
		}
	}
}

type stpFixtureSession struct {
	fixtureSession
	tree switches.STPStatus
}

func (s stpFixtureSession) SpanningTree(context.Context) (switches.STPStatus, error) {
	return s.tree, nil
}

func TestTargetSpanningTreeUsesBridgePortNumbers(t *testing.T) {
	target := startTarget(t, DefaultRefreshOptions(), func(context.Context) (switchSession, error) {
		return stpFixtureSession{
			fixtureSession: fixtureSession{
				ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
					return []switchclient.InterfaceStatus{{Port: "9"}, {Port: "sfp1"}}, nil
				},
			},
			tree: switches.STPStatus{
				Enabled: true, RootBridgeID: "80:00:02:00:00:00:00:01",
				RootPort: "9", RootPathCost: new(uint32(20000)),
				Ports: []switches.STPPort{{Port: "9", State: "Forwarding"}, {Port: "sfp1", State: "Unknown"}},
			},
		}, nil
	})
	const state = ".1.3.6.1.2.1.17.2.15.1.3."
	if got := target.View().Get(state + "2"); got.Status != Unavailable || got.Demand == 0 {
		t.Fatalf("cold spanning tree lookup = %+v", got)
	} else {
		target.Demand(got.Demand)
	}
	waitFor(t, func() bool { return target.View().Get(state+"2").Status == Found })
	view := target.View()
	for oid, want := range map[string]any{
		state + "2":             int32(5),
		".1.3.6.1.2.1.17.2.5.0": "\x80\x00\x02\x00\x00\x00\x00\x01",
		".1.3.6.1.2.1.17.2.6.0": int32(20000),
		".1.3.6.1.2.1.17.2.7.0": int32(2),
	} {
		if got := view.Get(oid); got.Status != Found || got.Binding.Value != want {
			t.Errorf("GET %s = %+v, want %v", oid, got, want)
		}
	}
	if got := view.Get(state + "1"); got.Status != NoSuchInstance {
		t.Errorf("unknown spanning tree port state was emitted: %+v", got)
	}
}

func TestTargetSpanningTreeDesignatedRoot(t *testing.T) {
	const rootOID = ".1.3.6.1.2.1.17.2.5.0"
	const costOID = ".1.3.6.1.2.1.17.2.6.0"
	for _, tc := range []struct{ name, input, octets string }{
		{"TRENDnet REST", "6000.020000000010", "\x60\x00\x02\x00\x00\x00\x00\x10"},
		{"HRUI and EdgeSmart", "1000.020000000001", "\x10\x00\x02\x00\x00\x00\x00\x01"},
		{"OpenWrt", "7000.020000000002", "\x70\x00\x02\x00\x00\x00\x00\x02"},
		{"unreported", "", ""},
		{"malformed", "6000.02000000001g", ""},
		{"zero", "0000.000000000000", ""},
		{"MAC only", "02:00:00:00:00:10", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := startTarget(t, DefaultRefreshOptions(), func(context.Context) (switchSession, error) {
				return stpFixtureSession{
					fixtureSession: fixtureSession{ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
						return []switchclient.InterfaceStatus{{Port: "1"}}, nil
					}},
					tree: switches.STPStatus{Enabled: true, RootBridgeID: tc.input, RootPathCost: new(uint32(0))},
				}, nil
			})
			target.Demand(target.View().Get(costOID).Demand)
			waitFor(t, func() bool { return target.View().Get(costOID).Status == Found })
			got := target.View().Get(rootOID)
			if tc.octets == "" {
				if got.Status != NoSuchInstance {
					t.Fatalf("GET %s for %q = %+v, want NoSuchInstance", rootOID, tc.input, got)
				}
			} else if got.Status != Found || got.Binding != (Binding{rootOID, OctetString, tc.octets}) {
				t.Fatalf("GET %s for %q = status %v, binding %+v; want Found OCTET STRING %x", rootOID, tc.input, got.Status, got.Binding, tc.octets)
			}
		})
	}
}

type counterFixtureSession struct {
	fixtureSession
	counters func() []switches.PortCounters
}

func (s counterFixtureSession) InterfaceTrafficCounters(context.Context) ([]switches.PortCounters, error) {
	return s.counters(), nil
}

func TestCounterLookupRequestsASeparateRefresh(t *testing.T) {
	const rxOctets = ".1.3.6.1.2.1.31.1.1.1.6.9"
	const outDiscards = ".1.3.6.1.2.1.2.2.1.19.9"
	var counterReads atomic.Int32
	target := startTarget(t, DefaultRefreshOptions(), func(context.Context) (switchSession, error) {
		return counterFixtureSession{
			fixtureSession: fixtureSession{
				ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
					return []switchclient.InterfaceStatus{{Port: "9"}, {Port: "sfp1"}}, nil
				},
			},
			counters: func() []switches.PortCounters {
				counterReads.Add(1)
				return []switches.PortCounters{
					{Port: "9", Traffic: &switches.TrafficCounters{
						In:  switches.TrafficDirection{HCOctets: new(uint64(4294967303)), Octets: new(uint32(7))},
						Out: switches.TrafficDirection{Discards: new(uint32(0))},
					}},
					{Port: "sfp1", RXGood: 500, RXBad: 3},
				}
			},
		}, nil
	})
	target.Demand(PortGroup)
	waitFor(t, func() bool { return target.View().Get(countOID).Status == Found })
	got := target.View().Get(rxOctets)
	if got.Status != Unavailable || got.Demand != CounterGroup || counterReads.Load() != 0 {
		t.Fatalf("cold counter lookup = %+v, reads=%d; want independent counter demand", got, counterReads.Load())
	}
	target.Demand(got.Demand)
	waitFor(t, func() bool { return target.View().Get(rxOctets).Status == Found })
	view := target.View()
	for _, want := range []Binding{
		{rxOctets, Counter64, uint64(4294967303)},
		{".1.3.6.1.2.1.2.2.1.10.9", Counter32, uint32(7)},
		{outDiscards, Counter32, uint32(0)},
	} {
		if got := view.Get(want.OID); got.Status != Found || got.Binding != want {
			t.Errorf("GET %s = %+v, want %+v", want.OID, got, want)
		}
	}
	if got := view.Get(".1.3.6.1.2.1.2.2.1.14.1"); got.Status != NoSuchInstance {
		t.Fatalf("legacy bad-packet count became ifInErrors: %+v", got)
	}
}
