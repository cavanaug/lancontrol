package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	systemRoot = ".1.3.6.1.2.1.1"
	ifRoot     = ".1.3.6.1.2.1.2"
	ifXRoot    = ".1.3.6.1.2.1.31.1.1"
	etherRoot  = ".1.3.6.1.2.1.10.7.2"
	entityRoot = ".1.3.6.1.2.1.47.1.1.1"
	bridgeRoot = ".1.3.6.1.2.1.17.1"
	stpRoot    = ".1.3.6.1.2.1.17.2"
	fdbRoot    = ".1.3.6.1.2.1.17.4.3"
	qFDBRoot   = ".1.3.6.1.2.1.17.7.1.2.2"
	vlanRoot   = ".1.3.6.1.2.1.17.7.1.4"
	lldpLocal  = ".1.0.8802.1.1.2.1.3"
	lldpRemote = ".1.0.8802.1.1.2.1.4.1"
	// IEEE MIB objects can follow the Internet subtree under iso.org.
	endOfMIBProbe    = ".1.3.6.1.2147483647"
	endOfISOOrgProbe = ".1.3.2147483647"
)

var roots = []string{systemRoot, ifRoot, ifXRoot, etherRoot, bridgeRoot, stpRoot, fdbRoot, qFDBRoot, vlanRoot, lldpLocal, lldpRemote, entityRoot}

type binding struct {
	OID    string `json:"oid"`
	Syntax string `json:"asn1"`
	Value  string `json:"value"`
}

type observation struct {
	At              time.Time            `json:"at"`
	Rows            []binding            `json:"rows"`
	Error           string               `json:"error,omitempty"`
	RequestedOID    string               `json:"requested_oid,omitempty"`
	IndividualGETAt map[string]time.Time `json:"individual_get_at,omitempty"`
}

type samples map[string]observation

func oidArcs(oid string) []uint32 {
	if !strings.HasPrefix(oid, ".") {
		return nil
	}
	var arcs []uint32
	for _, part := range strings.Split(oid[1:], ".") {
		n, err := strconv.ParseUint(part, 10, 32)
		if err != nil || strconv.FormatUint(n, 10) != part {
			return nil
		}
		arcs = append(arcs, uint32(n))
	}
	if len(arcs) < 2 || arcs[0] > 2 || arcs[0] < 2 && arcs[1] > 39 {
		return nil
	}
	return arcs
}

func inSubtree(oid, root string) bool { return oid == root || strings.HasPrefix(oid, root+".") }

// Net-SNMP can wrap even short hex strings and prints Timeticks with both
// numeric ticks and a display string. Keep the original numeric OID and type.
func parseResponse(r io.Reader, root string, walk bool) ([]binding, error) {
	rows, parseErr := scanResponse(r, root, walk)
normalize:
	for i := range rows {
		row := &rows[i]
		switch row.Syntax {
		case "Hex-STRING":
			raw, err := hex.DecodeString(strings.Join(strings.Fields(row.Value), ""))
			if err != nil {
				rows, parseErr = rows[:i], errors.New("invalid hex SNMP value")
				break normalize
			}
			// Store octets as hex so captures preserve non-UTF-8 bytes.
			row.Syntax, row.Value = "OCTET STRING", hex.EncodeToString(raw)
		case "STRING", "BITS":
			row.Syntax = "OCTET STRING"
			row.Value = hex.EncodeToString([]byte(strings.Trim(row.Value, `"`)))
		case "Timeticks":
			if ticks, _, ok := strings.Cut(strings.TrimPrefix(row.Value, "("), ")"); ok {
				row.Value = ticks
			}
		}
	}
	if parseErr != nil && !walk {
		return nil, parseErr
	}
	return rows, parseErr
}

func scanResponse(r io.Reader, root string, walk bool) ([]binding, error) {
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 4096), 256<<10)
	var rows []binding
	var previous []uint32
	ended := false
	for scan.Scan() {
		line := scan.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		oid, value, ok := strings.Cut(line, " = ")
		if !ok {
			if !ended && len(rows) > 0 && rows[len(rows)-1].Syntax == "Hex-STRING" &&
				!slices.ContainsFunc(strings.Fields(line), func(word string) bool { return len(word) != 2 }) {
				rows[len(rows)-1].Value += " " + line
				continue
			}
			return rows, errors.New("unexpected SNMP output")
		}
		arcs := oidArcs(oid)
		if arcs == nil || walk && !inSubtree(oid, root) {
			return rows, errors.New("invalid or out-of-order walk OID")
		}
		value = strings.TrimSpace(value)
		var syntax string
		switch {
		case strings.HasPrefix(value, "No Such Object"):
			syntax, value = "exception", "noSuchObject"
		case strings.HasPrefix(value, "No Such Instance"):
			syntax, value = "exception", "noSuchInstance"
		case strings.HasPrefix(value, "No more variables"):
			syntax, value = "exception", "endOfMibView"
		case value == `""`:
			syntax, value = "OCTET STRING", ""
		default:
			syntax, value, ok = strings.Cut(value, ":")
			if !ok {
				return rows, errors.New("untyped SNMP value")
			}
			value = strings.TrimSpace(value)
		}
		if walk {
			if syntax == "exception" {
				cursor := root
				if len(rows) > 0 {
					cursor = rows[len(rows)-1].OID
				}
				if value != "endOfMibView" || oid != cursor {
					return rows, errors.New("invalid walk termination")
				}
				ended = true
				continue
			}
			if ended || slices.Compare(previous, arcs) >= 0 {
				return rows, errors.New("invalid or out-of-order walk OID")
			}
			previous = arcs
		}
		rows = append(rows, binding{oid, syntax, value})
	}
	return rows, scan.Err()
}

type endpoint struct{ target, config string }

