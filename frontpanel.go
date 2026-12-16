package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/cavanaug/switchctl/internal/switches"
	"golang.org/x/term"
)

const visualCommand = "show visual"

type panelView struct {
	managementUplink string
	untagged         map[string]string // Non-nil in the VLAN view.
	vlanNames        map[int]string
}

func (c *console) frontPanelCommand() liveCommand {
	s := c.device.Services
	show := func(out io.Writer, status []switches.PortStatus) error {
		return c.showFrontPanel(out, status, panelView{})
	}
	switch {
	case s.Status != nil && s.ManagementUplink != nil:
		type panelRead struct {
			status []switches.PortStatus
			uplink string
		}
		return bindRead(c, visualCommand, s.Status,
			func(reader switches.StatusReader, ctx context.Context) (panelRead, error) {
				status, err := reader.PortStatus(ctx)
				if err != nil {
					return panelRead{}, err
				}
				// This is optional metadata. Keep the diagram if the
				// management uplink is absent or cannot be read.
				port, err := s.ManagementUplink.ManagementUplink(ctx)
				if err != nil || !slices.ContainsFunc(status, func(row switches.PortStatus) bool { return row.Port == port }) {
					port = ""
				}
				return panelRead{status, port}, nil
			},
			func(out io.Writer, data panelRead) error {
				return c.showFrontPanel(out, data.status, panelView{managementUplink: data.uplink})
			})
	case s.Status != nil:
		return bindRead(c, visualCommand, s.Status, switches.StatusReader.PortStatus, show)
	case s.Inventory != nil:
		return bindRead(c, visualCommand, s.Inventory, switches.InventoryReader.Inventory,
			func(out io.Writer, inventory switches.Inventory) error {
				return show(out, panelInventoryPorts(inventory.Interfaces))
			})
	default:
		if c.device.Session != nil && len(panelTemplate(c.device.Identity()).banks) > 0 {
			// A qualified template already supplies the sockets. The remaining
			// service may also list logical ports (e.g., NETGEAR Telnet LAGs).
			return liveCommand{name: visualCommand, run: func(_ context.Context) error {
				return show(c.out, nil)
			}}
		}
		return bindRead(c, visualCommand, s.PortVLAN, switches.PortVLANReader.PortVLANs,
			func(out io.Writer, inventory []switches.PortVLAN) error {
				ports := make([]switches.PortStatus, 0, len(inventory))
				for _, p := range inventory {
					ports = append(ports, switches.PortStatus{Port: p.Port})
				}
				return show(out, ports)
			})
	}
}

func panelInventoryPorts(interfaces []switches.Interface) []switches.PortStatus {
	ports := make([]switches.PortStatus, 0, len(interfaces))
	for _, p := range interfaces {
		ports = append(ports, switches.PortStatus{Port: p.Port, Enabled: p.Enabled, LinkUp: p.LinkUp, Description: p.Description})
	}
	return ports
}

func (c *console) showFrontPanel(out io.Writer, status []switches.PortStatus, view panelView) error {
	width, color := 80, false
	if file, ok := out.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		if cols, _, err := term.GetSize(int(file.Fd())); err == nil && cols > 0 {
			width = cols
		}
		color = os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	}
	host := (&url.URL{Host: c.promptHost}).Hostname()
	return renderFrontPanel(out, c.device.Identity(), host, c.device.Draft, status, width, color, view)
}

type panelState struct {
	label string
	color string // ANSI truecolor background channels.
}

type panelRate struct {
	mbps  int
	state panelState
}

const (
	panelJackWidth = 6
	panelRim       = "80;94;112"
	panelChassis   = "37;49;65"
	panelVLANFill  = "16;22;30"
	panelLinkGreen = "90;140;99"
	panelUplink    = "▲▲"
	panelDownlink  = "▼▼"
)

