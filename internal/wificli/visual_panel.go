package wificli

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/cavanaug/lancontrol/internal/display"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const (
	visualFace            = "Visual-Wireless"
	visualColumnGap       = 2
	visualStackGap        = 2
	visualPreferredBay    = 37
	visualMaxBaysPerRow   = 3
	visualBayOverhead     = 8 // Borders and padding around the card contents.
	visualChassisOverhead = 6 // Outer edges and margins.
)

type visualPalette bool

func (p visualPalette) ink(style, text string) string {
	if !p || text == "" {
		return text
	}
	return "\x1b[" + style + "m" + text + "\x1b[0m"
}

const (
	visualRim     = "38;2;80;94;112"
	visualMuted   = "38;2;169;184;204"
	visualMetal   = "38;2;176;176;176"
	visualVLAN    = "38;2;169;188;255"
	visualStation = "38;2;174;219;177"
	visualWPA     = "38;2;233;202;155"
	visualLegacy  = "38;2;255;163;140"
)

func renderVisual(out io.Writer, title string, lanes []*visualLane, wlansKnown bool, stations map[visualBSS][]wireless.Client, width int, color bool) error {
	if len(lanes) == 0 {
		_, err := fmt.Fprintln(out, "No radios or WLANs reported.")
		return err
	}
	if width > 0 {
		width = max(34, width)
	}
	metrics := measureVisualCards(lanes, stations)
	bayWidth := max(visualPreferredBay, metrics.minimum()+visualBayOverhead)
	palette := visualPalette(color)
	title = display.Value(title)
	headerWidth := lipgloss.Width(title) + 2 + len(visualFace) + 4
	baysPerRow := visualMaxBaysPerRow
	if width > 0 {
		headerWidth = min(headerWidth, width)
		bayWidth = min(bayWidth, width-visualChassisOverhead)
		baysPerRow = min(baysPerRow, (width-visualChassisOverhead+visualStackGap)/(bayWidth+visualStackGap))
	}
	var panel strings.Builder
	for first := 0; first < len(lanes); first += baysPerRow {
		last := min(first+baysPerRow, len(lanes))
		bodyWidth := visualChassisWidth(last-first, bayWidth)
		if first != 0 {
			panel.WriteByte('\n')
		}
		palette.chassis(&panel, title, lanes[first:last], bayWidth, metrics, max(bodyWidth, headerWidth), wlansKnown, stations)
	}
	_, err := io.WriteString(out, panel.String())
	return err
}

func visualChassisWidth(bays, bayWidth int) int {
	return visualChassisOverhead + bays*bayWidth + (bays-1)*visualStackGap
}