// Bound both execution time and output. Configuration and credentials never
// appear in argv or in diagnostics from the child process.
func (ep endpoint) request(ctx context.Context, tool, root string, walk bool, oids ...string) observation {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	args := []string{"-m", "", "-On", "-Oe", "-Ox", "-r", "0", "-t", "2"}
	if tool == "snmpbulkwalk" || tool == "snmpbulkget" {
		args = append(args, "-Cr10")
	}
	args = append(args, ep.target)
	args = append(args, oids...)
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "LD_LIBRARY_PATH=" + os.Getenv("LD_LIBRARY_PATH"),
		"SNMPCONFPATH=" + ep.config, "LC_ALL=C",
	}
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return observation{At: time.Now(), Error: "could_not_start_client"}
	}
	const maxResponse = 8 << 20
	body, readErr := io.ReadAll(io.LimitReader(out, maxResponse+1))
	if len(body) > maxResponse || readErr != nil {
		cancel()
	}
	runErr := cmd.Wait()
	result := observation{At: time.Now()}
	switch {
	case len(body) > maxResponse:
		result.Error = "response_limit"
	case readErr != nil || runErr != nil:
		result.Error = "request_failed"
		for _, reason := range []struct{ marker, code string }{
			{"OID not increasing", "non_increasing_oid"},
			{"Timeout:", "request_timeout"},
			{"Error in packet", "agent_error"},
		} {
			if bytes.Contains(diagnostic.Bytes(), []byte(reason.marker)) {
				result.Error = reason.code
				break
			}
		}
		if walk {
			// Net-SNMP can print valid preceding data before reporting a
			// failure later in the walk. Retain only a validated prefix.
			result.Rows, _ = parseResponse(bytes.NewReader(body), root, true)
		}
	default:
		result.Rows, err = parseResponse(bytes.NewReader(body), root, walk)
		if err != nil {
			result.Error = "invalid_response"
		}
	}
	return result
}

func (ep endpoint) warm(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	probes := []string{systemRoot + ".5.0", ifRoot + ".1.0", ifEntry + ".10.1", stpRoot + ".5.0",
		fdbEntry + ".1.0.0.0.0.0.0", staticEgress + ".1", pvidColumn + ".1", lldpLocal + ".3.0"}
	// GET may return genErr while an authorized request starts a cache
	// refresh. Warm each group independently, including groups whose
	// eventual answer will be a successful missing-instance exception.
	for len(probes) > 0 && ctx.Err() == nil {
		pending := probes[:0]
		for _, oid := range probes {
			if ep.request(ctx, "snmpget", "", false, oid).Error != "" {
				pending = append(pending, oid)
			}
		}
		probes = pending
		if len(probes) != 0 {
			timer := time.NewTimer(300 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
			}
		}
	}
}

func (ep endpoint) collect(ctx context.Context, tree []string) samples {
	out := make(samples, len(tree))
	for _, root := range tree {
		out[root] = ep.request(ctx, "snmpbulkwalk", root, true, root)
	}
	return out
}

func (ep endpoint) probeEndOfMIB(ctx context.Context) observation {
	probe := endOfMIBProbe
	response := ep.request(ctx, "snmpbulkget", "", false, probe)
	if response.Error == "" && len(response.Rows) != 0 {
		first := response.Rows[0]
		if first.Syntax != "exception" && slices.Compare(oidArcs(first.OID), oidArcs(probe)) > 0 {
			probe = endOfISOOrgProbe
			response = ep.request(ctx, "snmpbulkget", "", false, probe)
		}
	}
	response.RequestedOID = probe
	return response
}

func (ep endpoint) completeInterfaceRead(ctx context.Context, reads samples, indices map[string]portMapping) {
	if len(indices) == 0 {
		return
	}
	// A native agent may time out on a subtree walk but answer individual
	// requests reliably. Recover the label and status evidence first.
	ep.completeColumns(ctx, reads, ifXRoot, indices, 1, []string{ifName, ifHighSpeed, ifAlias})
	ep.completeColumns(ctx, reads, ifRoot, indices, 6, []string{ifIndex, ifDescr, ifType, ifMTU, ifSpeed, adminStatus, operStatus,
		ifEntry + ".10", ifEntry + ".11", ifEntry + ".12", ifEntry + ".14",
		ifEntry + ".16", ifEntry + ".17", ifEntry + ".18", ifEntry + ".20"})
}

func (ep endpoint) completeColumns(ctx context.Context, reads samples, root string, indices map[string]portMapping, batchSize int, columns []string) {
	part := reads[root]
	if part.Error == "" {
		return
	}
	complete := make(map[string]binding, len(part.Rows))
	for _, row := range part.Rows {
		complete[row.OID] = row
	}
	var oids []string
	for _, mapping := range indices {
		for _, column := range columns {
			oid := idx(column, mapping.NativeIfIndex)
			if _, seen := complete[oid]; !seen {
				oids = append(oids, oid)
			}
		}
	}
	slices.Sort(oids)
	for offset := 0; offset < len(oids) && ctx.Err() == nil; offset += batchSize {
		batch := oids[offset:min(offset+batchSize, len(oids))]
		sample := ep.request(ctx, "snmpget", "", false, batch...)
		for _, row := range sample.Rows {
			if row.Syntax != "exception" && slices.Contains(batch, row.OID) {
				part.Rows = append(part.Rows, row)
				if part.IndividualGETAt == nil {
					part.IndividualGETAt = make(map[string]time.Time)
				}
				part.IndividualGETAt[row.OID] = sample.At
			}
		}
	}
	slices.SortFunc(part.Rows, func(a, b binding) int {
		return slices.Compare(oidArcs(a.OID), oidArcs(b.OID))
	})
	reads[root] = part
}