var panelRates = []panelRate{
	{10, panelState{"10M", "145;113;78"}},
	{100, panelState{"100M", "152;120;76"}},
	{1000, panelState{"1G", panelLinkGreen}},
	{2500, panelState{"2.5G", "62;128;124"}},
	{5000, panelState{"5G", "86;116;149"}},
	{10000, panelState{"10G", "132;100;136"}},
}

var panelRatePrefix = regexp.MustCompile(`^([0-9]+(?:[.][0-9]+)?)\s*(gbps|mbps|gbe|m|g)?(?:full|half)?(?:$|[\s/(-])`)

func jackState(p switches.PortStatus) panelState {
	switch {
	case p.Enabled != nil && !*p.Enabled:
		return panelState{"na", "30;36;44"}
	case p.LinkUp == nil:
		return panelState{"??", "30;36;44"}
	case !*p.LinkUp:
		return panelState{"—", "0;0;0"}
	}
	// Never substitute configured port speed for negotiated link speed.
	match := panelRatePrefix.FindStringSubmatch(strings.ToLower(strings.TrimSpace(p.Negotiated)))
	if len(match) != 0 {
		rate, _ := strconv.ParseFloat(match[1], 64)
		if strings.HasPrefix(match[2], "g") {
			rate *= 1000
		}
		for _, speed := range panelRates {
			if rate == float64(speed.mbps) {
				return speed.state
			}
		}
	}
	return panelState{"up", "30;36;44"}
}

func renderFrontPanel(out io.Writer, id switches.Identity, host string, draft bool, status []switches.PortStatus, width int, color bool, view panelView) error {
	width = max(width, 8)
	ports := make(map[string]switches.PortStatus, len(status))
	for _, port := range status {
		if port.Port != "" {
			ports[port.Port] = port
		}
	}
	vlanView := view.untagged != nil
	columns, layout := panelColumns(id, ports, vlanView)
	if view.managementUplink != "" || vlanView {
		for i := range columns {
			for j := range columns[i].jacks {
				jack := &columns[i].jacks[j]
				jack.uplink = view.managementUplink != "" && jack.id == view.managementUplink
				if vlanView {
					jack.untagged = view.untagged[jack.id]
					if jack.untagged == "" {
						jack.untagged = "??"
					}
				}
			}
		}
	}
	exact := layout.rates != nil
	var legend []panelState
	if color && !vlanView {
		legend = panelLegend(layout.rates, ports)
	}
	var vlanLegend []string
	var vlanLegendWidth int
	if vlanView && len(view.vlanNames) > 0 {
		ids := slices.Sorted(maps.Keys(view.vlanNames))
		idWidth := len(strconv.Itoa(ids[len(ids)-1]))
		for _, vid := range ids {
			entry := fmt.Sprintf("%*d: %s", idWidth, vid, view.vlanNames[vid])
			vlanLegend = append(vlanLegend, entry)
			vlanLegendWidth = max(vlanLegendWidth, len(entry))
		}
	}
	var body strings.Builder
	title := strings.TrimSpace(panelText(id.Brand) + " " + panelText(id.Model))
	if exact && flintRearPanel(id) {
		title = "GL.iNet GL-MT6000"
	}
	if title == "" {
		title = "Switch"
	}
	if host = panelText(host); host != "" {
		title += " (" + host + ")"
	}
	if draft {
		title += " · draft"
	}
	header := []string{title}
	if vlanView {
		header = append(header, "Egress untagged VLAN")
	}
	if !exact {
		header = append(header, "Generic port map · physical layout unverified")
	}
	footer := func(legend []panelState) {
		if vlanView {
			for _, line := range vlanLegend {
				if len(line) > width {
					indent := strings.Repeat(" ", len(line)-len(strings.TrimLeft(line, " ")))
					line = indent + strings.Join(wrapPanelText(line, width-len(indent)), "\n"+indent)
				}
				fmt.Fprintln(&body, line)
			}
			return
		}
		writePanelFooter(&body, id, width, legend)
	}
	if slices.ContainsFunc(columns, func(column panelColumn) bool { return column.width()+4 > width }) {
		// A socket or its label cannot fit in a drawing at this width.
		for _, text := range header {
			fmt.Fprintln(&body, strings.Join(wrapPanelText(text, width), "\n"))
		}
		for _, column := range columns {
			for _, jack := range column.jacks {
				if jack.id == "" {
					continue
				}
				port := ports[jack.id]
				text := panelText(jack.label)
				if vlanView {
					text += " " + jack.untagged
				} else {
					text += " " + jackState(port).label
					if arrows := jack.linkArrows(port); arrows != "" {
						text += " " + arrows
					}
				}
				fmt.Fprintln(&body, strings.Join(wrapPanelText(text, width), "\n"))
			}
		}
		footer(nil)
		_, err := io.WriteString(out, body.String())
		return err
	}

	limit := width - 4
	fits := panelColumnsWidth(columns) <= limit
	split := layout.splitAt
	if !exact && len(columns) == 48 {
		split = 24
	}
	if !fits && split > 0 {
		left, _ := drawPanelFrame(columns[:split], ports, append(header, "Left bank"), limit, color)
		right, _ := drawPanelFrame(columns[split:], ports, []string{"Right bank"}, limit, color)
		fmt.Fprintln(&body, strings.Join(left, "\n"))
		fmt.Fprintln(&body)
		fmt.Fprintln(&body, strings.Join(right, "\n"))
	} else {
		frame, frameWidth := drawPanelFrame(columns, ports, header, limit, color)
		switch {
		case fits && len(vlanLegend) != 0 && frameWidth+2+vlanLegendWidth <= width:
			writePanelSideLegend(&body, frame, frameWidth, vlanLegend)
			vlanLegend = nil
		case fits && len(legend) != 0 && split == 0 && len(columns) < 48 && frameWidth+2+len("[  ] 100M") <= width:
			swatches := make([]string, 0, len(legend))
			for _, speed := range legend {
				swatches = append(swatches, panelSpeedSwatch(speed))
			}
			writePanelSideLegend(&body, frame, frameWidth, swatches)
			legend = nil
		default:
			fmt.Fprintln(&body, strings.Join(frame, "\n"))
		}
	}
	footer(legend)
	_, err := io.WriteString(out, body.String())
	return err
}

