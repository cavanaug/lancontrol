package shellio

import (
	"fmt"
	"image/color"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"text/tabwriter"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"golang.org/x/term"

	"github.com/cavanaug/lancontrol/internal/display"
)

type OutputMode string

const (
	Simple OutputMode = "simple"
	Pretty OutputMode = "pretty"
)

func ParseOutputMode(value string) (OutputMode, error) {
	switch OutputMode(value) {
	case Simple, Pretty:
		return OutputMode(value), nil
	default:
		return "", fmt.Errorf("invalid output mode %q; use simple or pretty", value)
	}
}

type tableOutput struct {
	io.Writer
	color bool
}

// WithOutputMode selects pretty tables on a capable terminal. Other writes
// pass through unchanged, and redirected output keeps the simple layout.
func WithOutputMode(out io.Writer, mode OutputMode) io.Writer {
	if mode != Pretty || !IsTerminal(out) || os.Getenv("TERM") == "dumb" {
		return out
	}
	return &tableOutput{Writer: out, color: os.Getenv("NO_COLOR") == ""}
}

// TerminalWidth reports the current width and whether out is a terminal, even
// when it carries table preferences. A terminal can have an unknown width.
func TerminalWidth(out io.Writer) (int, bool) {
	if styled, ok := out.(*tableOutput); ok {
		out = styled.Writer
	}
	if !IsTerminal(out) {
		return 0, false
	}
	width, _, _ := term.GetSize(int(out.(*os.File).Fd()))
	return width, true
}

// CellRole describes the value in a table column independently of its heading.
type CellRole uint8

const (
	Number CellRole = iota + 1
	IPAddress
	MACAddress
	Interface
	LinkState
	Muted
	Warning
	Fault
	Success
)

type tableCell struct{ row, col int }

// Table emits one set of headers and its rows in the selected console layout.
type Table struct {
	simple *tabwriter.Writer
	err    error
	pretty *tableOutput
	header []string
	rows   [][]string
	widths []int
	roles  map[int]CellRole
	marks  map[tableCell]CellRole
}

func NewTable(out io.Writer, headers ...string) *Table {
	return NewTableWithWidths(out, nil, headers...)
}

// NewTableWithWidths sets content widths shared by a group of tables.
func NewTableWithWidths(out io.Writer, widths []int, headers ...string) *Table {
	if pretty, ok := out.(*tableOutput); ok {
		return &Table{pretty: pretty, header: displayCells(headers), widths: widths}
	}
	t := &Table{simple: simpleTable(out), widths: widths}
	if len(headers) != 0 {
		t.Row(headers...)
	}
	return t
}

func simpleTable(out io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
}

func (t *Table) Column(index int, role CellRole) {
	if t.pretty == nil {
		return
	}
	if t.roles == nil {
		t.roles = make(map[int]CellRole)
	}
	t.roles[index] = role
}

func (t *Table) Row(cells ...string) {
	t.writeRow(displayCells(cells))
}

// CellPart is a portion of a cell with optional status styling and a line break.
type CellPart struct {
	Text        string
	Role        CellRole
	BreakBefore bool
}

// RowWithParts replaces the selected columns with formatted parts. Each part
// is escaped as in Row. Plain output uses aligned continuation rows.
func (t *Table) RowWithParts(columns map[int][]CellPart, cells ...string) {
	rows := [][]string{displayCells(cells)}
	colored := t.pretty != nil && t.pretty.color
	for col, parts := range columns {
		if col < 0 || col >= len(cells) || len(parts) == 0 {
			continue
		}
		lines := cellPartLines(parts, colored)
		if t.pretty != nil {
			rows[0][col] = strings.Join(lines, "\n")
			continue
		}
		for i, line := range lines {
			if i == len(rows) {
				rows = append(rows, make([]string, len(cells)))
			}
			rows[i][col] = line
		}
	}
	for _, row := range rows {
		t.writeRow(row)
	}
}

func cellPartLines(parts []CellPart, colored bool) []string {
	var lines []string
	var line strings.Builder
	for _, part := range parts {
		if part.BreakBefore {
			lines = append(lines, line.String())
			line.Reset()
		}
		text := display.Value(part.Text)
		if colored && part.Role != 0 {
			text = statusStyle(lipgloss.NewStyle(), part.Role).Render(text)
		}
		line.WriteString(text)
	}
	return append(lines, line.String())
}

func (t *Table) writeRow(cells []string) {
	if t.pretty != nil {
		t.rows = append(t.rows, cells)
	} else if t.err == nil {
		for i := range min(len(cells)-1, len(t.widths)) {
			cells[i] += strings.Repeat(" ", max(0, t.widths[i]-lipgloss.Width(cells[i])))
		}
		_, t.err = fmt.Fprintln(t.simple, strings.Join(cells, "\t"))
	}
}

// MarkCell overrides the role of a cell in the last row added.
func (t *Table) MarkCell(column int, role CellRole) {
	if len(t.rows) == 0 {
		return
	}
	if t.marks == nil {
		t.marks = make(map[tableCell]CellRole)
	}
	t.marks[tableCell{len(t.rows) - 1, column}] = role
}

