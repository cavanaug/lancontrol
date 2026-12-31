package trendnetrpc

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	dynamicFDBPath = "/iss/specific/dynamic_fdb_table_data.js"
	fdbPageSize    = 40
	fdbLimit       = 32768
)

// This CGI quotes its numeric strings and MAC addresses with apostrophes.
// Normalize only those literals and decode the response as data.
var fdbLiteral = regexp.MustCompile(`'([0-9a-fA-F:-]*)'`)

func hasDynamicFDBUI(page []byte) bool {
	return bytes.Contains(page, []byte(`"chunk-2d228c38":"f5184ee2"`))
}

type fdbRow struct {
	Count   *number `json:"Count"`
	VLAN    *number `json:"FdbId"`
	Address string  `json:"FdbMacAddr"`
	Port    *number `json:"FdbPort"`
	Status  *number `json:"FdbStatus"`
}

func (c *Client) MACTable(ctx context.Context) ([]switches.MACEntry, error) {
	return readQualified(ctx, c, func(s *session) ([]switches.MACEntry, error) {
		if !s.hasMultiGigLayer2() {
			return nil, ErrUnsupportedProfile
		}
		page, err := s.webUIPage(ctx)
		if err != nil {
			return nil, err
		}
		if !hasDynamicFDBUI(page) {
			return nil, ErrUnsupportedProfile
		}
		var vlan struct {
			Mode number `json:"vlanFwdTabMode"`
		}
		if err := s.get(ctx, "vlanGlobal", &vlan); err != nil {
			return nil, err
		}
		if vlan.Mode != 1 && vlan.Mode != 2 {
			return nil, errors.New("unrecognized TRENDnet forwarding database mode")
		}
		return s.readFDB(ctx, vlan.Mode == 1)
	})
}

func (s *session) readFDB(ctx context.Context, independent bool) ([]switches.MACEntry, error) {
	type fdbKey struct {
		vlan    int
		address string
	}
	seen := make(map[fdbKey]bool)
	result := []switches.MACEntry{}
	total := 1
	for first := 1; first <= total; first += fdbPageSize {
		rows, err := s.readFDBPage(ctx, first)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 || rows[0].Count == nil || *rows[0].Count < 0 || *rows[0].Count > fdbLimit {
			return nil, errors.New("invalid TRENDnet forwarding database count")
		}
		count := int(*rows[0].Count)
		if first == 1 {
			total = count
			if total == 0 && len(rows) == 1 {
				return result, nil
			}
		}
		if total != count || len(rows) != min(fdbPageSize, total-first+1) {
			return nil, errors.New("TRENDnet forwarding database changed or returned an incomplete page")
		}
		for _, row := range rows {
			entry, err := s.decodeFDBEntry(row, independent)
			if err != nil {
				return nil, err
			}
			key := fdbKey{entry.VLAN, entry.Address}
			if seen[key] {
				return nil, errors.New("duplicate TRENDnet forwarding database entry")
			}
			seen[key] = true
			result = append(result, entry)
		}
	}
	return result, nil
}

func (s *session) readFDBPage(ctx context.Context, first int) ([]fdbRow, error) {
	query := url.Values{
		"Gambit": {s.token}, "Port": {"0"},
		"From": {strconv.Itoa(first)}, "To": {strconv.Itoa(first + fdbPageSize - 1)},
	}
	raw, err := s.client.request(ctx, "Read forwarding table", dynamicFDBPath, query.Encode(), "")
	if err != nil {
		return nil, err
	}
	reply, err := decodeReply(fdbLiteral.ReplaceAll(raw, []byte(`"${1}"`)))
	if err != nil {
		return nil, err
	}
	var rows []fdbRow
	if err := unmarshalResult(reply.Result, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *session) decodeFDBEntry(row fdbRow, independent bool) (switches.MACEntry, error) {
	types := [...]string{"", "other", "invalid", "dynamic", "self", "static"}
	mac, err := net.ParseMAC(row.Address)
	if err != nil || len(mac) != 6 || row.Status == nil || *row.Status < 1 || int(*row.Status) >= len(types) ||
		row.Port == nil || *row.Port < 1 || int(*row.Port) > s.profile.ports+s.profile.lags {
		return switches.MACEntry{}, errors.New("invalid TRENDnet forwarding database entry")
	}
	port := int(*row.Port)
	entry := switches.MACEntry{Address: mac.String(), Type: types[*row.Status], Port: strconv.Itoa(port)}
	if port > s.profile.ports {
		entry.Port = "po" + strconv.Itoa(port-s.profile.ports)
	}
	if independent {
		if row.VLAN == nil || *row.VLAN < 1 || *row.VLAN > 4094 {
			return switches.MACEntry{}, errors.New("invalid TRENDnet forwarding database VLAN")
		}
		entry.VLAN = int(*row.VLAN)
	}
	return entry, nil
}