func (p visualPalette) chassis(out *strings.Builder, title string, lanes []*visualLane, bayWidth int, metrics visualCardColumns, width int, wlansKnown bool, stations map[visualBSS][]wireless.Client) {
	rim := p.ink(visualRim, "║")
	write := func(interior string) {
		out.WriteString(rim + " " + interior + " " + rim + "\n")
	}
	out.WriteString(p.ink(visualRim, "╔"+strings.Repeat("═", width-2)+"╗") + "\n")
	face := p.ink("1", visualFace)
	if lipgloss.Width(title)+2+len(visualFace) <= width-4 {
		write(visualEnds(p.ink("1", title), face, width-4))
	} else {
		for _, line := range visualWrap(title, width-4) {
			write(visualPad(p.ink("1", line), width-4))
		}
		write(visualEnds("", face, width-4))
	}
	write(strings.Repeat(" ", width-4))

	// If the device title needs a wider frame, center the bays and table
	// within it without stretching any individual section.
	padding := width - visualChassisWidth(len(lanes), bayWidth)
	gutter := strings.Repeat(" ", visualStackGap)
	writeBody := func(parts []string) {
		write(strings.Repeat(" ", 1+padding/2) + strings.Join(parts, gutter) + strings.Repeat(" ", 1+padding-padding/2))
	}
	bays := make([][]string, len(lanes))
	for i, lane := range lanes {
		bays[i] = p.radioBay(lane, bayWidth)
	}
	for row := range bays[0] {
		parts := make([]string, len(lanes))
		for i := range lanes {
			parts[i] = bays[i][row]
		}
		writeBody(parts)
	}

	columnWidth := bayWidth - 2 // Each SSID column has its own left and right border.
	rule := func(left, right string) {
		edge := p.ink(visualRim, left+strings.Repeat("─", columnWidth)+right)
		parts := make([]string, len(lanes))
		for i := range parts {
			parts[i] = edge
		}
		writeBody(parts)
	}
	tableRow := func(cells []string) {
		line := p.ink(visualRim, "│")
		for i, cell := range cells {
			cells[i] = line + cell + line
		}
		writeBody(cells)
	}

	rule("┌", "┐")
	ssid, security, count := p.ink(visualMuted, "SSID"), p.ink(visualMuted, "Security"), p.ink(visualStation, "Stations")
	heading, fits := metrics.row(ssid, security, count, bayWidth-visualBayOverhead)
	if fits {
		heading = "   " + heading + "   "
	} else {
		heading, fits = visualColumns(ssid, security, count, columnWidth-2)
		if !fits {
			heading, _ = visualColumns(ssid, security, p.ink(visualStation, "Sta"), columnWidth-2)
		}
		heading = " " + heading + " "
	}
	headings := make([]string, len(lanes))
	for i := range headings {
		headings[i] = heading
	}
	tableRow(headings)
	rule("├", "┤")

	columns := make([][]string, len(lanes))
	height := 0
	for i, lane := range lanes {
		for _, card := range lane.cards {
			columns[i] = append(columns[i], p.ssidCard(card, lane.radio, stations, metrics, columnWidth-2)...)
		}
		if len(columns[i]) == 0 {
			label := "WLANs ?"
			if wlansKnown {
				label = "No WLANs"
			}
			columns[i] = []string{p.ink(visualMuted, label)}
		}
		height = max(height, len(columns[i]))
	}
	for row := range height {
		cells := make([]string, len(lanes))
		for i, column := range columns {
			if row < len(column) {
				cells[i] = visualPad(" "+column[row], columnWidth)
			} else {
				cells[i] = strings.Repeat(" ", columnWidth)
			}
		}
		tableRow(cells)
	}
	rule("└", "┘")
	out.WriteString(p.ink(visualRim, "╚"+strings.Repeat("═", width-2)+"╝") + "\n")
}

