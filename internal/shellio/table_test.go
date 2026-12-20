package shellio

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestSimpleTableEscapesTabsWithoutQuoting(t *testing.T) {
	var out bytes.Buffer
	table := NewTable(&out, "Port", "Name", "Link")
	table.Row("1", "test\tport", "up")
	table.Row("2", "", "")
	if err := table.Flush(); err != nil {
		t.Fatal(err)
	}
	const want = "Port  Name        Link\n1     test\\tport  up\n2                 \n"
	if got := out.String(); got != want {
		t.Fatalf("simple table = %q, want %q", got, want)
	}
}

func TestTableRendersExplicitCellLines(t *testing.T) {
	for _, pretty := range []bool{false, true} {
		var out bytes.Buffer
		var table *Table
		if pretty {
			table = NewTable(&tableOutput{Writer: &out}, "Station", "Link rate")
		} else {
			table = NewTable(&out, "Station", "Link rate")
		}
		table.RowWithParts(map[int][]CellPart{
			1: {{Text: "RX 72.2"}, {Text: "TX 65\nuntrusted", BreakBefore: true}},
		}, "fixture", "")
		if err := table.Flush(); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(out.String(), "\n")
		i := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, "RX 72.2") })
		if i < 0 || i+1 >= len(lines) || !strings.Contains(lines[i+1], `TX 65\nuntrusted`) ||
			strings.Contains(lines[i+1], "fixture") ||
			strings.Index(lines[i], "RX 72.2") != strings.Index(lines[i+1], "TX 65") {
			t.Fatalf("pretty=%t: wrapped column is misaligned or escaped incorrectly: %q", pretty, &out)
		}
	}
}

func TestPrettyTableSeparatesLayoutFromColor(t *testing.T) {
	for _, color := range []bool{false, true} {
		var out bytes.Buffer
		table := NewTable(&tableOutput{Writer: &out, color: color}, "Address", "Port", "Packets")
		table.Column(0, IPAddress)
		table.Column(2, Number)
		table.Row("192.0.2.1", `界 "edge"`, "1")
		table.Row("2001:db8::1", "eth0\x1b[2J", "200")
		table.Row("", "eth1\x9b2J", "")
		if err := table.Flush(); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if !strings.Contains(got, "╭") || !strings.Contains(got, `界 "edge"`) ||
			strings.Contains(got, "\x1b[2J") || !strings.Contains(got, `eth0\x1b[2J`) {
			t.Fatalf("pretty table (color=%t) = %q", color, got)
		}
		if !strings.Contains(got, "eth1\ufffd2J") {
			t.Fatalf("invalid UTF-8 was not replaced: %q", got)
		}
		if color != strings.Contains(got, "\x1b[") {
			t.Fatalf("pretty table color=%t: %q", color, got)
		}
		if !color && !strings.Contains(got, "       1 │") {
			t.Fatalf("packet count is not right-aligned: %q", got)
		}
	}
}

func TestPrettyTableAddressesUseRegularWeightAndDistinctColors(t *testing.T) {
	var out bytes.Buffer
	table := NewTable(&tableOutput{Writer: &out, color: true}, "Value")
	table.Column(0, IPAddress)
	table.Row("192.0.2.4/24")
	table.Row("2001:db8::1/64")
	table.Row("switch-name")
	table.Row("02:00:5e:10:00:01")
	table.MarkCell(0, MACAddress)
	if err := table.Flush(); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		`\x1b\[35m192\.0\.2\.4\x1b\[0?m/24`,
		`\x1b\[94m2001:db8::1\x1b\[0?m/64`,
		`\x1b\[33m02:00:5e:10:00:01`,
	} {
		if !regexp.MustCompile(want).MatchString(got) {
			t.Errorf("missing regular-weight accent %q in %q", want, got)
		}
	}
	if strings.Contains(got, "\x1b[36mswitch-name") || strings.Contains(got, "\x1b[35mswitch-name") {
		t.Errorf("colored a value that isn't an address: %q", got)
	}
}

func TestIPValueLeavesPrefixLengthsUncolored(t *testing.T) {
	const addresses = "192.0.2.4/24, 2001:db8::1/64"
	const colored = `^\x1b\[35m192\.0\.2\.4\x1b\[0?m/24, \x1b\[94m2001:db8::1\x1b\[0?m/64$`
	var out bytes.Buffer
	if got := IPValue(&tableOutput{Writer: &out, color: true}, addresses); !regexp.MustCompile(colored).MatchString(got) {
		t.Errorf("address list = %q, want colors limited to each address", got)
	}
	if got := IPValue(&out, addresses); got != addresses {
		t.Errorf("plain address list = %q, want %q", got, addresses)
	}
}

