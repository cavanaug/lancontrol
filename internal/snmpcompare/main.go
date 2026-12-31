// Command snmpcompare is an opt-in qualification tool, not part of the release.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

var models = []string{"TEG-3102WS", "TEG-3284WS", "GS324T", "GS308T"}

type portMapping struct {
	NativeIfIndex int    `json:"native_if_index"`
	NativeName    string `json:"native_name"`
	NativeLLDP    int    `json:"native_lldp_port,omitempty"`
	AdapterLLDP   int    `json:"adapter_lldp_port,omitempty"`
}

type driverCapture struct {
	Started           time.Time                      `json:"started"`
	Finished          time.Time                      `json:"finished"`
	System            switchclient.SystemInfo        `json:"system"`
	Ports             []switchclient.InterfaceStatus `json:"ports"`
	FinalPorts        []switchclient.InterfaceStatus `json:"final_ports"`
	Interfaces        []switchclient.Interface       `json:"interfaces"`
	LAGs              []switchclient.LAG             `json:"lags"`
	VLANs             []switchclient.VLAN            `json:"vlans"`
	StaticVLANs       []switchclient.VLAN            `json:"static_vlans"`
	MAC               []switches.MACEntry            `json:"mac"`
	Local             switches.LLDPLocal             `json:"local_lldp"`
	Neighbors         []switches.Neighbor            `json:"neighbors"`
	SpanningTree      *switches.STPStatus            `json:"spanning_tree,omitempty"`
	FinalSpanningTree *switches.STPStatus            `json:"final_spanning_tree,omitempty"`
	Counters          []switches.PortCounters        `json:"counters"`
	FinalCounters     []switches.PortCounters        `json:"final_counters"`
	Errors            map[string]string              `json:"errors"`
}

type capture struct {
	Version      int                    `json:"version"`
	Device       switchclient.Device    `json:"device"`
	Revision     string                 `json:"driver_revision"`
	Started      time.Time              `json:"started"`
	Finished     time.Time              `json:"finished"`
	MaxSkew      time.Duration          `json:"maximum_skew_ns"`
	PortMap      map[string]portMapping `json:"port_map"`
	Driver       driverCapture          `json:"driver"`
	Native       samples                `json:"native"`
	Adapter      samples                `json:"adapter"`
	NativeAfter  samples                `json:"native_after"`
	AdapterAfter samples                `json:"adapter_after"`
}

