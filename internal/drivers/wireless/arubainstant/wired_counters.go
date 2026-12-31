package arubainstant

import (
	"context"
	"errors"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const showEthernetCounters = "show interface counters"

var (
	errEthernetCounters = errors.New("Aruba Instant returned incomplete or inconsistent Ethernet counters")
	ethernetCounterPort = regexp.MustCompile(`^(eth[01]) is (?:up|down), line protocol is (up|down)$`)
	ethernetSpeedLine   = regexp.MustCompile(`^Speed (?:[0-9]+Mb/s|unknown), duplex (?:full|half|unknown)$`)
	ethernetFields      = [...]string{
		"Received packets", "Received bytes", "Receive dropped", "Receive errors",
		"Receive missed errors", "Receive overrun errors", "Receive frame errors",
		"Receive CRC errors", "Receive length errors", "Transmitted packets",
		"Transmitted bytes", "Transmitted dropped", "Transmission errors", "Lost carrier",
		"CRC/FCS errors", "Collision errors", "Runts errors", "Giants errors",
	}
)

func (ap *AP) PortCounters(ctx context.Context) ([]switches.PortCounters, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	before, err := ap.localInventory(ctx)
	if err != nil {
		return nil, err
	}
	raw, err := ap.command(ctx, "Read port counters", showEthernetCounters)
	if err != nil {
		return nil, err
	}
	rows, err := parseEthernetCounters(raw)
	if err != nil {
		return nil, err
	}
	after, err := ap.localInventory(ctx)
	if err != nil {
		return nil, err
	}
	if before.address != after.address {
		return nil, errEthernetCounters
	}
	return rows, nil
}

func parseEthernetCounters(raw string) ([]switches.PortCounters, error) {
	media := [...]string{"2.5 Gigabit Ethernet", "Gigabit Ethernet"}
	blockSize := 3 + len(ethernetFields)
	lines := instantLines(raw)
	if len(lines) != len(media)*blockSize {
		return nil, errEthernetCounters
	}
	rows := make([]switches.PortCounters, len(media))
	for block := range slices.Chunk(lines, blockSize) {
		port := ethernetCounterPort.FindStringSubmatch(block[0])
		if port == nil || !ethernetSpeedLine.MatchString(block[2]) {
			return nil, errEthernetCounters
		}
		idx := int(port[1][3] - '0')
		if rows[idx].Port != "" {
			return nil, errEthernetCounters
		}
		address, ok := strings.CutPrefix(block[1], "Hardware is "+media[idx]+", address is ")
		mac, err := net.ParseMAC(address)
		if !ok || err != nil || len(mac) != 6 {
			return nil, errEthernetCounters
		}
		var counters [len(ethernetFields)]uint64
		for i, want := range ethernetFields {
			field := strings.Fields(block[i+3])
			if len(field) < 2 || strings.Join(field[:len(field)-1], " ") != want {
				return nil, errEthernetCounters
			}
			counters[i], err = strconv.ParseUint(field[len(field)-1], 10, 64)
			if err != nil {
				return nil, errEthernetCounters
			}
		}
		// Legacy good/bad packet fields carry the native total and error
		// counts, not a sum of individual error subtypes. The native byte
		// counter width is unknown, so expose only its low 32 bits.
		traffic := switches.TrafficErrorTotals(counters[3], counters[12])
		traffic.In.Octets, traffic.Out.Octets = new(uint32(counters[1])), new(uint32(counters[10]))
		traffic.In.Discards, traffic.Out.Discards = new(uint32(counters[2])), new(uint32(counters[11]))
		rows[idx] = switches.PortCounters{Port: port[1], Link: port[2], RXGood: counters[0], TXGood: counters[9], RXBad: counters[3], TXBad: counters[12], Traffic: traffic}
	}
	return rows, nil
}