func TestStackedPrettyTableLeavesPrefixLengthsUncolored(t *testing.T) {
	var out bytes.Buffer
	table := NewTable(&tableOutput{Writer: &out, color: true}, "IPv6", "Description")
	table.Column(0, IPAddress)
	table.Row("2001:db8::1/64", "A long description to force stacked layout")
	if err := table.flushPretty(24); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Contains(got, "╭") || !regexp.MustCompile(`\x1b\[94m2001:db8::1\x1b\[0?m/64`).MatchString(got) {
		t.Fatalf("stacked layout did not leave the prefix uncolored: %q", got)
	}
}

func TestPrettyModeFallsBackForRedirectedOutput(t *testing.T) {
	var out bytes.Buffer
	table := NewTable(WithOutputMode(&out, Pretty), "Port", "Link")
	table.Row("1", "up")
	if err := table.Flush(); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "Port  Link\n1     up\n"; got != want {
		t.Fatalf("redirected table = %q, want %q", got, want)
	}
}

func TestPrettyTableStacksLabeledFieldsWhenNarrow(t *testing.T) {
	var out bytes.Buffer
	table := NewTable(&tableOutput{Writer: &out}, "Port", "Description", "Link")
	table.Row("eth0", "123456789012345678901234567890", "up")
	table.Row("eth1", "guest", "down")
	if err := table.flushPretty(24); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, line := range strings.Split(got, "\n") {
		if len(line) > 24 {
			t.Fatalf("narrow table overflow: %q", line)
		}
	}
	want := "Port: eth0\nDescription:\n123456789012345678901234\n567890\nLink: up\n\nPort: eth1\nDescription: guest\nLink: down\n"
	if got != want {
		t.Fatalf("stacked table = %q, want %q", got, want)
	}
}

func TestPrettyTableStylesAnnotatedCells(t *testing.T) {
	var out bytes.Buffer
	table := NewTable(&tableOutput{Writer: &out, color: true}, "State")
	table.Row("inconsistent")
	table.MarkCell(0, Warning)
	table.Row("inconsistent")
	if err := table.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out.String(), "\x1b[33m"); got != 1 {
		t.Fatalf("want one warning despite identical text: %q", out.String())
	}
}

func TestPrettyTableColorsIndividualPartsBesideMultilineCells(t *testing.T) {
	var coloredReadings = regexp.MustCompile(`\x1b\[32m-65\x1b\[0?m / \x1b\[31m-80\x1b\[0?m / \x1b\[33m15\x1b\[0?m`)
	for _, color := range []bool{true, false} {
		var out bytes.Buffer
		table := NewTable(&tableOutput{Writer: &out, color: color}, "Signal/Noise/SNR", "Link rate")
		table.RowWithParts(map[int][]CellPart{
			0: {{Text: "-65", Role: Success}, {Text: " / "}, {Text: "-80", Role: Fault}, {Text: " / "}, {Text: "15", Role: Warning}},
			1: {{Text: "RX 72.2"}, {Text: "TX 65", BreakBefore: true}},
		}, "", "")
		if err := table.Flush(); err != nil {
			t.Fatal(err)
		}
		if color && !coloredReadings.MatchString(out.String()) ||
			!color && (strings.Contains(out.String(), "\x1b[") || !strings.Contains(out.String(), "-65 / -80 / 15")) {
			t.Errorf("color=%t, expected matching color state for readings in %q", color, &out)
		}
	}
}

func TestPrettyTablesShareWidthAcrossStatusAndCompactLayouts(t *testing.T) {
	for _, layout := range []struct {
		widths []int
		header []string
		row    []string
	}{
		{[]int{30, 12}, []string{"Management", "Availability"}, []string{"show version", "Available"}},
		{[]int{30, 12}, []string{"Topology", "Availability"}, []string{"show spanning-tree", "Unavailable"}},
		{[]int{45}, []string{"Management"}, []string{"show version"}},
	} {
		var out bytes.Buffer
		table := NewTableWithWidths(&tableOutput{Writer: &out}, layout.widths, layout.header...)
		table.Row(layout.row...)
		if err := table.Flush(); err != nil {
			t.Fatal(err)
		}
		for line := range strings.SplitSeq(strings.TrimSuffix(out.String(), "\n"), "\n") {
			if got := len([]rune(line)); got != 49 {
				t.Errorf("got width %d; want 49: %q", got, line)
			}
		}
	}
}
