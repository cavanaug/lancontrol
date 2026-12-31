package lanconfig

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	switchBody = "vlan 20\n   name Office\n!\ninterface 2\n   switchport access vlan 20\n!\n"
	wifiBody   = "radio 5ghz\n   channel 36\n!\nwlan Office 20 Office\n   radio policy dot11 5ghz\n!\n"
)

func TestComposedConfigRoundTrip(t *testing.T) {
	var out, stderr bytes.Buffer
	var seen []Kind
	domain := func(kind Kind, body string) Domain {
		return Domain{Kind: kind,
			Show:   func(context.Context) (string, error) { return body, nil },
			Export: func(context.Context) (string, bool, error) { return body, false, nil },
			Preview: func(_ context.Context, got string) (Plan, error) {
				seen = append(seen, kind)
				if got != body {
					t.Errorf("%s body changed: %q", kind, got)
				}
				return Plan{}, nil
			},
		}
	}
	domains := []Domain{domain(Wireless, wifiBody), domain(Switch, switchBody)}
	ctx := context.Background()
	if err := Show(ctx, &out, domains); err != nil {
		t.Fatal(err)
	}
	shown := out.String()
	if !strings.Contains(shown, switchBody) || !strings.Contains(shown, wifiBody) || strings.Index(shown, switchBody) > strings.Index(shown, wifiBody) {
		t.Fatalf("lost/reordered stanzas: %q", shown)
	}
	path := filepath.Join(t.TempDir(), "backup.conf")
	if err := Export(ctx, &out, &stderr, path, domains); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("backup permissions: %o", info.Mode().Perm())
	}
	if err := Restore(ctx, &out, path, domains, true); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seen, []Kind{Switch, Wireless}) {
		t.Fatalf("previewed %v", seen)
	}
	if err := os.WriteFile(path, []byte(shown), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Restore(ctx, io.Discard, path, domains, true); err == nil {
		t.Fatal("accepted display as a backup")
	}
}
