package shellio

import (
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"golang.org/x/term"

	"github.com/cavanaug/switchctl/internal/display"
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
	Warning
	Fault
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
	if t.pretty != nil {
		t.rows = append(t.rows, displayCells(cells))
	} else if t.err == nil {
		cells = displayCells(cells)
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
	rendered := table.New().
		Border(lipgloss.RoundedBorder()).
		Headers(t.header...).
		Rows(t.rows...).
		StyleFunc(t.cellStyle).
		Render()
	if rendered == "" {
		return nil
	}
	if width > 0 && lipgloss.Width(rendered) > width {
		rendered = t.stackedRows(width)
	}
	_, err := fmt.Fprintln(t.pretty, rendered)
	return err
}

// A narrow terminal gets one labeled field per line so values never wrap
// underneath an unrelated column or lose their headings.
func (t *Table) stackedRows(width int) string {
	if len(t.rows) == 0 {
		return lipgloss.Wrap(strings.Join(t.header, " | "), width, "")
	}
	var result strings.Builder
	for row, cells := range t.rows {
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

func (t *Table) cellStyle(row, col int) lipgloss.Style {
	style := lipgloss.NewStyle().Padding(0, 1)
	if col < len(t.widths) {
		style = style.Width(t.widths[col] + style.GetHorizontalFrameSize())
	}
	role := t.roles[col]
	if mark, ok := t.marks[tableCell{row, col}]; ok {
		role = mark
	}
	if role == Number {
		style = style.Align(lipgloss.Right)
	}
	if !t.pretty.color {
		return style
	}
	if row == table.HeaderRow {
		return style.Bold(true)
	}
	switch role {
	case IPAddress:
		return style.Foreground(lipgloss.Cyan)
	case MACAddress:
		return style.Foreground(lipgloss.Magenta)
	case Interface:
		return style.Foreground(lipgloss.Blue)
	case Warning:
		return style.Foreground(lipgloss.Yellow)
	case Fault:
		return style.Foreground(lipgloss.Red)
	}
	return style
}

func displayCells(cells []string) []string {
	result := make([]string, len(cells))
	for i, cell := range cells {
		result[i] = display.Value(cell)
	}
	return result
}
