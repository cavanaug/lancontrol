package openwrt

import (
	"testing"
)

func TestDecodeLuCISessionTimeout(t *testing.T) {
	got, err := decodeLuCISessionTimeout("3600\n")
	if err != nil || got.IdleTimeoutMinutes != 60 || got.MinIdleTimeoutMinutes != 1 || got.MaxIdleTimeoutMinutes != 86400 || got.DisableSupported {
		t.Fatalf("decode 3600 = %+v, err=%v", got, err)
	}
	for _, bad := range []string{"", "0", "-60", "90", "abc"} {
		if _, err := decodeLuCISessionTimeout(bad); err == nil {
			t.Errorf("decodeLuCISessionTimeout(%q) succeeded, want error", bad)
		}
	}
}
