package tplink

import (
	"bytes"
	"context"
	"errors"
	"strconv"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const mirrorPath = "/PortMirrorRpm.htm"

func (d *device) PortMirroring(ctx context.Context) ([]switches.MirrorSession, error) {
	page, err := d.request(ctx, mirrorPath, nil)
	if err != nil {
		return nil, err
	}
	document, err := goquery.NewDocumentFromReader(bytes.NewReader(page))
	if err != nil {
		return nil, errors.New("could not parse TP-Link mirror page")
	}
	var ports, mode, destination int
	var data struct {
		Ingress []int
		Egress  []int
	}
	for _, field := range []struct {
		name string
		dest any
	}{{"max_port_num", &ports}, {"MirrEn", &mode}, {"MirrPort", &destination}, {"mirr_info", &data}} {
		if err := parsePageData(document, mirrorPath, field.name, field.dest); err != nil {
			return nil, err
		}
	}
	// This stock page returns two trailing zero slots beyond the eight ports.
	if ports != portCount || mode < 0 || mode > 1 || destination < 0 || destination > ports ||
		mode == 1 && destination == 0 || len(data.Ingress) != ports+2 || len(data.Egress) != ports+2 {
		return nil, errors.New("invalid TP-Link mirror configuration")
	}
	session := switches.MirrorSession{ID: 1, Enabled: mode == 1, RXSourcePorts: []string{}, TXSourcePorts: []string{}}
	if destination != 0 {
		session.DestinationPort = strconv.Itoa(destination)
	}
	for i, rx := range data.Ingress {
		tx := data.Egress[i]
		if rx < 0 || rx > 1 || tx < 0 || tx > 1 || rx+tx != 0 && (i >= ports || i+1 == destination) {
			return nil, errors.New("invalid TP-Link mirror source")
		}
		port := strconv.Itoa(i + 1)
		if rx == 1 {
			session.RXSourcePorts = append(session.RXSourcePorts, port)
		}
		if tx == 1 {
			session.TXSourcePorts = append(session.TXSourcePorts, port)
		}
	}
	return []switches.MirrorSession{session}, nil
}
