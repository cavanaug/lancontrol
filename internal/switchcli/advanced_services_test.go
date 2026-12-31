package switchcli

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestParseAdvancedCommand(t *testing.T) {
	for _, tt := range []struct {
		port, command, resource, action string
	}{
		{"", "qos global scheduler wrr weights 1,2,3,4,5,6,7,8", "qos", "update"},
		{"", "spanning-tree mst configuration revision 42", "mstp_region", "update"},
		{"", "spanning-tree mst configuration instance 2 create vlan 101-103,200", "mstp_instances", "create"},
		{"", "no spanning-tree mst configuration instance 2", "mstp_instances", "delete"},
		{"", "spanning-tree mst 2 priority 4096", "mstp_instances", "update"},
		{"", "ip arp inspection vlan 42", "arp_inspection", "update"},
		{"7", "no ip arp inspection trust", "arp_inspection", "update"},
		{"", "ip arp inspection validate src-mac dst-mac ip", "arp_inspection", "update"},
		{"", "spanning-tree mode rstp", "", ""},
		{"7", "qos cos 3", "", ""},
	} {
		t.Run(tt.command, func(t *testing.T) {
			got, handled, err := parseAdvancedCommand(tt.port, strings.Fields(tt.command))
			if err != nil || handled != (tt.resource != "") || got.Resource != tt.resource || got.Action != tt.action {
				t.Fatalf("parse = %+v, %t, %v", got, handled, err)
			}
		})
	}
}

func TestParseAdvancedCommandRejectsInvalidInputs(t *testing.T) {
	for _, tt := range []struct{ port, command string }{
		{"", "ip arp inspection vlan 4095"},
		{"", "ip arp inspection vlan 10,11"},
		{"", "ip arp inspection trust"},
		{"7", "ip arp inspection validate ip"},
		{"", "ip arp inspection validate ip ip"},
		{"7", "qos global trust cos"},
		{"", "qos global wrr-weights 1,-1"},
		{"", "spanning-tree mst configuration revision 65536"},
		{"", "spanning-tree mst configuration instance 2 vlan 100-105,103"},
		{"", "spanning-tree mst 2 priority 3000"},
	} {
		t.Run(tt.command, func(t *testing.T) {
			if _, handled, err := parseAdvancedCommand(tt.port, strings.Fields(tt.command)); !handled || err == nil {
				t.Fatalf("parse: handled = %t, err = %v", handled, err)
			}
		})
	}
}

func TestConfigureAdvancedMSTPInstanceStagesFromBaseline(t *testing.T) {
	ctx := context.Background()
	device := &advancedMSTPTestDevice{baseline: switches.MSTP{
		Enabled: true, Protocol: "mstp", Region: &switches.MSTPRegion{Name: "lab"},
		Instances: []switches.MSTPInstance{{ID: 1, VLANs: []int{20}, Priority: 32768}},
	}}
	c := console{device: &switches.Connection{Services: switches.Services{MSTPRead: device, MSTPInstanceWrite: device}}}
	for _, command := range []string{
		"spanning-tree mst configuration instance 2 vlan 100-101",
		"spanning-tree mst 2 priority 8192",
	} {
		if handled, err := c.configureAdvanced(ctx, strings.Fields(command)); !handled || err != nil {
			t.Fatalf("%s: handled = %t, err = %v", command, handled, err)
		}
	}
	if device.reads != 1 || device.calls != 0 {
		t.Fatalf("staging read the baseline %d times and called the writer %d times", device.reads, device.calls)
	}
	change := c.plan.Change()
	if change.BeforeSettings == nil || change.AfterSettings == nil ||
		!slices.Contains(*change.AfterSettings, "spanning-tree mst 2 priority 8192") ||
		slices.Contains(*change.BeforeSettings, "spanning-tree mst 2 priority 8192") {
		t.Fatalf("missing staged MSTP instance delta: %+v", change)
	}
	if handled, err := c.configureAdvanced(ctx, strings.Fields("spanning-tree mst 1 priority 8192")); !handled || err == nil {
		t.Fatalf("different instance while pending: handled = %t, err = %v", handled, err)
	}
	if err := c.plan.Check(ctx); err != nil {
		t.Fatal(err)
	}
	wantVLANs := []int{100, 101}
	if device.apply || device.intent.Action != "create" || device.intent.ID != 2 ||
		!slices.Equal(device.intent.VLANs, wantVLANs) || device.intent.Priority == nil || *device.intent.Priority != 8192 ||
		device.intent.Expected == nil || len(device.intent.Expected.Instances) != 1 {
		t.Fatalf("commit check received %+v (apply = %t)", device.intent, device.apply)
	}
}