func drawPanelFrame(columns []panelColumn, ports map[string]switches.PortStatus, header []string, limit int, color bool) ([]string, int) {
	used := min(panelColumnsWidth(columns), limit)
	for _, text := range header {
		used = max(used, min(limit, len([]rune(text))))
	}
	frame := []string{panelPaint("╔"+strings.Repeat("═", used+2)+"╗", panelRim, panelChassis, color)}
	line := func(text string, columns int) {
		frame = append(frame, panelPaint("║ ", panelRim, panelChassis, color)+text+
			panelPaint(strings.Repeat(" ", used-columns)+" ║", panelRim, panelChassis, color))
	}
	for _, text := range header {
		for _, part := range wrapPanelText(text, used) {
			line(panelPaint(part, "", panelChassis, color), len([]rune(part)))
		}
	}
	if msg := "No physical ports reported"; len(columns) == 0 && used >= len(msg) {
		line(panelPaint(msg, "", panelChassis, color), len(msg))
	}
	for start := 0; start < len(columns); {
		if start != 0 {
			line("", 0)
		}
		end, columnsUsed := start, 0
		for ; end < len(columns); end++ {
			column := columns[end]
			size := column.width() + column.gutter(end-start)
			if columnsUsed+size > limit {
				break
			}
			columnsUsed += size
		}
		for row := range 2 {
			for _, text := range drawPanelRow(columns[start:end], row, ports, color) {
				line(text, columnsUsed)
			}
		}
		start = end
	}
	frame = append(frame, panelPaint("╚"+strings.Repeat("═", used+2)+"╝", panelRim, panelChassis, color))
	return frame, used + 4
}

