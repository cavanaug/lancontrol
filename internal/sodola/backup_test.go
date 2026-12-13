package sodola

import (
	"reflect"
	"testing"
)

func TestDecodeBackup(t *testing.T) {
	image := make([]byte, 2626)
	for port := range 9 {
		copy(image[1228+port*2:], []byte{0, 120})
	}
	for offset := 1330; offset < 1394; offset++ {
		image[offset] = 0xff
	}
	copy(image[1330:], []byte{0, 120})
	copy(image[1396:], "\x00\x78Lab")
	copy(image[1415:], "\x01\x01")
	copy(image[1419:], "\x01\x00")

	vlans, ports, err := DecodeBackup(image)
	want := []VLAN{{ID: 120, Name: "Lab", Tagged: []string{"9"}, Untagged: []string{"1"}}}
	if err != nil || !reflect.DeepEqual(vlans, want) {
		t.Fatalf("VLANs = %+v, %v; want %+v", vlans, err, want)
	}
	if len(ports) != 9 || ports[0].Port != "1" || ports[8].Port != "9" || ports[8].PVID != 120 {
		t.Fatalf("unexpected backup PVIDs: %+v", ports)
	}

	image[1331] = 121
	if vlans, ports, err = DecodeBackup(image); err == nil || vlans != nil || ports != nil {
		t.Fatalf("inconsistent VLAN index accepted: %+v, %+v, %v", vlans, ports, err)
	}
}