func (p visualPalette) radioBay(lane *visualLane, width int) []string {
	radio := lane.radio
	band, color := "Band ?", visualMuted
	switch radio.Band {
	case wireless.Band2GHz:
		band, color = "2.4 GHz", "38;2;248;199;128"
	case wireless.Band5GHz:
		band, color = "5 GHz", "38;2;120;220;231"
	case wireless.Band6GHz:
		band, color = "6 GHz", "38;2;196;180;251"
	}
	state, stateColor := "■ ?", visualMuted
	switch {
	case radio.Up != nil && *radio.Up:
		state, stateColor = "■ UP", "1;38;2;139;225;161"
	case radio.Enabled != nil && !*radio.Enabled:
		state = "■ OFF"
	case radio.Up != nil:
		state, stateColor = "■ DOWN", "38;2;240;133;128"
	}
	channel := "CH ?"
	if radio.Channel != nil {
		channel = "CH " + strconv.Itoa(*radio.Channel)
	}

	textWidth := width - 14
	leftWidth := 9 // Enough room for band, channel and transmit power labels.
	if textWidth < 19 {
		leftWidth = 7
	}
	rightWidth := min(10, textWidth-leftWidth-1)
	gap := min(2, textWidth-leftWidth-rightWidth)
	inset := strings.Repeat(" ", (textWidth-leftWidth-gap-rightWidth)/2)
	columns := func(left, right string) string {
		leading := strings.Repeat(" ", leftWidth-lipgloss.Width(left))
		return inset + leading + left + strings.Repeat(" ", gap) + right
	}
	chanWidth := "?"
	switch {
	case radio.WidthMHz != nil:
		mhz := strconv.Itoa(*radio.WidthMHz)
		chanWidth = mhz + " MHz"
		if len(chanWidth) > rightWidth {
			chanWidth = visualClip(mhz+"M", rightWidth)
		}
	case radio.NativeWidth != "":
		chanWidth = visualClip(display.Value(radio.NativeWidth), rightWidth)
	}
	power := ""
	if radio.TxPowerDBm != nil {
		power = strconv.Itoa(*radio.TxPowerDBm) + " dBm"
		if len("TX ")+len(power) <= leftWidth {
			power = "TX " + power
		}
		power = visualClip(power, leftWidth)
	}
	busy := ""
	if lane.utilization != nil {
		busy = strconv.FormatFloat(*lane.utilization, 'f', 0, 64) + "%"
		if len(busy)+len(" busy") <= rightWidth {
			busy += " busy"
		}
	}
	// The gray stem and band-colored outline use the five-row Rounded Box.
	antennas := []string{
		p.ink(color, "╭╴     ╶╮"),
		p.ink(color, "│╭╴ ") + p.ink(visualMetal, "●") + p.ink(color, " ╶╮│"),
		p.ink(color, "│╰╴ ") + p.ink(visualMetal, "┃") + p.ink(color, " ╶╯│"),
		p.ink(color, "╰╴  ") + p.ink(visualMetal, "┃") + p.ink(color, "  ╶╯"),
		p.ink(visualMetal, "  ━━┻━━  "),
	}
	detail := []string{
		"",
		columns(p.ink(color, band), p.ink(stateColor, state)),
		columns(p.ink("1", visualClip(channel, leftWidth)), p.ink(visualMuted, chanWidth)),
		"",
		"",
	}
	if power != "" || busy != "" {
		detail[3] = columns(p.ink(visualMuted, power), p.ink(visualMuted, busy))
	}
	if lane.showID {
		id := visualClip(display.Value(radio.ID), textWidth)
		detail[4] = strings.Repeat(" ", (textWidth-lipgloss.Width(id))/2) + p.ink(visualMuted, id)
	}
	rows := []string{p.ink(color, "▛"+strings.Repeat("▀", width-2)+"▜")}
	for i, antenna := range antennas {
		rows = append(rows, p.ink(color, "▌")+" "+antenna+"  "+visualPad(detail[i], width-14)+p.ink(color, "▐"))
	}
	return append(rows, p.ink(color, "▙"+strings.Repeat("▄", width-2)+"▟"))
}

