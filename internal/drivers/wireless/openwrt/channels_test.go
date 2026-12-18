package openwrt

import "testing"

func TestChannelOptionsPreserveRegulatoryFlags(t *testing.T) {
	channels := parseChannelOptions(`
	* 5180.0 MHz [36] (20.0 dBm)
	* 5260.0 MHz [52] (18.5 dBm) (no IR, radar detection)
	* 5845 MHz [169] (disabled)
`)
	if len(channels) != 3 || channels[0].Number != 36 || channels[0].FrequencyMHz != 5180 ||
		channels[0].MaxTxPowerDBm == nil || *channels[0].MaxTxPowerDBm != 20 {
		t.Fatalf("channel table: %+v", channels)
	}
	if !channels[1].DFS || !channels[1].NoIR || channels[1].MaxTxPowerDBm == nil || *channels[1].MaxTxPowerDBm != 18.5 ||
		!channels[2].Disabled || channels[2].MaxTxPowerDBm != nil {
		t.Fatalf("channel restrictions: %+v", channels)
	}
}