func (t *Table) Flush() error {
	if t.pretty == nil {
		if t.err != nil {
			return t.err
		}
		return t.simple.Flush()
	}
	width, _ := TerminalWidth(t.pretty)
	return t.flushPretty(width)
}

func (t *Table) flushPretty(width int) error {
	rows := t.rows
	if t.pretty.color {
		rows = make([][]string, len(t.rows))
		for row, cells := range t.rows {
			rows[row] = make([]string, len(cells))
			for col, value := range cells {
				if t.cellRole(row, col) == IPAddress {
					value = colorIPAddresses(value)
				}
				rows[row][col] = value
			}
		}
	}
	rendered := table.New().
		Border(lipgloss.RoundedBorder()).
		Headers(t.header...).
		Rows(rows...).
		StyleFunc(t.cellStyle).
		Render()
	if rendered == "" {
		return nil
	}
	if width > 0 && lipgloss.Width(rendered) > width {
		rendered = t.stackedRows(rows, width)
	}
	_, err := fmt.Fprintln(t.pretty, rendered)
	return err
}

// A narrow terminal gets one labeled field per line so values never wrap
// underneath an unrelated column or lose their headings.
func (t *Table) stackedRows(rows [][]string, width int) string {
	if len(rows) == 0 {
		return lipgloss.Wrap(strings.Join(t.header, " | "), width, "")
	}
	var result strings.Builder
	for row, cells := range rows {
		if row > 0 {
			result.WriteByte('\n')
		}
		for col, value := range cells {
			var field string
			if col < len(t.header) && t.header[col] != "" {
				field = t.cellStyle(table.HeaderRow, col).Width(0).Padding(0).Render(t.header[col] + ":")
			}
			if value != "" {
				if field != "" {
					field += " "
				}
				field += t.cellStyle(row, col).Width(0).Padding(0).Render(value)
			}
			result.WriteString(lipgloss.Wrap(field, width, ""))
			result.WriteByte('\n')
		}
	}
	return strings.TrimSuffix(result.String(), "\n")
}

func (t *Table) cellRole(row, col int) CellRole {
	if mark, ok := t.marks[tableCell{row, col}]; ok {
		return mark
	}
	return t.roles[col]
}

func (t *Table) cellStyle(row, col int) lipgloss.Style {
	style := lipgloss.NewStyle().Padding(0, 1)
	if col < len(t.widths) {
		style = style.Width(t.widths[col] + style.GetHorizontalFrameSize())
	}
	role := t.cellRole(row, col)
	if role == Number {
		style = style.Align(lipgloss.Right)
	}
	if !t.pretty.color {
		return style
	}
	if row == table.HeaderRow {
		return style.Bold(true)
	}
	var value string
	if row >= 0 && row < len(t.rows) && col < len(t.rows[row]) {
		value = t.rows[row][col]
	}
	switch role {
	case MACAddress:
		if _, err := net.ParseMAC(value); err == nil {
			return style.Foreground(lipgloss.Yellow)
		}
	case Interface:
		return style.Foreground(lipgloss.Cyan)
	case LinkState:
		switch strings.ToLower(value) {
		case "up":
			return style.Foreground(lipgloss.Green)
		case "down":
			return style.Foreground(lipgloss.BrightBlack)
		}
	}
	return statusStyle(style, role)
}

func statusStyle(style lipgloss.Style, role CellRole) lipgloss.Style {
	switch role {
	case Muted:
		return style.Foreground(lipgloss.BrightBlack)
	case Warning:
		return style.Foreground(lipgloss.Yellow)
	case Fault:
		return style.Foreground(lipgloss.Red)
	case Success:
		return style.Foreground(lipgloss.Green)
	}
	return style
}

func colorIPAddresses(value string) string {
	items := strings.Split(value, ",")
	for i, item := range items {
		text := strings.TrimSpace(item)
		addrText, _, hasPrefix := strings.Cut(text, "/")
		address, err := netip.ParseAddr(addrText)
		if hasPrefix {
			prefix, prefixErr := netip.ParsePrefix(text)
			address, err = prefix.Addr(), prefixErr
		}
		if err != nil {
			continue
		}
		var foreground color.Color = lipgloss.Magenta
		if address.Is6() {
			foreground = lipgloss.BrightBlue
		}
		painted := lipgloss.NewStyle().Foreground(foreground).Render(addrText)
		items[i] = strings.Replace(item, addrText, painted, 1)
	}
	return strings.Join(items, ",")
}

// IPValue formats an address printed outside a table using the same palette.
func IPValue(out io.Writer, value string) string {
	value = display.Value(value)
	if styled, ok := out.(*tableOutput); ok && styled.color {
		return colorIPAddresses(value)
	}
	return value
}

func displayCells(cells []string) []string {
	result := make([]string, len(cells))
	for i, cell := range cells {
		result[i] = display.Value(cell)
	}
	return result
}