func drawPanelRow(columns []panelColumn, row int, ports map[string]switches.PortStatus, color bool) []string {
	var lines [5]strings.Builder
	var populated, annotated bool
	for i, column := range columns {
		jack, cellWidth := column.jacks[row], column.width()
		gutter := panelPaint(strings.Repeat(" ", column.gutter(i)), "", panelChassis, color)
		if jack.id == "" {
			blank := gutter + panelPaint(strings.Repeat(" ", cellWidth), "", panelChassis, color)
			for j := range lines {
				lines[j].WriteString(blank)
			}
			continue
		}
		populated = true
		cell := drawPanelJack(jack, ports[jack.id], cellWidth, color)
		annotated = annotated || strings.TrimSpace(cell[4]) != ""
		cell[4] = panelPaint(cell[4], "", panelChassis, color)
		for j, text := range cell {
			lines[j].WriteString(gutter)
			lines[j].WriteString(text)
		}
	}
	if !populated {
		return nil
	}
	result := make([]string, 0, len(lines))
	if row == 0 {
		result = append(result, lines[0].String())
	}
	result = append(result, lines[1].String(), lines[2].String(), lines[3].String())
	if row == 1 {
		result = append(result, lines[0].String())
	}
	if annotated {
		result = append(result, lines[4].String())
	}
	return result
}

func panelColumnsWidth(columns []panelColumn) int {
	width := 0
	for i, column := range columns {
		width += column.width() + column.gutter(i)
	}
	return width
}

func (column panelColumn) gutter(i int) int {
	switch {
	case i == 0:
		return 0
	case column.gap:
		return 2
	default:
		return 1
	}
}

func (column panelColumn) width() int {
	return max(panelJackWidth, len(panelText(column.jacks[0].label)), len(panelText(column.jacks[1].label)))
}

func panelSpeedSwatch(state panelState) string {
	return fmt.Sprintf("[%s] %s", panelPaint("  ", "", state.color, true), state.label)
}

func panelLegend(rates []int, ports map[string]switches.PortStatus) []panelState {
	observed := make(map[panelState]bool)
	if rates == nil {
		for _, port := range ports {
			observed[jackState(port)] = true
		}
	}
	var legend []panelState
	for _, speed := range panelRates {
		if slices.Contains(rates, speed.mbps) || observed[speed.state] {
			legend = append(legend, speed.state)
		}
	}
	return legend
}

func writePanelSideLegend(out *strings.Builder, frame []string, width int, legend []string) {
	frameTop := max(0, (len(legend)-len(frame))/2)
	legendTop := max(0, (len(frame)-len(legend))/2)
	for row := range max(len(frame), len(legend)) {
		if i := row - frameTop; i >= 0 && i < len(frame) {
			fmt.Fprint(out, frame[i])
		} else {
			fmt.Fprint(out, strings.Repeat(" ", width))
		}
		if i := row - legendTop; i >= 0 && i < len(legend) {
			fmt.Fprint(out, "  ", legend[i])
		}
		fmt.Fprintln(out)
	}
}

func writePanelFooter(out *strings.Builder, id switches.Identity, width int, legend []panelState) {
	if len(legend) != 0 {
		used := 0
		for _, speed := range legend {
			size := len(speed.label) + 5
			if used > 0 {
				if used+2+size > width {
					fmt.Fprintln(out)
					used = 0
				} else {
					fmt.Fprint(out, "  ")
					used += 2
				}
			}
			fmt.Fprint(out, panelSpeedSwatch(speed))
			used += size
		}
		fmt.Fprintln(out)
	}
	line := ""
	flush := func() {
		if len(line) > width {
			fmt.Fprintln(out, strings.Join(wrapPanelText(line, width), "\n"))
		} else if line != "" {
			fmt.Fprintln(out, line)
		}
	}
	for _, part := range []struct{ label, value string }{
		{"Hardware", id.Hardware}, {"Firmware", id.Firmware}, {"Bootloader", id.Boot},
	} {
		if part.value == "" || strings.EqualFold(part.value, "not reported") {
			continue
		}
		value := strings.Join(strings.Fields(panelText(part.value)), " ")
		note := part.label + ": " + value
		if line == "" {
			line = note
		} else if len(line)+2+len(note) <= width {
			line += "  " + note
		} else {
			flush()
			line = note
		}
	}
	flush()
}