type report struct {
	Version  int                 `json:"version"`
	Evidence string              `json:"evidence"`
	Driver   string              `json:"driver_status"`
	Native   string              `json:"native_status"`
	Adapter  string              `json:"adapter_status"`
	Mapped   int                 `json:"mapped_physical_ports"`
	Physical int                 `json:"driver_physical_ports"`
	Outcome  string              `json:"outcome"`
	Device   switchclient.Device `json:"device"`
	Revision string              `json:"driver_revision,omitempty"`
	Started  time.Time           `json:"started"`
	Finished time.Time           `json:"finished"`
	MaxSkew  string              `json:"maximum_skew"`
	Results  []result            `json:"results"`
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "snmpcompare:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("snmpcompare", flag.ContinueOnError)
	model := flags.String("model", "", "expected model: "+strings.Join(models, ", "))
	ports := flags.String("port-map", "", "JSON map from driver labels to independently identified native ports")
	raw := flags.String("capture", "", "optional new private file for raw observations")
	replay := flags.String("replay", "", "compare a capture without issuing any network requests")
	maxSkew := flags.Duration("max-skew", 45*time.Second, "maximum SNMP sampling skew for dynamic comparisons")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Read-only three-path comparison; see docs/snmpd.md for lab environment and port mapping.")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *maxSkew <= 0 {
		return errors.New("unexpected arguments or invalid --max-skew")
	}
	var c capture
	var err error
	evidence := "live"
	if *replay != "" {
		evidence = "replay"
		if *raw != "" || *ports != "" || *model != "" {
			return errors.New("--replay cannot be combined with capture or target arguments")
		}
		if err := readJSON(*replay, &c); err != nil || c.Version != 1 || !slices.Contains(models, c.Device.Model) {
			return errors.New("invalid qualification capture")
		}
	} else {
		if !slices.Contains(models, *model) {
			return errors.New("--model must name a supported reference device")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		c, err = collectLive(ctx, *model, *ports, *maxSkew)
		if err == nil && *raw != "" {
			if err := writeCapture(*raw, c); err != nil {
				return err
			}
		}
	}
	r := report{Version: 1, Evidence: evidence, Device: c.Device, Revision: c.Revision,
		Driver: "unavailable", Native: "unavailable", Adapter: "unavailable", Outcome: "unverified",
		Started: c.Started, Finished: c.Finished, MaxSkew: c.MaxSkew.String()}
	if err != nil {
		r.Evidence = "unverified"
		r.Results = []result{{Object: "hardware", Status: "inconclusive", Reason: err.Error()}}
	} else {
		r.Results = compare(c)
		if len(c.Driver.Ports) != 0 {
			r.Driver = "observed"
		}
		if indexRows(c.Native) {
			r.Native = "observed"
		}
		if indexRows(c.Adapter) {
			r.Adapter = "observed"
		}
		r.Mapped = countMapped(r.Results)
		r.Physical = len(c.Driver.Ports)
		r.Outcome = "partial"
		if r.Physical > 0 && r.Mapped == r.Physical && verifiedProtocol(r.Results) {
			r.Outcome = "core_observed"
		}
		for _, name := range []string{"system", "ports", "interfaces", "lags", "vlans", "static_vlans",
			"mac", "local_lldp", "neighbors", "counters", "final_ports", "final_counters"} {
			if failure := c.Driver.Errors[name]; failure != "" {
				status := "inconclusive"
				if failure == "unsupported" {
					status = "unsupported"
				}
				r.Results = append(r.Results, result{Object: "driver_read", Key: name, Status: status, Reason: failure})
			}
		}
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if writeErr := enc.Encode(r); writeErr != nil {
		return writeErr
	}
	if err == nil && evidence == "live" && r.Outcome == "partial" {
		return errors.New("physical port mapping or required protocol evidence is incomplete; see JSON report")
	}
	if err == nil && slices.ContainsFunc(r.Results, func(row result) bool {
		return row.Status == "adapter_defect" || row.Status == "driver_defect"
	}) {
		return errors.New("comparison found discrepancies; see JSON report")
	}
	return err
}

func countMapped(rows []result) int {
	count := 0
	for _, row := range rows {
		if row.Object == "ifIndex" && (row.Status == "match" || row.Status == "expected_difference") {
			count++
		}
	}
	return count
}

func verifiedProtocol(rows []result) bool {
	for _, endpoint := range []string{"native:", "adapter:"} {
		for _, name := range []string{"GET_scalar", "GET_missing_instance", "GETNEXT_walk", "GETBULK_termination", "walk_agreement"} {
			if !slices.ContainsFunc(rows, func(r result) bool {
				return r.Object == name && strings.HasPrefix(r.Key, endpoint) && r.Status == "match"
			}) {
				return false
			}
		}
	}
	return true
}

func indexRows(s samples) bool {
	part := s[ifRoot]
	return slices.ContainsFunc(part.Rows, func(b binding) bool {
		return b.OID != ifIndex && inSubtree(b.OID, ifIndex) && b.Syntax == "INTEGER"
	})
}

func endpointFromEnv(prefix string) (endpoint, error) {
	ep := endpoint{target: os.Getenv(prefix + "_AGENT"), config: os.Getenv(prefix + "_CONFIG")}
	info, err := os.Stat(filepath.Join(ep.config, "snmp.conf"))
	if ep.target == "" || strings.HasPrefix(ep.target, "-") || ep.config == "" || strings.Contains(ep.config, ":") ||
		err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return endpoint{}, errors.New("configure distinct native and adapter endpoints using private snmp.conf files (0600)")
	}
	return ep, nil
}

