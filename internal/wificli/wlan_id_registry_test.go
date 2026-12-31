package wificli

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestWLANRegistryKeepsCollidingReservationsAcrossInstances(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test-wlan-ids")
	a, b := wlanFingerprint{1, 255, 4}, wlanFingerprint{1, 255, 2}
	first, err := assignWLANRegistry(path, []wlanFingerprint{a})
	if err != nil || !slices.Equal(first, []int{512}) {
		t.Fatalf("unexpected initial reservation: %v, %v", first, err)
	}
	second, err := assignWLANRegistry(path, []wlanFingerprint{b, a})
	if err != nil || !slices.Equal(second, []int{1, 512}) {
		t.Fatalf("collision moved an existing reservation: %v, %v", second, err)
	}
	third, err := assignWLANRegistry(path, []wlanFingerprint{a, b})
	if err != nil || !slices.Equal(third, []int{512, 1}) {
		t.Fatalf("reservations did not survive reloading: %v, %v", third, err)
	}
}

func TestWLANRegistryDoesNotStorePassphrasesOrNames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test-wlan-ids")
	wlan := wlanIDTestPPSK()
	wlan.ID, wlan.RadioID = "native-section-canary", "wifi-radio-canary"
	c := wlanIDTestCipher(t, path)
	if _, err := c.wlanIDs([]wireless.RunningWLANConfig{wlan}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, path + ".lock"} {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("registry or lock was not created with mode 0600")
		}
	}
	body, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(body), wlanRegistryHead) ||
		bytes.Contains(body, []byte(wlan.SSID)) || bytes.Contains(body, []byte("canary")) ||
		bytes.Contains(body, c.key) || bytes.Contains(body, []byte(base64.RawURLEncoding.EncodeToString(c.key))) {
		t.Fatal("registry was not readable or contained protected input")
	}
}

func TestWLANRegistryRejectsCorruptStateWithoutReplacingIt(t *testing.T) {
	a, b := wlanFingerprint{1}, wlanFingerprint{2}
	checksum := func(body string) string {
		return fmt.Sprintf("%scrc:%08x\n", body, crc32.ChecksumIEEE([]byte(body)))
	}
	single := wlanIDRegistry{a: 23}.encode()
	for _, test := range []struct{ name, body string }{
		{"broken checksum", strings.Replace(single, ":23\n", ":24\n", 1)},
		{"duplicate fingerprint", checksum(fmt.Sprintf("%s%x:1\n%x:2\n", wlanRegistryHead, a, a))},
		{"duplicate ID", wlanIDRegistry{a: 1, b: 1}.encode()},
		{"out of range", wlanIDRegistry{a: 513}.encode()},
		{"missing line terminator", checksum(fmt.Sprintf("%s%x:1", wlanRegistryHead, a))},
		{"unrelated local file", "local-secret: synthetic secret; never overwrite\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "test-wlan-ids")
			if err := os.WriteFile(path, []byte(test.body), 0600); err != nil {
				t.Fatal(err)
			}
			if ids, err := assignWLANRegistry(path, []wlanFingerprint{b}); err == nil || ids != nil {
				t.Fatal("accepted corrupt or unrelated file")
			}
			body, err := os.ReadFile(path)
			if err != nil || string(body) != test.body {
				t.Fatal("corrupt or unrelated file was replaced")
			}
		})
	}
}

func TestWLANRegistryExhaustionDoesNotPartiallyReserve(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test-wlan-ids")
	fingerprints := make([]wlanFingerprint, wlanIDLimit+1)
	for i := range fingerprints {
		binary.BigEndian.PutUint16(fingerprints[i][:2], uint16(i))
	}
	reserved, err := assignWLANRegistry(path, fingerprints[:wlanIDLimit-1])
	if err != nil || len(reserved) != wlanIDLimit-1 {
		t.Fatalf("could not fill registry to one free slot: %v", err)
	}
	if ids, err := assignWLANRegistry(path, fingerprints[wlanIDLimit-1:]); err == nil || ids != nil {
		t.Fatal("accepted a request exceeding registry capacity")
	}
	last, err := assignWLANRegistry(path, fingerprints[wlanIDLimit:])
	if err != nil || !slices.Equal(last, []int{512}) {
		t.Fatalf("failed request consumed last slot: %v, %v", last, err)
	}
	reloaded, err := assignWLANRegistry(path, fingerprints[:wlanIDLimit-1])
	if err != nil || !slices.Equal(reloaded, reserved) {
		t.Fatalf("full registry did not preserve previous reservations: %v", err)
	}
}

func TestWLANRegistryConcurrentCollisions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test-wlan-ids")
	fingerprints := []wlanFingerprint{{0, 0, 1}, {0, 0, 2}}
	for i, fp := range fingerprints {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			ids, err := assignWLANRegistry(path, []wlanFingerprint{fp})
			if err != nil || len(ids) != 1 {
				t.Fatalf("concurrent reservation failed: %v, %v", ids, err)
			}
		})
	}
	t.Cleanup(func() {
		state, err := readWLANRegistry(path)
		if err != nil || len(state) != 2 || state[fingerprints[0]] == state[fingerprints[1]] {
			t.Errorf("concurrent reservations overlapped or were lost: %v", err)
		}
	})
}
