package openwrt

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestDecodeAndParseLuCISessionTimeout(t *testing.T) {
	got, err := decodeLuCISessionTimeout("3600\n")
	if err != nil || got.IdleTimeoutMinutes != 60 || got.MinIdleTimeoutMinutes != 1 || got.MaxIdleTimeoutMinutes != 86400 || got.DisableSupported {
		t.Fatalf("decode 3600 = %+v, err=%v", got, err)
	}
	for _, bad := range []string{"", "0", "-60", "90", "abc"} {
		if _, err := decodeLuCISessionTimeout(bad); err == nil {
			t.Errorf("decodeLuCISessionTimeout(%q) succeeded, want error", bad)
		}
	}

	digest := sha256.Sum256([]byte("luci-config"))
	raw := hex.EncodeToString(digest[:]) + "\n---BOOT---\nboot-123\n---CHANGES---\n---TIMEOUT---\n1800\n"
	st, err := parseLuCIState(raw)
	if err != nil || !st.clean || st.boot != "boot-123" || st.digest != digest || st.config.IdleTimeoutMinutes != 30 {
		t.Fatalf("parseLuCIState = %+v, err=%v", st, err)
	}

	dirty := hex.EncodeToString(digest[:]) + "\n---BOOT---\nboot-123\n---CHANGES---\nluci.sauth.sessiontime='900'\n---TIMEOUT---\n1800\n"
	stDirty, err := parseLuCIState(dirty)
	if err != nil || stDirty.clean {
		t.Fatalf("expected dirty state, got %+v, err=%v", stDirty, err)
	}

	script := luciConfigWriteScript(digest, 900)
	if !strings.Contains(script, hex.EncodeToString(digest[:])) || !strings.Contains(script, "luci.sauth.sessiontime=900") {
		t.Fatalf("unexpected write script:\n%s", script)
	}
}
