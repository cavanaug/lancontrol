package trendnetedge

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	fdbScript   = "/DS/DFT.js"
	fdbPageSize = 20
	fdbMaxPages = (4096 + fdbPageSize - 1) / fdbPageSize // TEG-S80ES v1 supports 4K entries.
)

func (d *device) MACTable(ctx context.Context) ([]switches.MACEntry, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	// The stock UI's refresh and page forms only change the FDB view.
	if _, err := d.request(ctx, http.MethodPost, "/cgi/dft_sel_port.cgi", url.Values{"searchport": {"0"}}); err != nil {
		return nil, err
	}
	data, err := d.script(ctx, fdbScript)
	if err != nil {
		return nil, err
	}
	total, err := data.number("ds_TotalPage", 0, fdbMaxPages)
	if err != nil {
		return nil, err
	}
	result := make([]switches.MACEntry, 0, total*fdbPageSize)
	if total == 0 {
		if _, err := readFDBPage(data, 1, 0); err != nil {
			return nil, err
		}
		return result, nil
	}
	independent, err := d.independentVLANLearning(ctx, data)
	if err != nil {
		return nil, err
	}
	type macKey struct {
		address string
		vlan    int
	}
	seen := make(map[macKey]bool)
	for page := 1; page <= total; page++ {
		if page != 1 {
			form := url.Values{"portsel": {"0"}, "pagenum": {strconv.Itoa(page)}}
			if _, err := d.request(ctx, http.MethodPost, "/cgi/changePage.cgi", form); err != nil {
				return nil, err
			}
			data, err = d.script(ctx, fdbScript)
			if err != nil {
				return nil, err
			}
		}
		rows, err := readFDBPage(data, page, total)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			entry, err := d.decodeFDBRow(row, independent)
			if err != nil {
				return nil, err
			}
			key := macKey{address: entry.Address, vlan: entry.VLAN}
			if seen[key] {
				return nil, invalidData("duplicate forwarding table entry")
			}
			seen[key] = true
			result = append(result, entry)
		}
	}
	return result, nil
}

func readFDBPage(data dataScript, page, total int) ([]dataRow, error) {
	if _, err := data.number("ds_FindPort", 0, 0); err != nil {
		return nil, err
	}
	if _, err := data.number("ds_TotalPage", total, total); err != nil {
		return nil, err
	}
	minPage := page
	if total == 0 {
		minPage = 0
	}
	if _, err := data.number("ds_CurrPage", minPage, page); err != nil {
		return nil, err
	}
	var rows []dataRow
	if data.decode("ds_DFT", &rows) != nil || len(rows) > fdbPageSize ||
		(total == 0) != (len(rows) == 0) || page < total && len(rows) != fdbPageSize {
		return nil, invalidData("forwarding table page")
	}
	return rows, nil
}

func (d *device) decodeFDBRow(row dataRow, independent bool) (switches.MACEntry, error) {
	types := [...]string{"Static", "Dynamic", "SurveillanceVLAN", "VoiceVLAN"}
	var port, vlan, kind int
	var text string
	if !row.decode(&port, &text, &vlan, &kind) || port < 1 || port > d.ports+d.trunks ||
		kind < 0 || kind >= len(types) {
		return switches.MACEntry{}, invalidData("forwarding table row")
	}
	mac, err := net.ParseMAC(text)
	if err != nil || len(mac) != 6 {
		return switches.MACEntry{}, invalidData("forwarding table address")
	}
	id := strconv.Itoa(port)
	if port > d.ports {
		id = trunkID(port - d.ports - 1)
	}
	entry := switches.MACEntry{Address: mac.String(), Port: id, Type: types[kind]}
	if independent {
		if !validVID(vlan) {
			return switches.MACEntry{}, invalidData("forwarding table VLAN")
		}
		entry.VLAN = vlan
	}
	return entry, nil
}
