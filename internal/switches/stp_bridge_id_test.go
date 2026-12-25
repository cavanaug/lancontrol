package switches

import "testing"

func TestParseSTPBridgeID(t *testing.T) {
	want := [8]byte{0x60, 0x01, 0x02, 0, 0, 0, 0xab, 0xcd}
	for _, input := range []string{
		"6001.02000000ABCD", "60:01:02:00:00:00:ab:cd", "60-01-02-00-00-00-Ab-Cd",
		"6001.0200.0000.abcd", "600102000000abcd",
	} {
		if got, ok := ParseSTPBridgeID(input); !ok || got != want {
			t.Errorf("ParseSTPBridgeID(%q) = %x, %v; want %x, true", input, got, ok, want)
		}
	}
	// Zero priority does not make a nonzero bridge ID absent.
	if got, ok := ParseSTPBridgeID("0000.020000000010"); !ok || got != ([8]byte{0, 0, 2, 0, 0, 0, 0, 0x10}) {
		t.Errorf("zero priority with nonzero MAC: got %x, %v", got, ok)
	}
	for _, input := range []string{
		"", "0000.000000000000", "00:00:00:00:00:00:00:00", "02:00:00:00:00:10", "0200.0000.0010",
		"6001.02000000001", "6001.0200000000100", "6001.02000000001z", "6001.020000.00010", "60.00020000000010",
		"60:00:02-00:00:00:00:10", "60:00:02:00:00:00:00:10:00:00:00:00:00:00:00:00:00:00:00:00",
	} {
		if got, ok := ParseSTPBridgeID(input); ok || got != ([8]byte{}) {
			t.Errorf("ParseSTPBridgeID(%q) = %x, %v; want zero, false", input, got, ok)
		}
	}
}
