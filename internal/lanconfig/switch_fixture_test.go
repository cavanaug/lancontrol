package lanconfig_test

import (
	"bytes"
	"context"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/drivers/switching"
	"github.com/cavanaug/lancontrol/internal/lanconfig"
	"github.com/cavanaug/lancontrol/internal/switchcli"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestSwitchFixtureGuardedBackup(t *testing.T) {
	ctx := t.Context()
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := switching.Open(ctx, (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String(), switching.Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	console := switchcli.NewLanConsole(conn, "fixture", nil, io.Discard, nil)
	defer console.Close()
	domain := console.RunningConfigDomain()
	domains := []lanconfig.Domain{domain}
	path := filepath.Join(t.TempDir(), "switch.conf")
	if err := lanconfig.Export(ctx, io.Discard, io.Discard, path, domains); err != nil {
		t.Fatal(err)
	}
	read := func() switches.Inventory {
		t.Helper()
		got, err := conn.Inventory.Inventory(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	want := read()
	intent := switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 20, Name: new("Alternate")}}
	if result, err := conn.Mutate(ctx, intent, true); err != nil || !result.Changed {
		t.Fatalf("fixture did not diverge: %+v %v", result, err)
	}
	diverged := read()
	var out bytes.Buffer
	if err := lanconfig.Restore(ctx, &out, path, domains, false); err != nil || !strings.Contains(out.String(), "planned") || !reflect.DeepEqual(read(), diverged) {
		t.Fatalf("dry-run did not preview without writing: %v %s", err, &out)
	}
	if err := lanconfig.Restore(ctx, io.Discard, path, domains, true); err != nil || !reflect.DeepEqual(read(), want) {
		t.Fatalf("restore did not read back the original configuration: %v", err)
	}
	out.Reset()
	if err := lanconfig.Restore(ctx, &out, path, domains, true); err != nil || !strings.Contains(out.String(), "No changes") {
		t.Fatalf("reapply was not a no-op: %v %s", err, &out)
	}

	// Embed a file-sourced canary in a syntactically valid description and
	// in an invalid command. Neither reports nor errors may echo either one.
	const canary = "untrusted-file-canary"
	source := lanconfig.Domain{Kind: lanconfig.Switch, Show: domain.Show,
		Export: func(context.Context) (string, bool, error) {
			return "interface 1/0/7\n   description " + canary + "\n!\n", false, nil
		},
	}
	if err := lanconfig.Export(ctx, io.Discard, io.Discard, path, []lanconfig.Domain{source}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := lanconfig.Restore(ctx, &out, path, domains, false); err != nil || strings.Contains(out.String(), canary) {
		t.Fatalf("preview omitted or echoed an untrusted file value: %v %s", err, &out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte("! lanctl end-section"), []byte("bogus "+canary+"\n! lanctl end-section"), 1)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := lanconfig.Restore(ctx, &out, path, domains, true); err == nil || strings.Contains(err.Error()+out.String(), canary) || !reflect.DeepEqual(read(), want) {
		t.Fatalf("invalid input was echoed or attempted a write: %v %s", err, &out)
	}
}
