package wificli

import (
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/display"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func printRFReport(out io.Writer, report wireless.RFReport, selectedRadio string, detail bool) error {
	radios := report.Radios
	if selectedRadio != "" {
		index := slices.IndexFunc(radios, func(radio wireless.Radio) bool { return radio.ID == selectedRadio })
		if index < 0 {
			return invalid("no such radio on this access point")
		}
		radios = radios[index : index+1]
	}
	name := strings.TrimSpace(report.Device.Vendor + " " + report.Device.Model)
	if report.Device.Hostname != "" {
		name = report.Device.Hostname + " (" + name + ")"
	}
	if _, err := fmt.Fprintln(out, "RF report:", display.Value(name)); err != nil {
		return err
	}
	if len(report.Unavailable) != 0 {
		if _, err := fmt.Fprintln(out, "Could not read:", strings.Join(report.Unavailable, ", ")); err != nil {
			return err
		}
	}
	if len(radios) == 0 {
		_, err := fmt.Fprintln(out, "No radios reported.")
		return err
	}
	for _, radio := range radios {
		band := string(radio.Band)
		if band == "" {
			band = "unknown band"
		}
		state := "unknown"
		if radio.Up != nil {
			state = "down"
			if *radio.Up {
				state = "up"
			}
		}
		width := number(radio.WidthMHz)
		if radio.WidthMHz == nil && radio.NativeWidth != "" {
			width = radio.NativeWidth
		}
		country := radio.Country
		if country == "" {
			country = "-"
		}
		if _, err := fmt.Fprintf(out, "\n%s (%s) — %s\nChannel: %s | Frequency (MHz): %s | Width (MHz): %s | Power (dBm): %s | Country: %s\n",
			display.Value(radio.ID), display.Value(band), state, number(radio.Channel),
			number(radio.FrequencyMHz), display.Value(width), number(radio.TxPowerDBm), display.Value(country)); err != nil {
			return err
		}
		if err := printRFConditions(out, radio, report.Survey, detail); err != nil {
			return err
		}
		if err := printRFCoverage(out, radio.ID, report.Clients, detail); err != nil {
			return err
		}
		if err := printRFNeighbors(out, radio.ID, report.Neighbors, detail); err != nil {
			return err
		}
	}
	return nil
}

func operatingSurvey(radio wireless.Radio, surveys []wireless.Survey) *wireless.Survey {
	if radio.ID == "" || radio.Up != nil && !*radio.Up {
		return nil
	}
	var match *wireless.Survey
	for i := range surveys {
		row := &surveys[i]
		if row.RadioID != radio.ID || !row.InUse || row.FrequencyMHz <= 0 ||
			radio.FrequencyMHz != nil && row.FrequencyMHz != *radio.FrequencyMHz {
			continue
		}
		if match != nil {
			return nil
		}
		match = row
	}
	return match
}

func printRFConditions(out io.Writer, radio wireless.Radio, survey *[]wireless.Survey, detail bool) error {
	if survey == nil {
		_, err := fmt.Fprintln(out, "Channel conditions: unavailable")
		return err
	}
	var rows []wireless.Survey
	if detail {
		for _, row := range *survey {
			if row.RadioID == radio.ID {
				rows = append(rows, row)
			}
		}
	} else if row := operatingSurvey(radio, *survey); row != nil {
		rows = append(rows, *row)
	}
	if len(rows) == 0 {
		_, err := fmt.Fprintln(out, "Channel conditions: no survey samples in this view")
		return err
	}
	if _, err := fmt.Fprintln(out, "Channel conditions (driver survey samples):"); err != nil {
		return err
	}
	table := shellio.NewTable(out, "FREQ (MHz)", "NOISE (dBm)", "ACTIVE (ms)", "BUSY (%)", "RX (%)", "TX (%)", "IN USE")
	for i := range 6 {
		table.Column(i, shellio.Number)
	}
	for _, row := range rows {
		table.Row(strconv.Itoa(row.FrequencyMHz), number(row.NoiseDBm), number(row.ActiveMS),
			formatPercent(row.Utilization), formatAirtime(row.RxMS, row.ActiveMS),
			formatAirtime(row.TxMS, row.ActiveMS), strconv.FormatBool(row.InUse))
	}
	return table.Flush()
}

func formatAirtime(elapsed, active *uint64) string {
	if elapsed == nil || active == nil || *active == 0 || *elapsed > *active {
		return "-"
	}
	return formatPercent(new(100 * float64(*elapsed) / float64(*active)))
}

func formatPercent(percentage *float64) string {
	if percentage == nil || !(*percentage >= 0 && *percentage <= 100) {
		return "-"
	}
	return strconv.FormatFloat(*percentage, 'f', 1, 64)
}

func printRFCoverage(out io.Writer, radio string, clients *[]wireless.Client, detail bool) error {
	if clients == nil {
		_, err := fmt.Fprintln(out, "Associated clients: unavailable")
		return err
	}
	var rows []wireless.Client
	var strong, good, weak, veryWeak, unknown int
	for _, client := range *clients {
		if client.RadioID != radio {
			continue
		}
		rows = append(rows, client)
		switch signal := client.SignalDBm; {
		case signal == nil:
			unknown++
		case *signal >= -60:
			strong++
		case *signal >= -69:
			good++
		case *signal >= -79:
			weak++
		default:
			veryWeak++
		}
	}
	if _, err := fmt.Fprintln(out, "Associated clients:", len(rows)); err != nil || len(rows) == 0 {
		return err
	}
	if _, err := fmt.Fprintf(out, "Client signal (dBm): >=-60: %d | -69..-61: %d | -79..-70: %d | <=-80: %d | unknown: %d\n",
		strong, good, weak, veryWeak, unknown); err != nil {
		return err
	}
	if detail {
		return printObservation(out, rows)
	}
	return nil
}

func printRFNeighbors(out io.Writer, radio string, neighbors *wireless.Scan, detail bool) error {
	if neighbors == nil {
		_, err := fmt.Fprintln(out, "Nearby networks: unavailable")
		return err
	}
	var rows []wireless.Neighbor
	for _, neighbor := range neighbors.Neighbors {
		if neighbor.RadioID == radio {
			rows = append(rows, neighbor)
		}
	}
	label := "Nearby networks:"
	if neighbors.Cached {
		label = "Nearby networks (cached):"
	}
	if _, err := fmt.Fprintln(out, label, len(rows)); err != nil {
		return err
	}
	if detail && len(rows) > 0 {
		view := *neighbors
		view.Neighbors = rows
		return printObservation(out, view)
	}
	return nil
}
