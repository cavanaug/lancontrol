package arubainstant

import (
	"fmt"
	"strings"
	"testing"
)

const allowedChannelsFixture = `Allowed Channels for AP Type 515 Country Code US
------------------------------------------------
PHY Type                  Allowed Channels
--------                  ----------------
2.4GHz (indoor)           1 6 11
5GHz (indoor)             36 40 52
2.4GHz (outdoor)          1 6 11
5GHz (outdoor)            36 40 52
5GHz 40MHz (indoor)       36-40
5GHz (DFS)                52
5GHz (ZWDFS)              enable
`

func TestParseRegulatoryEffectiveCountry(t *testing.T) {
	state, err := parseRegulatory(allowedChannelsFixture)
	if err != nil || state.EffectiveCountry != "US" || state.ConfiguredCountries == nil || len(state.ConfiguredCountries) != 0 || state.PHYCountries != nil {
		t.Fatalf("parseRegulatory = %+v, %v; want effective country only", state, err)
	}
}

func TestParseRegulatoryRejectsIncompleteOrWrongProfile(t *testing.T) {
	for name, raw := range map[string]string{
		"wrong model":       strings.Replace(allowedChannelsFixture, "Type 515", "Type 535", 1),
		"invalid country":   strings.Replace(allowedChannelsFixture, "Code US", "Code uS", 1),
		"ambiguous country": allowedChannelsFixture + "Allowed Channels for AP Type 515 Country Code CA\n",
		"no table":          strings.SplitN(allowedChannelsFixture, "PHY Type", 2)[0],
		"missing 5 GHz":     strings.Replace(allowedChannelsFixture, "5GHz (indoor)             36 40 52\n", "", 1),
		"wrong 5 GHz":       strings.Replace(allowedChannelsFixture, "36 40 52", "1 6 11", 1),
		"duplicate row":     strings.Replace(allowedChannelsFixture, "5GHz (outdoor)", "5GHz (indoor)", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if state, err := parseRegulatory(raw); err == nil {
				t.Fatalf("accepted %s: %+v", name, state)
			}
		})
	}
}

var neighborFixtureCols = []string{
	"bssid", "essid", "band/chan/ch-width/ht-type", "ap-type", "transition-type", "confirmed", "dos", "dt/mt", "ut/it", "encr", "nstas", "avg-snr", "curr-snr", "avg-rssi", "curr-rssi", "wmacs", "ibss", "cl-delay", "bss-color", "partial bss color", "bss color disabled", "FTM support", "snr/rssi-age", "snr/rssi-report-age",
}

func neighborFixtureRow(mac, ssid, rf string) []string {
	return []string{mac, ssid, rf, "interfering", "interfering", "no", "disable", "0/0", "0/0", "wpa2-aes-psk", "0", "30", "30", "65", "65", "1", "no", "0", "N/A", "N/A", "N/A", "no", "0", "N/A"}
}

func neighborFixture(rows ...[]string) string {
	return rfFixtureTable("Monitored AP Table", neighborFixtureCols, rows) + fmt.Sprintf("Start:0\nLength:%d\nTotal:%d\nNumber of unshown Mesh AP:0\nNumber of unshown tarpit BSSID:0\nCurrent aps in global list:%d\nCurrent max monitor size:2048\n(*): Non-transmitted BSSID\n(+): Own VAP BSSID\n", len(rows), len(rows), len(rows))
}

func rfFixtureTable(title string, cols []string, rows [][]string) string {
	var text strings.Builder
	fmt.Fprintf(&text, "%s\n%s\n", title, strings.Repeat("-", len(title)))
	widths, under := make([]int, len(cols)), make([]string, len(cols))
	for i, col := range cols {
		widths[i], under[i] = len(col), strings.Repeat("-", len(col))
		for _, row := range rows {
			widths[i] = max(widths[i], len(row[i]))
		}
	}
	for _, row := range append([][]string{cols, under}, rows...) {
		for i, value := range row {
			fmt.Fprintf(&text, "%-*s  ", widths[i], value)
		}
		text.WriteByte('\n')
	}
	return text.String()
}

func TestParseNeighborsUsesOnlyCachedNonLocalBSSes(t *testing.T) {
	raw := neighborFixture(
		neighborFixtureRow("02:00:00:00:00:01(+)", "Our BSS", "2.4GHz/1/20MHz/HE"),
		neighborFixtureRow("02:00:00:00:00:02", "Example  AP", "5GHz/40E/80MHz/HE"),
		neighborFixtureRow("02:00:00:00:00:03(*)", "", "2.4GHz/7/20MHz/non-HT"),
	)
	got, err := parseNeighbors(raw)
	if err != nil || len(got) != 2 {
		t.Fatalf("parseNeighbors: %+v, %v", got, err)
	}
	a, b := got[0], got[1]
	if a.BSSID != "02:00:00:00:00:02" || a.RadioID != "radio0" || a.SSID == nil || *a.SSID != "Example  AP" || a.Channel == nil || *a.Channel != 40 || a.FrequencyMHz == nil || *a.FrequencyMHz != 5200 || a.WidthMHz == nil || *a.WidthMHz != 80 || a.SignalDBm != nil {
		t.Fatalf("unexpected 5 GHz neighbor: %+v", a)
	}
	if b.BSSID != "02:00:00:00:00:03" || b.RadioID != "radio1" || b.SSID == nil || *b.SSID != "" || b.Channel == nil || *b.Channel != 7 || b.FrequencyMHz == nil || *b.FrequencyMHz != 2442 || b.WidthMHz == nil || *b.WidthMHz != 20 {
		t.Fatalf("unexpected hidden 2.4 GHz neighbor: %+v", b)
	}
}

