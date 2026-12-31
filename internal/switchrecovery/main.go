// Command switchrecovery compares VLAN and PVID evidence from two offline
// Automation API snapshots. It never connects to a switch.
package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switchclient"
)

type configuration struct {
	device switchclient.Device
	vlans  map[int]switchclient.VLAN
	pvids  map[string]*int
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: switchrecovery EXPECTED-SNAPSHOT.json OBSERVED-SNAPSHOT.json")
		os.Exit(2)
	}
	os.Exit(compareFiles(os.Args[1], os.Args[2]))
}

func compareFiles(expectedPath, observedPath string) int {
	expected, err := os.Open(expectedPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer expected.Close()
	observed, err := os.Open(observedPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer observed.Close()
	return compareSnapshots(expected, observed, os.Stdout)
}

func readConfiguration(in io.Reader) (configuration, error) {
	var envelope struct {
		Version int                    `json:"api_version"`
		Data    *switchclient.Snapshot `json:"data"`
		Error   json.RawMessage        `json:"error"`
	}
	decoder := json.NewDecoder(in)
	if err := decoder.Decode(&envelope); err != nil {
		return configuration{}, err
	}
	if _, err := decoder.Token(); err != io.EOF ||
		envelope.Version != 1 || envelope.Data == nil || envelope.Error != nil {
		return configuration{}, errors.New("expected a successful snapshot envelope")
	}
	data := envelope.Data
	device := data.Device
	if device.Brand == "" || device.Model == "" || device.Firmware == "" {
		return configuration{}, errors.New("snapshot does not identify the device profile")
	}
	device.Draft = false // Qualification is build metadata, not a device setting.
	if !data.Capabilities["vlans"] || !data.Capabilities["interfaces"] || len(data.VLANs) == 0 || len(data.Interfaces) == 0 {
		return configuration{}, errors.New("snapshot lacks VLAN or interface inventory")
	}
	config := configuration{
		device: device,
		vlans:  make(map[int]switchclient.VLAN, len(data.VLANs)),
		pvids:  make(map[string]*int, len(data.Interfaces)),
	}
	for _, vlan := range data.VLANs {
		if _, found := config.vlans[vlan.ID]; found || !validVID(vlan.ID) {
			return configuration{}, fmt.Errorf("duplicate or invalid VLAN ID %d", vlan.ID)
		}
		if vlan.Tagged == nil || vlan.Untagged == nil {
			return configuration{}, fmt.Errorf("VLAN %d membership not reported", vlan.ID)
		}
		ports := make(map[string]bool, len(vlan.Tagged)+len(vlan.Untagged))
		for _, members := range [][]string{vlan.Tagged, vlan.Untagged} {
			for _, port := range members {
				if port == "" || ports[port] {
					return configuration{}, fmt.Errorf("duplicate or empty port in VLAN %d", vlan.ID)
				}
				ports[port] = true
			}
			slices.Sort(members)
		}
		config.vlans[vlan.ID] = vlan
	}
	for _, port := range data.Interfaces {
		if _, found := config.pvids[port.Port]; found || port.Port == "" {
			return configuration{}, fmt.Errorf("duplicate or empty interface ID %q", port.Port)
		}
		if port.PVID != nil && !validVID(*port.PVID) {
			return configuration{}, fmt.Errorf("Port %s PVID not valid", port.Port)
		}
		config.pvids[port.Port] = port.PVID
	}
	return config, nil
}

func validVID(id int) bool { return id >= 1 && id <= 4094 }

func sortedKeys[K cmp.Ordered, V any](expected, observed map[K]V) []K {
	keys := append(slices.Collect(maps.Keys(expected)), slices.Collect(maps.Keys(observed))...)
	slices.Sort(keys)
	return slices.Compact(keys)
}

func compareSnapshots(expectedIn, observedIn io.Reader, out io.Writer) int {
	expected, err := readConfiguration(expectedIn)
	if err != nil {
		fmt.Fprintf(out, "Expected snapshot: %v\n", err)
		return 2
	}
	observed, err := readConfiguration(observedIn)
	if err != nil {
		fmt.Fprintf(out, "Observed snapshot: %v\n", err)
		return 2
	}
	if expected.device != observed.device {
		fmt.Fprintln(out, "Snapshot device profiles differ")
		return 2
	}
	match := compareVLANs(expected.vlans, observed.vlans, out)
	missingEvidence := false
	for _, port := range sortedKeys(expected.pvids, observed.pvids) {
		before, wantPort := expected.pvids[port]
		after, gotPort := observed.pvids[port]
		switch {
		case !wantPort || !gotPort:
			fmt.Fprintf(out, "Port %s inventory differs\n", port)
			match = false
		case before == nil || after == nil:
			fmt.Fprintf(out, "Port %s PVID not reported\n", port)
			missingEvidence = true
		case *before != *after:
			fmt.Fprintf(out, "Port %s PVID differs: expected %d, observed %d\n", port, *before, *after)
			match = false
		}
	}
	if !match {
		return 1
	}
	if missingEvidence {
		return 2
	}
	fmt.Fprintln(out, "VLAN membership and PVIDs match")
	return 0
}

func compareVLANs(expected, observed map[int]switchclient.VLAN, out io.Writer) bool {
	match := true
	for _, id := range sortedKeys(expected, observed) {
		before, wantVLAN := expected[id]
		after, gotVLAN := observed[id]
		if !wantVLAN || !gotVLAN {
			fmt.Fprintf(out, "VLAN %d inventory differs\n", id)
			match = false
			continue
		}
		if before.Name != after.Name {
			fmt.Fprintf(out, "VLAN %d name differs\n", id)
			match = false
		}
		if !slices.Equal(before.Tagged, after.Tagged) {
			fmt.Fprintf(out, "VLAN %d tagged membership differs: expected %v, observed %v\n", id, before.Tagged, after.Tagged)
			match = false
		}
		if !slices.Equal(before.Untagged, after.Untagged) {
			fmt.Fprintf(out, "VLAN %d untagged membership differs: expected %v, observed %v\n", id, before.Untagged, after.Untagged)
			match = false
		}
	}
	return match
}