func collectLive(ctx context.Context, model, mapping string, skew time.Duration) (c capture, err error) {
	c = capture{Version: 1, Device: switchclient.Device{Model: model},
		Revision: os.Getenv("SNMP_HARDWARE_REVISION"), Started: time.Now(), MaxSkew: skew}
	defer func() { c.Finished = time.Now() }()
	if os.Getenv("SNMP_HARDWARE_TEST") != "1" {
		return c, errors.New("hardware opt-in and authorized read credentials have not been supplied")
	}
	user := os.Getenv("LANCONTROL_USERNAME")
	host, password := os.Getenv("SNMP_HARDWARE_SWITCH_HOST"), os.Getenv("LANCONTROL_PASSWORD")
	if host == "" || password == "" {
		return c, errors.New("switch management target or credential is missing")
	}
	native, err := endpointFromEnv("SNMP_HARDWARE_NATIVE")
	if err != nil {
		return c, err
	}
	adapter, err := endpointFromEnv("SNMP_HARDWARE_ADAPTER")
	if err != nil || native.target == adapter.target {
		return c, errors.New("native and adapter SNMP endpoints must be separately configured")
	}
	if mapping != "" {
		if err := readJSON(mapping, &c.PortMap); err != nil {
			return c, errors.New("could not read the port map")
		}
	}
	if err := validatePortMap(c.PortMap); err != nil {
		return c, err
	}
	// Keep one driver session across both samples. The CLI does not expose
	// the separate static VLAN and bulk counter reads used below.
	client, err := switchclient.Connect(ctx, switchclient.Config{Host: host, Username: user,
		Password: password, AllowHTTP: os.Getenv("SNMP_HARDWARE_ALLOW_HTTP") == "1", VerifiedOnly: true})
	if err != nil {
		return c, errors.New("could not authenticate and identify a verified switch profile")
	}
	defer client.Close()
	if device := client.Device(); device.Model != model || device.Firmware == "" {
		return c, errors.New("authenticated model differs from --model or did not report firmware")
	} else {
		c.Device = device
	}
	adapter.warm(ctx)
	d := &c.Driver
	d.Started, d.Errors = time.Now(), make(map[string]string)
	d.System = readDriver(d, "system", func() (switchclient.SystemInfo, error) { return client.SystemInfo(ctx) })
	d.Interfaces = readDriver(d, "interfaces", func() ([]switchclient.Interface, error) { return client.Interfaces(ctx) })
	d.LAGs = readDriver(d, "lags", func() ([]switchclient.LAG, error) { return client.LAGs(ctx) })
	d.VLANs = readDriver(d, "vlans", func() ([]switchclient.VLAN, error) { return client.VLANs(ctx) })
	d.StaticVLANs = readDriver(d, "static_vlans", func() ([]switchclient.VLAN, error) { return client.StaticVLANs(ctx) })
	d.MAC = readDriver(d, "mac", func() ([]switches.MACEntry, error) { return client.MACTable(ctx) })
	d.Local = readDriver(d, "local_lldp", func() (switches.LLDPLocal, error) { return client.LLDPLocal(ctx) })
	d.Neighbors = readDriver(d, "neighbors", func() ([]switches.Neighbor, error) { return client.LLDPNeighbors(ctx) })
	d.SpanningTree = readDriver(d, "spanning_tree", func() (*switches.STPStatus, error) {
		tree, err := client.SpanningTree(ctx)
		return &tree, err
	})
	d.Ports = readDriver(d, "ports", func() ([]switchclient.InterfaceStatus, error) { return client.InterfaceStatus(ctx) })
	d.Counters = readDriver(d, "counters", func() ([]switches.PortCounters, error) { return client.InterfaceCounters(ctx) })
	type observations struct{ first, second samples }
	poll := func(ep endpoint, m map[string]portMapping, done chan<- observations) {
		interfaceTrees := []string{systemRoot, ifRoot, ifXRoot}
		first := ep.collect(ctx, interfaceTrees)
		ep.completeInterfaceRead(ctx, first, m)
		first["GET"] = ep.request(ctx, "snmpget", "", false, systemRoot+".3.0", ifIndex+".0")
		first["GETNEXT"] = ep.request(ctx, "snmpwalk", ifRoot, true, ifRoot)
		first["GETBULK"] = ep.probeEndOfMIB(ctx)
		second := ep.collect(ctx, interfaceTrees)
		ep.completeInterfaceRead(ctx, second, m)
		for root, result := range ep.collect(ctx, roots[len(interfaceTrees):]) {
			first[root] = result
		}
		done <- observations{first, second}
	}
	n, a := make(chan observations, 1), make(chan observations, 1)
	go poll(native, c.PortMap, n)
	go poll(adapter, nil, a)
	nr, ar := <-n, <-a
	c.Native, c.NativeAfter, c.Adapter, c.AdapterAfter = nr.first, nr.second, ar.first, ar.second
	d.FinalCounters = readDriver(d, "final_counters", func() ([]switches.PortCounters, error) { return client.InterfaceCounters(ctx) })
	d.FinalPorts = readDriver(d, "final_ports", func() ([]switchclient.InterfaceStatus, error) { return client.InterfaceStatus(ctx) })
	d.FinalSpanningTree = readDriver(d, "final_spanning_tree", func() (*switches.STPStatus, error) {
		tree, err := client.SpanningTree(ctx)
		return &tree, err
	})
	d.Finished = time.Now()
	return c, nil
}

func readDriver[T any](d *driverCapture, resource string, read func() (T, error)) T {
	value, err := read()
	if errors.Is(err, switchclient.ErrUnsupported) {
		d.Errors[resource] = "unsupported"
	} else if err != nil {
		d.Errors[resource] = "read_failed"
	}
	return value
}

func validatePortMap(mapping map[string]portMapping) error {
	ifIndices, lldpPorts, adapterPorts := map[int]bool{}, map[int]bool{}, map[int]bool{}
	for port, m := range mapping {
		if port == "" || m.NativeIfIndex < 1 || m.NativeIfIndex > 2147483647 || m.NativeName == "" ||
			m.NativeLLDP < 0 || m.AdapterLLDP < 0 || ifIndices[m.NativeIfIndex] ||
			m.NativeLLDP > 0 && lldpPorts[m.NativeLLDP] || m.AdapterLLDP > 0 && adapterPorts[m.AdapterLLDP] {
			return errors.New("port map must assign each mapped physical port a native name and a unique positive native ifIndex")
		}
		ifIndices[m.NativeIfIndex], lldpPorts[m.NativeLLDP], adapterPorts[m.AdapterLLDP] = true, true, true
	}
	return nil
}

func readJSON(file string, dest any) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 64<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dest); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("unexpected data after JSON document")
	}
	return nil
}

func writeCapture(path string, c capture) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("could not create the private capture file")
	}
	err = json.NewEncoder(f).Encode(c)
	return errors.Join(err, f.Close())
}
