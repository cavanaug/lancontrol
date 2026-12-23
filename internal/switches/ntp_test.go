package switches

import (
	"errors"
	"testing"
)

func TestNTPExplicitActivationPreservesConfiguredPeers(t *testing.T) {
	before := NTPConfig{Mode: "local", PollIntervalSeconds: 300, Servers: []NTPServer{
		{Host: "192.0.2.10", Role: "primary"}, {Host: "time.example.test", Role: "secondary"},
	}}
	intent := NTPIntent{Mode: "unicast"}
	result, err := intent.PlanActivation(before, true)
	if err != nil || !result.Changed {
		t.Fatalf("activation: %+v, %v", result, err)
	}
	after := result.After.(NTPConfig)
	if after.Mode != "unicast" || after.PollIntervalSeconds != 300 || len(after.Servers) != 2 ||
		after.Servers[0] != before.Servers[0] || after.Servers[1] != before.Servers[1] {
		t.Fatalf("unexpected after: %+v", after)
	}
	if result, err := intent.PlanActivation(after, true); err != nil || result.Changed {
		t.Fatalf("repeat activation: %+v, %v", result, err)
	}
}

func TestNTPServerIntentPinsConfigurationAndIgnoresOperationalStatus(t *testing.T) {
	before := NTPConfig{
		Mode: "local", Servers: []NTPServer{{Host: "192.0.2.1", Role: "primary"}},
		Status: &NTPStatus{LastAttemptStatus: "Other"},
	}
	expected := before
	expected.Status = nil
	intent := NTPIntent{Add: &NTPServer{Host: "time.example.test"}, Expected: &expected}
	result, err := intent.Plan(before, NTPServer{Role: "secondary"}, 2)
	if err != nil || !result.Changed {
		t.Fatalf("plan = %+v, %v", result, err)
	}
	after := result.After.(NTPConfig)
	if after.Mode != "local" || len(after.Servers) != 2 || after.Servers[1].Role != "secondary" ||
		len(before.Servers) != 1 || after.Status != nil {
		t.Fatalf("unexpected candidate: %+v", after)
	}

	expected.Mode = "unicast"
	if _, err := intent.Plan(before, NTPServer{}, 2); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale mode: %v", err)
	}
}

func TestNTPRemoveDoesNotReorderRemainingServers(t *testing.T) {
	servers := []NTPServer{{Host: "192.0.2.1", Priority: 2}, {Host: "192.0.2.2", Priority: 1}}
	result, err := (NTPIntent{Remove: "192.0.2.1"}).Plan(NTPConfig{Mode: "unicast", Servers: servers}, NTPServer{}, 3)
	if err != nil || !result.Changed {
		t.Fatalf("plan = %+v, %v", result, err)
	}
	got := result.After.(NTPConfig)
	if len(got.Servers) != 1 || got.Servers[0] != servers[1] {
		t.Fatalf("unexpected remaining servers: %+v", got)
	}
}
