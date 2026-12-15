package main

import (
	"context"
	"fmt"
	"io"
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

func (c *console) frontPanelCommand(uplink string) liveCommand {
	s := c.device.Services
	show := func(out io.Writer, status []switches.PortStatus) error {
		return c.showFrontPanel(out, status, uplink)
	}
	switch {
	case s.Status != nil && s.ManagementUplink != nil && uplink == "":
		type panelRead struct {
			status []switches.PortStatus
			uplink string
		}
		return bindRead(c, "show front-panel", s.Status,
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
				return c.showFrontPanel(out, data.status, data.uplink)
			})
	case s.Status != nil:
		return bindRead(c, "show front-panel", s.Status, switches.StatusReader.PortStatus, show)
	case s.Inventory != nil:
		return bindRead(c, "show front-panel", s.Inventory, switches.InventoryReader.Inventory,
			func(out io.Writer, inventory switches.Inventory) error {
				ports := make([]switches.PortStatus, 0, len(inventory.Interfaces))
				for _, p := range inventory.Interfaces {
					ports = append(ports, switches.PortStatus{Port: p.Port, Enabled: p.Enabled, LinkUp: p.LinkUp})
				}
				return show(out, ports)
			})
	default:
		if c.device.Session != nil && len(panelTemplate(c.device.Identity()).banks) > 0 {
			// A qualified template already supplies the sockets. The remaining
			// service may also list logical ports (e.g., NETGEAR Telnet LAGs).
			return liveCommand{name: "show front-panel", run: func(_ context.Context) error {
				return show(c.out, nil)
			}}
		}
		return bindRead(c, "show front-panel", s.PortVLAN, switches.PortVLANReader.PortVLANs,
			func(out io.Writer, inventory []switches.PortVLAN) error {
				ports := make([]switches.PortStatus, 0, len(inventory))
				for _, p := range inventory {
					ports = append(ports, switches.PortStatus{Port: p.Port})
				}
				return show(out, ports)
			})
	}
}

func (c *console) showFrontPanel(out io.Writer, status []switches.PortStatus, uplink string) error {
	width, color := 80, false
	if file, ok := out.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		if cols, _, err := term.GetSize(int(file.Fd())); err == nil && cols > 0 {
			width = cols
		}
		color = os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	}
	host := (&url.URL{Host: c.promptHost}).Hostname()
	return renderFrontPanel(out, c.device.Identity(), host, c.device.Draft, status, width, color, uplink)
}

type panelState struct {
	label string
	color string // ANSI truecolor background channels.
}

type panelRate struct {
	mbps  int
	state panelState
}