func TestParseNeighborsAcceptsExplicitEmptyCache(t *testing.T) {
	got, err := parseNeighbors(neighborFixture())
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("parseNeighbors: %+v, %v; want empty cache", got, err)
	}
}

func TestParseNeighborsRejectsMalformedCache(t *testing.T) {
	row := neighborFixtureRow("02:00:00:00:00:01", "Example AP", "5GHz/40E/80MHz/HE")
	raw := neighborFixture(row)
	for name, input := range map[string]string{
		"partial read":   strings.SplitN(raw, "Total:", 2)[0],
		"partial page":   strings.Replace(raw, "Length:1\nTotal:1", "Length:1\nTotal:2", 1),
		"wrong offset":   strings.Replace(raw, "Start:0", "Start:1", 1),
		"count mismatch": strings.Replace(raw, "Length:1\nTotal:1", "Length:2\nTotal:2", 1),
		"duplicate":      neighborFixture(row, row),
		"unknown band":   strings.Replace(raw, "5GHz/40E", "6GHz/40E", 1),
		"invalid width":  strings.Replace(raw, "40E/80MHz", "40E/35MHz", 1),
		"invalid MAC":    strings.Replace(raw, "02:00:00:00:00:01", "zz:00:00:00:00:01", 1),
		"rejected":       "% Parse error\n",
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := parseNeighbors(input); err == nil {
				t.Fatalf("parseNeighbors accepted %s: %+v", name, got)
			}
		})
	}
}

var clientFixtureCols = []string{"Name", "IP Address", "MAC Address", "OS", "ESSID", "Access Point", "Channel", "Type", "Role", "IPv6 Address", "Signal", "Speed (mbps)"}

func clientFixture(rows ...[]string) string {
	return rfFixtureTable("Client List", clientFixtureCols, rows) + fmt.Sprintf("Number of Clients   :%d\nInfo timestamp      :74\n", len(rows))
}

func TestParseClientsJoinsAPSSIDAndChannel(t *testing.T) {
	member := localAP{name: "bench-ap"}
	bsses := []activeBSS{{ssid: "Example  WLAN", band: radioBand(1), channel: 11}, {ssid: "Example  WLAN", band: radioBand(0), channel: 36}}
	raw := clientFixture(
		[]string{"Number of Clients  Lab", "192.0.2.20", "02:00:00:00:00:AB", "ExampleOS", "Example  WLAN", "bench-ap", "36E", "HE", "staff", "2001:db8::20", "45", "1200"},
		[]string{"", "0.0.0.0", "02:00:00:00:00:ac", "", "Example  WLAN", "bench-ap", "11", "HE", "staff", "--", "44", "144"},
	)
	got, err := parseClients(raw, member, bsses)
	if err != nil || len(got) != 2 {
		t.Fatalf("parseClients: %+v, %v", got, err)
	}
	a, b := got[0], got[1]
	if a.MAC != "02:00:00:00:00:ab" || a.RadioID != "radio0" || a.SSID != "Example  WLAN" || a.Interface != "" || a.Hostname != "" || a.SignalDBm != nil || a.RX != nil || a.TX != nil || strings.Join(a.IPAddresses, ",") != "192.0.2.20,2001:db8::20" {
		t.Fatalf("unexpected 5 GHz client: %+v", a)
	}
	if b.MAC != "02:00:00:00:00:ac" || b.RadioID != "radio1" || len(b.IPAddresses) != 0 {
		t.Fatalf("unexpected 2.4 GHz client: %+v", b)
	}
}

func TestParseClientsAcceptsExplicitEmptyTable(t *testing.T) {
	got, err := parseClients(clientFixture(), localAP{name: "bench-ap"}, nil)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("parseClients: %+v, %v; want empty client list", got, err)
	}
}

func TestParseClientsRejectsMalformedOrUnattributableRows(t *testing.T) {
	member := localAP{name: "bench-ap"}
	row := []string{"label", "192.0.2.20", "02:00:00:00:00:ab", "ExampleOS", "Example WLAN", "bench-ap", "36E", "HE", "staff", "--", "45", "1200"}
	raw := clientFixture(row)
	bss := activeBSS{ssid: "Example WLAN", band: radioBand(0), channel: 36}
	for name, input := range map[string]string{
		"no count":    strings.SplitN(raw, "Number of Clients", 2)[0],
		"wrong count": strings.Replace(raw, "Clients   :1", "Clients   :0", 1),
		"wrong AP":    strings.Replace(raw, "bench-ap", "other-ap", 1),
		"wrong SSID":  strings.Replace(raw, "Example WLAN", "Example WLAZ", 1),
		"wrong chan":  strings.Replace(raw, "36E", "40E", 1),
		"wrong IP":    strings.Replace(raw, "192.0.2.20", "192.0.2.XX", 1),
		"wrong MAC":   strings.Replace(raw, "02:00:00:00:00:ab", "zz:00:00:00:00:ab", 1),
		"duplicate":   clientFixture(row, row),
		"rejected":    "% Parse error\n",
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := parseClients(input, member, []activeBSS{bss}); err == nil {
				t.Fatalf("parseClients accepted %s: %+v", name, got)
			}
		})
	}
	if got, err := parseClients(raw, member, []activeBSS{bss, bss}); err == nil {
		t.Fatalf("parseClients accepted ambiguous AP/SSID/channel join: %+v", got)
	}
}