func (p visualPalette) ssidCard(card *visualCard, radio wireless.Radio, stations map[visualBSS][]wireless.Client, columns visualCardColumns, width int) []string {
	edge := p.ink(visualRim, "│")
	line := strings.Repeat("─", width-2)
	rows := []string{p.ink(visualRim, "┌"+line+"┐")}
	inside := width - 4
	add := func(content string) {
		rows = append(rows, edge+" "+visualPad(content, inside)+" "+edge)
	}
	security, ppsk := card.security()
	security = display.Value(security)
	securityColor := visualWPA
	switch security {
	case "WEP":
		securityColor = visualLegacy
	case "?":
		securityColor = visualMuted
	}
	name := display.Value(card.wlan.SSID)
	total, vlanCounts := card.stationCounts(radio, stations)
	count := p.ink(visualStation, total)
	if header, ok := columns.row(p.ink("1", name), p.ink(securityColor, security), count, inside); ok {
		add(header)
	} else if header, ok := visualColumns(p.ink("1", name), p.ink(securityColor, security), count, inside); ok {
		add(header)
	} else {
		for _, part := range visualWrap(name, inside) {
			add(p.ink("1", part))
		}
		if header, ok := visualColumns("", p.ink(securityColor, security), count, inside); ok {
			add(header)
		} else {
			for _, part := range visualWrap(security, inside) {
				add(p.ink(securityColor, part))
			}
			add(visualEnds("", count, inside))
		}
	}
	destinations, unknown := card.destinations(ppsk)
	showSingleVLANCount := len(destinations) == 1 && !unknown && total != "?"
	showVLANCounts := ppsk && len(destinations) > 1 && vlanCounts != nil
	vlanLabelWidth := 0
	if ppsk && len(destinations) > 1 {
		// Destinations are sorted by VLAN ID.
		largestID := destinations[len(destinations)-1].ID
		vlanLabelWidth = len("VLAN ") + len(strconv.Itoa(largestID))
	}
	if unknown {
		destinations = append(destinations, wireless.VLANDestination{})
	}
	for i, dest := range destinations {
		branch := "├ "
		if i == len(destinations)-1 {
			branch = "└ "
		}
		label, vlanCount := "VLAN ?", ""
		if dest.ID != 0 {
			switch {
			case showSingleVLANCount:
				vlanCount = total
			case showVLANCounts:
				vlanCount = strconv.Itoa(vlanCounts[dest.ID])
			}
			label = "VLAN " + strconv.Itoa(dest.ID)
			if named := visualPad(label, vlanLabelWidth) + " - " + display.Value(dest.Name); dest.Name != "" && lipgloss.Width(named) <= inside-4-len(vlanCount) {
				label = named
			}
		}
		add(visualEnds(p.ink(visualRim, branch)+p.ink(visualVLAN, label), p.ink(visualStation, vlanCount), inside))
	}
	return append(rows, p.ink(visualRim, "└"+line+"┘"))
}

type visualCardColumns struct {
	ssid, security, stations int
}

func measureVisualCards(lanes []*visualLane, stations map[visualBSS][]wireless.Client) visualCardColumns {
	columns := visualCardColumns{ssid: len("SSID"), security: len("Security"), stations: len("Stations")}
	for _, lane := range lanes {
		for _, card := range lane.cards {
			security, _ := card.security()
			total, _ := card.stationCounts(lane.radio, stations)
			columns.ssid = max(columns.ssid, lipgloss.Width(display.Value(card.wlan.SSID)))
			columns.security = max(columns.security, lipgloss.Width(display.Value(security)))
			columns.stations = max(columns.stations, len(total))
		}
	}
	return columns
}

func (c visualCardColumns) minimum() int {
	return c.ssid + c.security + c.stations + 2*visualColumnGap
}

func (c visualCardColumns) row(left, middle, right string, width int) (string, bool) {
	spare := width - c.minimum()
	if spare < 0 {
		return "", false
	}
	start := c.ssid + visualColumnGap + spare/2 + (c.security-lipgloss.Width(middle))/2
	return visualEnds(visualPad(left, start)+middle, right, width), true
}

func visualColumns(left, middle, right string, width int) (string, bool) {
	l, m, r := lipgloss.Width(left), lipgloss.Width(middle), lipgloss.Width(right)
	start := (width - m) / 2
	if l >= start || start+m >= width-r {
		return "", false
	}
	return left + strings.Repeat(" ", start-l) + middle + strings.Repeat(" ", width-r-start-m) + right, true
}

func visualPad(text string, width int) string {
	return text + strings.Repeat(" ", max(0, width-lipgloss.Width(text)))
}

func visualEnds(left, right string, width int) string {
	return visualPad(left, width-lipgloss.Width(right)) + right
}

func visualClip(text string, width int) string {
	if width <= 0 {
		return ""
	}
	if lipgloss.Width(text) <= width {
		return text
	}
	if width == 1 {
		return "…"
	}
	return visualWrap(text, width-1)[0] + "…"
}

func visualWrap(text string, width int) []string {
	var parts []string
	start, previous := 0, 0
	for i := range text {
		if previous > start && lipgloss.Width(text[start:i]) > width {
			parts = append(parts, text[start:previous])
			start = previous
		}
		previous = i
	}
	if previous > start && lipgloss.Width(text[start:]) > width {
		parts = append(parts, text[start:previous])
		start = previous
	}
	return append(parts, text[start:])
}