func TestConfigureAdvancedDAITrustPreservesBaseline(t *testing.T) {
	ctx := context.Background()
	device := &advancedDAITestDevice{baseline: switches.DAI{
		VLANs: []int{10}, Ports: []switches.DAIPort{{Port: "7"}, {Port: "8", Trusted: true}},
	}}
	c := console{
		device:     &switches.Connection{Services: switches.Services{DAIRead: device, DAIWrite: device}},
		configMode: "config-if", stagedTarget: "interface 7",
	}
	if handled, err := c.configureAdvanced(ctx, strings.Fields("ip arp inspection trust")); !handled || err != nil {
		t.Fatalf("handled = %t, err = %v", handled, err)
	}
	change := c.plan.Change()
	if change.BeforeSettings == nil || change.AfterSettings == nil ||
		strings.Count(strings.Join(*change.BeforeSettings, "\n"), "\n ip arp inspection trust") != 1 ||
		strings.Count(strings.Join(*change.AfterSettings, "\n"), "\n ip arp inspection trust") != 2 ||
		device.baseline.Ports[0].Trusted || device.intent.Port != nil {
		t.Fatal("candidate did not preserve the running DAI trust state")
	}
	if _, err := c.plan.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	got := device.intent
	if !device.apply || got.Port == nil || got.Port.Port != "7" || !*got.Port.Trusted || got.Expected.Ports[0].Trusted {
		t.Fatalf("commit received %+v (apply = %t)", got, device.apply)
	}
}

func TestMSTPPriorityEditDoesNotCancelStagedDeletion(t *testing.T) {
	device := &advancedMSTPTestDevice{baseline: switches.MSTP{Enabled: true, Protocol: "mstp",
		Region:    &switches.MSTPRegion{Name: "lab"},
		Instances: []switches.MSTPInstance{{ID: 1, VLANs: []int{42}, Priority: 32768}},
	}}
	c := console{device: &switches.Connection{Services: switches.Services{MSTPRead: device, MSTPInstanceWrite: device}}}
	if handled, err := c.configureAdvanced(t.Context(), strings.Fields("no spanning-tree mst configuration instance 1")); !handled || err != nil {
		t.Fatalf("stage deletion: %t, %v", handled, err)
	}
	if _, err := c.configureAdvanced(t.Context(), strings.Fields("spanning-tree mst 1 priority 32768")); err == nil {
		t.Fatal("priority edit silently replaced a staged deletion")
	}
	if err := c.plan.Check(t.Context()); err != nil || device.intent.Action != "delete" || !c.pending() {
		t.Fatalf("deletion was not preserved: %+v, %v", device.intent, err)
	}
}

func TestConfigureAdvancedGlobalQoSDiscardsStagedWeightsForStrictPriority(t *testing.T) {
	ctx := context.Background()
	device := &advancedQoSTestDevice{baseline: switches.QoSGlobal{
		Enabled: true, Scheduler: switches.QoSSchedulerWRR, WRRWeights: []int{1, 1, 1, 1, 1, 1, 1, 1},
	}}
	c := console{device: &switches.Connection{Services: switches.Services{QoSGlobalRead: device, QoSGlobalWrite: device}}}
	for _, command := range []string{
		"qos global wrr-weights 2,2,2,2,2,2,2,2",
		"qos global scheduler strict-priority",
	} {
		if handled, err := c.configureAdvanced(ctx, strings.Fields(command)); !handled || err != nil {
			t.Fatalf("%s: handled = %t, err = %v", command, handled, err)
		}
	}
	change := c.plan.Change()
	if change.AfterSettings == nil || !slices.Equal(*change.AfterSettings, []string{
		"qos global enable", "qos global scheduler strict-priority",
	}) {
		t.Fatalf("strict priority diff contains unexpected settings: %+v", change)
	}
	if err := c.plan.Check(ctx); err != nil {
		t.Fatal(err)
	}
	got := device.intent
	if got.Scheduler == nil || *got.Scheduler != switches.QoSSchedulerStrict || got.WRRWeights != nil ||
		got.Expected == nil || got.Expected.WRRWeights[0] != 1 {
		t.Fatalf("commit check received %+v", got)
	}
}

type advancedMSTPTestDevice struct {
	baseline switches.MSTP
	reads    int
	calls    int
	intent   switches.MSTPInstanceIntent
	apply    bool
}

func (d *advancedMSTPTestDevice) MSTP(context.Context) (switches.MSTP, error) {
	d.reads++
	return d.baseline, nil
}

func (d *advancedMSTPTestDevice) MutateMSTPInstance(_ context.Context, intent switches.MSTPInstanceIntent, apply bool) (switches.Result, error) {
	d.calls++
	d.intent, d.apply = intent, apply
	return switches.Result{}, nil
}

type advancedDAITestDevice struct {
	baseline switches.DAI
	intent   switches.DAIIntent
	apply    bool
}

func (d *advancedDAITestDevice) DAI(context.Context) (switches.DAI, error) {
	return d.baseline, nil
}

func (d *advancedDAITestDevice) MutateDAI(_ context.Context, intent switches.DAIIntent, apply bool) (switches.Result, error) {
	d.intent, d.apply = intent, apply
	return switches.Result{Changed: apply}, nil
}

type advancedQoSTestDevice struct {
	baseline switches.QoSGlobal
	intent   switches.QoSGlobalIntent
}

func (d *advancedQoSTestDevice) QoSGlobal(context.Context) (switches.QoSGlobal, error) {
	return d.baseline, nil
}

func (d *advancedQoSTestDevice) MutateQoSGlobal(_ context.Context, intent switches.QoSGlobalIntent, _ bool) (switches.Result, error) {
	d.intent = intent
	return switches.Result{}, nil
}