var panelRates = []panelRate{
	{10, panelState{"10M", "145;113;78"}},
	{100, panelState{"100M", "152;120;76"}},
	{1000, panelState{"1G", "90;140;99"}},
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

func renderFrontPanel(out io.Writer, id switches.Identity, host string, draft bool, status []switches.PortStatus, width int, color bool, uplink string) error {
	width = max(width, 8)
	ports := make(map[string]switches.PortStatus, len(status))
	for _, port := range status {
		if port.Port != "" {
			ports[port.Port] = port
		}
	}
	columns, rates := panelColumns(id, ports)
	if uplink != "" {
		found := false
		for i := range columns {
			for j, jack := range columns[i].jacks {
				if jack.id == uplink {
					columns[i].jacks[j].uplink = true
					found = true
				}
			}
		}
		if !found {
			return fmt.Errorf("uplink %q does not match a port in the panel", uplink)
		}
	}
	exact := rates != nil
	var legend []panelState
	if color {
		legend = panelLegend(rates, ports)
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
	if !exact {
		header = append(header, "Generic port map · physical layout unverified")
	}
	portCount := 0
	for _, column := range columns {
		for _, jack := range column.jacks {
			if jack.id != "" {
				portCount++
			}
		}
		if column.width()+4 > width {
			// A long native identifier cannot fit in a drawing at this width.
			for _, text := range header {
				fmt.Fprintln(&body, strings.Join(wrapPanelText(text, width), "\n"))
			}
			for _, column := range columns {
				for _, jack := range column.jacks {
					if jack.id != "" {
						port := ports[jack.id]
						text := panelText(jack.label) + " " + jackState(port).label
						if jack.isUplink(port) {
							text += " ▲"
						}
						fmt.Fprintln(&body, strings.Join(wrapPanelText(text, width), "\n"))
					}
				}
			}
			writePanelFooter(&body, id, width, nil)
			_, err := io.WriteString(out, body.String())
			return err
		}
	}

	const rim = "80;94;112"
	const chassis = "37;49;65"
	legendAtSide := false
	for start := 0; start < len(columns) || start == 0; {
		var bank [2][4]strings.Builder
		var annotated [2]bool
		used := 0
		end := start
		for ; end < len(columns); end++ {
			column := columns[end]
			cellWidth := column.width()
			gap := 0
			if end != start {
				gap = 1
				if column.gap {
					gap++
				}
				if used+gap+cellWidth+4 > width {
					break
				}
			}
			for i, jack := range column.jacks {
				lines := drawPanelJack(jack, ports[jack.id], cellWidth, color)
				annotated[i] = annotated[i] || strings.TrimSpace(lines[3]) != ""
				lines[3] = panelPaint(lines[3], "", chassis, color)
				for j, text := range lines {
					bank[i][j].WriteString(panelPaint(strings.Repeat(" ", gap), "", chassis, color))
					bank[i][j].WriteString(text)
				}
			}
			used += gap + cellWidth
		}

		columnsUsed := used
		if start == 0 {
			for _, line := range header {
				used = max(used, min(width-4, len([]rune(line))))
			}
		} else {
			fmt.Fprintln(&body)
			fmt.Fprintln(&body, strings.Join(wrapPanelText("Front panel continued (left to right)", width), "\n"))
		}
		frame := []string{panelPaint("╔"+strings.Repeat("═", used+2)+"╗", rim, chassis, color)}
		line := func(text string, columns int) {
			frame = append(frame, panelPaint("║ ", rim, chassis, color)+text+
				panelPaint(strings.Repeat(" ", used-columns)+" ║", rim, chassis, color))
		}
		if start == 0 {
			for _, text := range header {
				for _, part := range wrapPanelText(text, max(used, 1)) {
					line(panelPaint(part, "", chassis, color), len([]rune(part)))
				}
			}
		}
		if end == start {
			msg := "No physical ports reported"
			if used >= len(msg) {
				line(panelPaint(msg, "", chassis, color), len(msg))
			}
		}
		for row := range bank {
			if !panelHasJacks(columns[start:end], row) && !(row == 0 && panelHasJacks(columns[start:end], 1)) {
				continue
			}
			order := [4]int{0, 1, 2, 3}
			if row == 1 {
				order = [4]int{1, 2, 0, 3}
			}
			for _, i := range order {
				if i == 3 && !annotated[row] {
					break
				}
				line(bank[row][i].String(), columnsUsed)
			}
		}
		frame = append(frame, panelPaint("╚"+strings.Repeat("═", used+2)+"╝", rim, chassis, color))
		if start == 0 && len(legend) != 0 && portCount < 48 && used+4+2+len("[  ] 100M") <= width {
			writePanelSideLegend(&body, frame, used+4, legend)
			legendAtSide = true
		} else {
			fmt.Fprintln(&body, strings.Join(frame, "\n"))
		}
		start = end
		if end == len(columns) {
			break
		}
	}
	if legendAtSide {
		legend = nil
	}
	writePanelFooter(&body, id, width, legend)
	_, err := io.WriteString(out, body.String())
	return err
}

func (column panelColumn) width() int {
	return max(4, len(panelText(column.jacks[0].label)), len(panelText(column.jacks[1].label)))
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

func writePanelSideLegend(out *strings.Builder, frame []string, width int, legend []panelState) {
	frameTop := max(0, (len(legend)-len(frame))/2)
	legendTop := max(0, (len(frame)-len(legend))/2)
	for row := range max(len(frame), len(legend)) {
		if i := row - frameTop; i >= 0 && i < len(frame) {
			fmt.Fprint(out, frame[i])
		} else {
			fmt.Fprint(out, strings.Repeat(" ", width))
		}
		if i := row - legendTop; i >= 0 && i < len(legend) {
			fmt.Fprint(out, "  ", panelSpeedSwatch(legend[i]))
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

func panelHasJacks(columns []panelColumn, row int) bool {
	for _, column := range columns {
		if column.jacks[row].id != "" {
			return true
		}
	}
	return false
}

func drawPanelJack(jack panelJack, status switches.PortStatus, width int, color bool) [4]string {
	const chassis = "37;49;65"
	if jack.id == "" {
		space := panelPaint(strings.Repeat(" ", width), "", chassis, color)
		return [4]string{space, space, space, space}
	}
	label := panelPaint(panelCenter(panelText(jack.label), width), "", chassis, color)
	state := jackState(status)
	top, bottom := "▛▘▝▜", "▙▄▄▟" // Tab points up in the upper row.
	if !jack.tabUp {
		top, bottom = "▛▀▀▜", "▙▖▗▟"
	}
	if jack.fiber {
		top, bottom = "    ", "╶──╴"
	}
	annotation := state.label
	var topText, bottomText string
	if state.label == "up" || state.label == "na" || state.label == "??" {
		annotation = ""
		if jack.fiber {
			topText = state.label
		} else if jack.tabUp {
			bottomText = state.label
		} else {
			topText = state.label
		}
	}
	if jack.isUplink(status) {
		switch {
		case jack.fiber && topText != "":
			bottomText = "▲─"
		case jack.fiber:
			topText = "▲ "
		case bottomText == "" && (topText != "" || jack.tabUp):
			bottomText = "▲ "
		default:
			topText = "▲ "
		}
	}
	if jack.fiber && topText == "" && slices.ContainsFunc(panelRates, func(rate panelRate) bool {
		return rate.state == state
	}) {
		top, topText = "▕  ▏", "▪▪"
	}
	pad := func(face, content string) string {
		extra := width - 4
		painted := panelPaint(face, "80;94;112", state.color, color)
		if content != "" {
			edges := []rune(face)
			painted = panelPaint(string(edges[0]), "80;94;112", state.color, color) +
				panelPaint(content, "", state.color, color) +
				panelPaint(string(edges[3]), "80;94;112", state.color, color)
		}
		return panelPaint(strings.Repeat(" ", extra/2), "", chassis, color) +
			painted +
			panelPaint(strings.Repeat(" ", extra-extra/2), "", chassis, color)
	}
	if color {
		annotation = ""
	}
	return [4]string{label, pad(top, topText), pad(bottom, bottomText), panelCenter(annotation, width)}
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
