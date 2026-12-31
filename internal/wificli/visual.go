package wificli

import (
	"cmp"
	"context"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

type visualLane struct {
	radio       wireless.Radio
	cards       []*visualCard
	showID      bool
	utilization *float64
}

type visualCard struct {
	wlan      wireless.WLANState
	instances []wireless.Instance
}

type visualBSS struct {
	radio, iface string
}

func (s *console) hasVisual() bool {
	return s.caps.WLANs || s.caps.Radios
}

func (s *console) showVisual(ctx context.Context) error {
	ctx = readsnapshot.Ensure(ctx)
	var radios []wireless.Radio
	var wlans []wireless.WLANState
	var clients []wireless.Client
	unsupported := wireless.Unsupported("visual requires radio or WLAN inventory")
	radioErr, wlanErr, clientErr := unsupported, unsupported, unsupported
	if read, ok := s.backend.(wireless.RadioReader); ok && s.caps.Radios {
		radios, radioErr = read.Radios(ctx)
	}
	if read, ok := s.backend.(wireless.WLANReader); ok && s.caps.WLANs {
		wlans, wlanErr = read.WLANs(ctx)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if radioErr != nil && wlanErr != nil {
		if s.caps.WLANs {
			return wlanErr
		}
		return radioErr
	}
	if radioErr != nil {
		radios = nil
	}
	if wlanErr != nil {
		wlans = nil
	}
	if read, ok := s.backend.(wireless.ClientReader); ok && s.caps.Clients && len(wlans) > 0 {
		clients, clientErr = read.Clients(ctx)
	}
	lanes := visualLanes(radios, wlans)
	if read, ok := s.backend.(wireless.SurveyReader); ok && s.caps.Survey && len(lanes) > 0 && ctx.Err() == nil {
		if survey, err := read.Survey(ctx); err == nil {
			for _, lane := range lanes {
				lane.utilization = visualChannelUtilization(lane.radio, survey)
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var stations map[visualBSS][]wireless.Client
	if clientErr == nil {
		stations = make(map[visualBSS][]wireless.Client)
		for _, client := range clients {
			key := visualBSS{client.RadioID, client.Interface}
			stations[key] = append(stations[key], client)
		}
	}

	title := strings.TrimSpace(s.device.Vendor + " " + s.device.Model)
	if title == "" {
		title = s.device.Hostname
	}
	if title == "" {
		title = "Access point"
	}
	if !s.lanctl && s.host != "" {
		title += " (" + s.host + ")"
	}
	width, terminal := shellio.TerminalWidth(s.out)
	color := terminal && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	return renderVisual(s.out, title, lanes, wlanErr == nil, stations, width, color)
}

func visualChannelUtilization(radio wireless.Radio, surveys []wireless.Survey) *float64 {
	match := operatingSurvey(radio, surveys)
	if match != nil && match.Utilization != nil && *match.Utilization >= 0 && *match.Utilization <= 100 {
		return match.Utilization
	}
	return nil
}

func visualEndpointHost(target string) string {
	if _, err := netip.ParseAddr(target); err == nil {
		return target
	}
	if !strings.Contains(target, "://") {
		target = "//" + target
	}
	endpoint, err := url.Parse(target)
	if err != nil {
		return ""
	}
	return endpoint.Hostname()
}

func visualLanes(radios []wireless.Radio, wlans []wireless.WLANState) []*visualLane {
	var lanes []*visualLane
	for _, radio := range radios {
		lanes = append(lanes, &visualLane{radio: radio})
	}
	// Resolve explicit radio IDs before assigning any band-only observations.
	for _, wlan := range wlans {
		for _, instance := range wlan.Instances {
			if instance.RadioID != "" && findVisualLane(lanes, instance) == nil {
				lanes = append(lanes, &visualLane{radio: wireless.Radio{ID: instance.RadioID, Band: instance.Band}})
			}
		}
	}
	for _, wlan := range wlans {
		instances := wlan.Instances
		if len(instances) == 0 {
			for _, band := range wlan.Bands {
				instances = append(instances, wireless.Instance{Band: band, VLAN: wlan.VLAN})
			}
			if len(instances) == 0 {
				instances = []wireless.Instance{{VLAN: wlan.VLAN}}
			}
		}
		cards := make(map[*visualLane]*visualCard)
		for _, instance := range instances {
			lane := findVisualLane(lanes, instance)
			if lane == nil {
				lane = &visualLane{radio: wireless.Radio{ID: instance.RadioID, Band: instance.Band}}
				lanes = append(lanes, lane)
			}
			if lane.radio.Band == "" {
				lane.radio.Band = instance.Band
			}
			card := cards[lane]
			if card == nil {
				card = &visualCard{wlan: wlan}
				cards[lane] = card
				lane.cards = append(lane.cards, card)
			}
			card.instances = append(card.instances, instance)
		}
	}
	slices.SortStableFunc(lanes, func(a, b *visualLane) int {
		return cmp.Or(cmp.Compare(visualBandOrder(a.radio.Band), visualBandOrder(b.radio.Band)),
			strings.Compare(a.radio.ID, b.radio.ID))
	})
	counts := make(map[wireless.Band]int)
	for _, lane := range lanes {
		counts[lane.radio.Band]++
	}
	for _, lane := range lanes {
		lane.showID = lane.radio.ID != "" && (lane.radio.Band == "" || counts[lane.radio.Band] > 1)
	}
	return lanes
}

func findVisualLane(lanes []*visualLane, instance wireless.Instance) *visualLane {
	var match *visualLane
	ambiguous := false
	for _, lane := range lanes {
		if instance.RadioID != "" {
			if lane.radio.ID == instance.RadioID {
				return lane
			}
			continue
		}
		if lane.radio.Band != instance.Band {
			continue
		}
		if lane.radio.ID == "" {
			return lane
		}
		if match != nil {
			// A band reference alone cannot distinguish two radios on that band.
			ambiguous = true
		}
		match = lane
	}
	if ambiguous {
		return nil
	}
	return match
}

func visualBandOrder(band wireless.Band) int {
	switch band {
	case wireless.Band6GHz:
		return 0
	case wireless.Band5GHz:
		return 1
	case wireless.Band2GHz:
		return 2
	default:
		return 3
	}
}

func (card *visualCard) stationCounts(radio wireless.Radio, stations map[visualBSS][]wireless.Client) (string, map[int]int) {
	if stations == nil || radio.Up != nil && !*radio.Up {
		return "?", nil
	}
	vlanByMAC := make(map[string]int)
	for _, instance := range card.instances {
		if instance.RadioID == "" || instance.Interface == "" {
			return "?", nil
		}
		for _, station := range stations[visualBSS{instance.RadioID, instance.Interface}] {
			mac := strings.ToLower(station.MAC)
			if previous, seen := vlanByMAC[mac]; seen && previous != station.VLAN {
				vlanByMAC[mac] = 0
			} else {
				vlanByMAC[mac] = station.VLAN
			}
		}
	}
	total := strconv.Itoa(len(vlanByMAC))
	if len(vlanByMAC) == 0 {
		return total, nil
	}
	counts := make(map[int]int)
	for _, vlan := range vlanByMAC {
		// Without a VLAN for each station, a displayed count could be low.
		if vlan == 0 {
			return total, nil
		}
		counts[vlan]++
	}
	return total, counts
}

func (card *visualCard) security() (label string, ppsk bool) {
	for _, instance := range card.instances {
		security, native := instance.Security, instance.NativeSecurity
		if security == "" && native == "" {
			security, native = card.wlan.Security, card.wlan.NativeSecurity
		}
		count := instance.CredentialCount
		if count == nil {
			count = card.wlan.CredentialCount
		}
		next, isPPSK := visualSecurity(security, native, count)
		if label != "" && label != next {
			label = "Mixed"
		} else {
			label = next
		}
		ppsk = ppsk || isPPSK
	}
	return label, ppsk
}

func visualSecurity(security wireless.Security, native string, count *int) (string, bool) {
	switch security {
	case wireless.WPA2:
		if count != nil && *count > 1 {
			return "WPA2 PPSK", true
		}
		return "WPA2", false
	case wireless.WPA3:
		return "WPA3", false
	case wireless.Transition:
		return "WPA2/WPA3", false
	}
	switch strings.ToLower(native) {
	case "":
		return "?", false
	case "none", "open":
		return "Open", false
	case "wep", "wep-open", "wep-shared":
		return "WEP", false
	default:
		return native, strings.HasPrefix(strings.ToUpper(native), "PPSK")
	}
}

func (card *visualCard) destinations(ppsk bool) (destinations []wireless.VLANDestination, unknown bool) {
	names := make(map[int]string)
	for _, instance := range card.instances {
		effective := instance.VLANDestinations
		if len(effective) == 0 && !ppsk && instance.VLAN != nil {
			effective = []wireless.VLANDestination{{ID: *instance.VLAN}}
		}
		if len(effective) == 0 {
			unknown = true
		}
		for _, dest := range effective {
			previous, found := names[dest.ID]
			if !found {
				names[dest.ID] = dest.Name
			} else if previous != dest.Name {
				names[dest.ID] = ""
			}
		}
	}
	for id, name := range names {
		destinations = append(destinations, wireless.VLANDestination{ID: id, Name: name})
	}
	slices.SortFunc(destinations, func(a, b wireless.VLANDestination) int { return cmp.Compare(a.ID, b.ID) })
	return destinations, unknown
}