func wrapPanelText(text string, width int) []string {
	var lines []string
	for words := strings.Fields(text); len(words) > 0; words = words[1:] {
		word := []rune(words[0])
		if len(lines) > 0 && len([]rune(lines[len(lines)-1]))+1+len(word) <= width {
			lines[len(lines)-1] += " " + words[0]
			continue
		}
		for len(word) > width {
			lines = append(lines, string(word[:width]))
			word = word[width:]
		}
		lines = append(lines, string(word))
	}
	return lines
}

func drawPanelJack(jack panelJack, status switches.PortStatus, width int, color bool) [5]string {
	label := panelPaint(panelCenter(panelText(jack.label), width), "", panelChassis, color)
	copper := !jack.sfp || status.SFPModule == switches.SFPModuleRJ45
	marker, fill := jack.untagged, panelVLANFill
	var annotation string
	if marker != "" {
		if status.LinkUp != nil && *status.LinkUp && (status.Enabled == nil || *status.Enabled) {
			fill = panelLinkGreen
		}
		if len(marker) == 1 && marker[0] >= '1' && marker[0] <= '9' {
			marker = " " + marker
		}
	} else {
		state := jackState(status)
		fill = state.color
		if !color {
			annotation = state.label
		}
		switch state.label {
		case "up", "na", "??", "—":
			marker = state.label
			annotation = ""
		}
		if !copper && status.LinkUp != nil && *status.LinkUp && state.label != "na" {
			marker = "○○" // Also used as the visual default for unreported media.
			if status.SFPModule == switches.SFPModuleDAC {
				marker = "▪▪"
			}
			if state.label == "up" && status.SFPModule != switches.SFPModuleUnknown {
				annotation = "up"
			}
		}
		marker = jack.linkArrows(status) + marker
	}

	edge := func(text string) string { return panelPaint(text, panelRim, fill, color) }
	top := edge("▛▀▀▀▀▜")
	bottom := edge("▙▄▄▄▄▟")
	if copper {
		shoulder := panelPaint("██", panelRim, panelRim, color)
		if jack.latchDown {
			bottom = shoulder + edge("▄▄") + shoulder
		} else {
			top = shoulder + edge("▀▀") + shoulder
		}
	}
	middle := edge("▌") + panelPaint(panelCenter(marker, panelJackWidth-2), "", fill, color) + edge("▐")

	extra := width - panelJackWidth
	left := panelPaint(strings.Repeat(" ", extra/2), "", panelChassis, color)
	right := panelPaint(strings.Repeat(" ", extra-extra/2), "", panelChassis, color)
	return [5]string{label, left + top + right, left + middle + right, left + bottom + right, panelCenter(annotation, width)}
}

func panelCenter(s string, width int) string {
	pad := width - len([]rune(s))
	return strings.Repeat(" ", pad/2) + s + strings.Repeat(" ", pad-pad/2)
}

func panelPaint(text, fg, bg string, color bool) string {
	if !color || text == "" {
		return text
	}
	if fg == "" {
		fg = "219;229;243"
	}
	return "\x1b[38;2;" + fg + ";48;2;" + bg + "m" + text + "\x1b[0m"
}

func panelText(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		if r > unicode.MaxASCII {
			return '?'
		}
		return r
	}, s)
}
