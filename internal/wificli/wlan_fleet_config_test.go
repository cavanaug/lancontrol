package wificli

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestFleetWLANIDFollowsNonRFConfiguration(t *testing.T) {
	dir := t.TempDir()
	client := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(client, []byte("secrets:\n  fixture: {env: LANCTL_FLEET_TEST_KEY}\nbackup_key: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	t.Setenv("LANCTL_FLEET_TEST_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{12}, 64)))
	makeAP := func(host, channel string) *secretConfigAP {
		config := exampleCredentialConfig()
		radio, wlan := &config.Radios[0], &config.WLANs[0]
		radio.ID, radio.Channel = host+"-native-radio", channel
		wlan.ID, wlan.SSID, wlan.RadioID = host+"-native-wlan", "BrokenBow", radio.ID
		wlan.PPSK, wlan.VLAN, wlan.CredentialCount = true, nil, new(4)
		wlan.Credentials = nil
		for i, vlan := range []int{40, 70, 1, 50} {
			wlan.Credentials = append(wlan.Credentials, wireless.RunningCredential{
				ID: host + "-native-station-" + strconv.Itoa(i), Passphrase: "synthetic-fleet-key-" + strconv.Itoa(i), VLAN: new(vlan),
			})
		}
		return &secretConfigAP{runningConfigAP: &runningConfigAP{consoleAP: &consoleAP{}, config: config}}
	}
	ap1, ap2, ap3 := makeAP("east", "36"), makeAP("west", "149"), makeAP("north", "44")
	slices.Reverse(ap2.config.WLANs[0].Credentials)
	aps := map[string]*secretConfigAP{"east": ap1, "west": ap2, "north": ap3}
	cli := CLI{Connect: func(_ context.Context, target Target) (wireless.Backend, error) { return aps[target.Host], nil }}
	wlanID := func(host string) int {
		t.Helper()
		var out, stderr bytes.Buffer
		rc := cli.Run(t.Context(), []string{"command", "--host", host, "show", "running-config"}, strings.NewReader(""), &out, &stderr)
		if rc != 0 {
			t.Fatalf("protected show failed on %s: %s", host, stderr.String())
		}
		if strings.Contains(out.String(), "synthetic-fleet-key-") || strings.Contains(out.String(), "-native-station-") || strings.Contains(out.String(), "-native-wlan") {
			t.Fatalf("protected output used a plaintext key or native WLAN/credential ID on %s", host)
		}
		for _, line := range strings.Split(out.String(), "\n") {
			if !strings.HasPrefix(line, "wlan ") {
				continue
			}
			words, err := shellio.SplitQuotedLine(line)
			if err != nil || len(words) != 4 || words[1] != "BrokenBow" || words[3] != "BrokenBow" {
				t.Fatalf("expected Catalyst-style WLAN header on %s", host)
			}
			id, err := strconv.Atoi(words[2])
			if err != nil || id < 1 || id > 512 {
				t.Fatalf("expected numeric WLAN ID in the supported range on %s", host)
			}
			return id
		}
		t.Fatalf("protected output had no WLAN header on %s", host)
		return 0
	}
	common := wlanID("east")
	if wlanID("west") != common || wlanID("north") != common {
		t.Fatal("same WLAN configuration on different APs did not share an ID")
	}
	ap3.config.WLANs[0].Credentials[0].VLAN = new(41)
	if wlanID("north") == common || wlanID("east") != common || wlanID("west") != common {
		t.Fatal("changing one AP's VLAN mapping did not change only its WLAN ID")
	}
	ap3.config.WLANs[0].Credentials[0].VLAN = new(40)
	if wlanID("north") != common {
		t.Fatal("reverting to the original configuration did not recover its ID")
	}
	ap3.config.WLANs[0].Credentials[0].Passphrase = "synthetic-fleet-key-rotated"
	if wlanID("north") == common || wlanID("east") != common {
		t.Fatal("changing a passphrase did not change that AP's WLAN ID")
	}
}

func TestProtectedPPSKTokensDoNotChangeOnVLANEditWithoutReordering(t *testing.T) {
	cipher, err := newConfigCipher(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{18}, 64)))
	if err != nil {
		t.Fatal(err)
	}
	defer cipher.close()
	config := exampleCredentialConfig()
	wlan := &config.WLANs[0]
	wlan.PPSK, wlan.CredentialCount, wlan.VLAN = true, new(2), nil
	wlan.Credentials = []wireless.RunningCredential{
		{ID: "native-first", Passphrase: "synthetic lab fixture one", VLAN: new(40)},
		{ID: "native-second", Passphrase: "synthetic lab fixture two", VLAN: new(50)},
	}
	tokens := func() map[string]string {
		t.Helper()
		text, err := renderRunningConfig(config, cipher, false, true)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := parseWirelessBackup([]byte(text), cipher)
		if err != nil || len(parsed.WLANs) != 1 || len(parsed.WLANs[0].Credentials) != 2 {
			t.Fatalf("could not parse protected WLAN: %v", err)
		}
		byLabel := make(map[string]string)
		for line := range strings.SplitSeq(backupCredentialLines(text), "\n") {
			words := strings.Fields(line)
			if len(words) > 2 {
				byLabel[words[1]] = words[len(words)-1]
			}
		}
		result := make(map[string]string)
		for _, c := range parsed.WLANs[0].Credentials {
			result[c.Passphrase] = byLabel[c.ID]
		}
		return result
	}
	before := tokens()
	wlan.Credentials[0].VLAN = new(70)
	after := tokens()
	for _, c := range wlan.Credentials {
		if before[c.Passphrase] == "" || before[c.Passphrase] != after[c.Passphrase] {
			t.Fatal("a VLAN edit changed the protected token of an unchanged passphrase")
		}
	}
	wlan.Credentials[0].Passphrase = "synthetic lab fixture rotated"
	rotated := tokens()
	unchanged := wlan.Credentials[1].Passphrase
	if rotated[unchanged] != before[unchanged] || rotated[wlan.Credentials[0].Passphrase] == "" {
		t.Fatal("rotating a passphrase changed another entry or omitted the replacement")
	}
}
