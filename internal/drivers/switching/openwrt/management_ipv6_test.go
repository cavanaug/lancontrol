package openwrt

import (
	"errors"
	"net/netip"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestManagementIPv6RejectsAmbiguousScope(t *testing.T) {
	for _, tc := range []struct {
		name string
		ip   string
		dump string
	}{
		{
			name: "multiple interfaces own the SSH address",
			ip:   "2001:db8::2",
			dump: `{"interface":[
				{"up":true,"l3_device":"br-lan","ipv6-address":[{"address":"2001:db8::2","mask":64}]},
				{"up":true,"l3_device":"wan","ipv6-address":[{"address":"2001:0db8::2","mask":64}]}
			]}`,
		},
		{
			name: "multiple applicable IPv6 gateways",
			ip:   "2001:db8::2",
			dump: `{"interface":[{
				"up":true,"l3_device":"br-lan","ipv6-address":[{"address":"2001:db8::2","mask":64}],
				"route":[{"target":"::","mask":0,"nexthop":"fe80::1","source":"2001:db8::/64"},
				         {"target":"::","mask":0,"nexthop":"fe80::2","source":"::/0","table":254,"type":1}]
			}]}`,
		},
		{
			name: "link-local SSH address needs a device scope",
			ip:   "fe80::2",
			dump: `{"interface":[{
				"up":true,"l3_device":"br-lan","ipv6-address":[{"address":"fe80::2","mask":64}]
			}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := decodeManagementIPv6(tc.dump, netip.MustParseAddr(tc.ip)); !errors.Is(err, switches.ErrUnsupported) {
				t.Fatalf("management IPv6 = %+v, %v; want unsupported", got, err)
			}
		})
	}
}

func TestManagementIPv6HonorsLinkLocalDeviceScope(t *testing.T) {
	const dump = `{"interface":[
		{"up":true,"l3_device":"wan","ipv6-address":[{"address":"fe80::2","mask":64}]},
		{"up":true,"l3_device":"br-lan","ipv6-address":[{"address":"fe80::2","mask":64}],
		 "route":[{"target":"::","mask":0,"nexthop":"fe80::1"}]}
	]}`
	got, err := decodeManagementIPv6(dump, netip.MustParseAddr("fe80::2%br-lan"))
	if err != nil || got.EffectiveGateway != "fe80::1" || len(got.Addresses) != 1 ||
		got.Addresses[0] != (switches.ManagementIPv6Address{Interface: "br-lan", Address: "fe80::2/64"}) {
		t.Fatalf("unexpected management IPv6: %+v, %v", got, err)
	}
}

func TestManagementIPv6RejectsInvalidDefaultRouteMask(t *testing.T) {
	const dump = `{"interface":[{
		"up":true,"l3_device":"br-lan","ipv6-address":[{"address":"2001:db8::2","mask":64}],
		"route":[{"target":"::","nexthop":"fe80::1"}]
	}]}`
	if got, err := decodeManagementIPv6(dump, netip.MustParseAddr("2001:db8::2")); err == nil {
		t.Fatalf("accepted malformed IPv6 route: %+v", got)
	}
}
