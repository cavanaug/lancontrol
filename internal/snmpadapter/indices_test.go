package snmpadapter

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestIndicesPreserveReservationsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "office.json")
	store := indexStore{path: path, target: "office"}
	initial, err := store.assign([]string{"sfp", "10", "2"})
	if err != nil || !maps.Equal(initial, map[string]int32{"2": 2, "10": 10, "sfp": 1}) {
		t.Fatalf("initial indices = %v, %v", initial, err)
	}
	store = indexStore{path: path, target: "office"}
	subset, err := store.assign([]string{"2", "1", "10"})
	if err != nil || !maps.Equal(subset, map[string]int32{"1": 3, "2": 2, "10": 10}) {
		t.Fatalf("indices with SFP absent = %v, %v", subset, err)
	}
	store = indexStore{path: path, target: "office"}
	restored, err := store.assign([]string{"10", "2", "sfp"})
	if err != nil || !maps.Equal(restored, initial) {
		t.Fatalf("restored indices = %v, %v; want %v", restored, err, initial)
	}
}

func TestIndicesRejectInvalidStateWithoutReplacingIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "office.json")
	for _, state := range []string{
		`{"version":1,"target":"office","ports":[{"port":"a","index":1},{"port":"b","index":1}]}`,
		`{"version":1,"target":"other","ports":[]}`,
		`{"version":1,"target":"office","ports":[{"port":"a","index":0}]}`,
		`{"version":1,"target":"office","ports":[{"port":"a","index":9}],"ports":[]}`,
		`{"version":1,"target":"office","ports":[{"port":"a","index":9,"index":2}]}`,
		`{"version":1`,
	} {
		if err := os.WriteFile(path, []byte(state), 0600); err != nil {
			t.Fatal(err)
		}
		store := indexStore{path: path, target: "office"}
		if _, err := store.assign([]string{"a"}); err == nil {
			t.Fatalf("accepted invalid state %q", state)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != state {
			t.Fatalf("invalid state changed to %q, %v", got, err)
		}
	}
}

func TestIndicesRejectDuplicatePorts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "office.json")
	store := indexStore{path: path, target: "office"}
	if _, err := store.assign([]string{"2", "2"}); err == nil {
		t.Fatal("accepted two observations with the same port identifier")
	}
}
