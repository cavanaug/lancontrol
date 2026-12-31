package trendnetrpc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const managementIPv4EditAsset = "/static/js/chunk-56d1f948.26d18b05.js"

func (s *session) checkManagementIPv4UI(ctx context.Context, page []byte) error {
	// This form is qualified only for the 3284WS 1.00.003 / 2.00.001.
	if !s.dualBoot || !bytes.Contains(page, []byte(`"chunk-56d1f948":"26d18b05"`)) {
		return ErrUnsupportedProfile
	}
	asset, err := s.client.request(ctx, "Check IPv4 write support", managementIPv4EditAsset, "", "")
	if err != nil {
		return err
	}
	for _, marker := range []string{`f3bf:function`, `RpcFunc("CheckIPv4",`, `RpcFunc("IpAddrModify",`,
		`"multiIfIpIndex"`, `"multiIfIpAddrAllocMethod"`, `"multiIfIpAddr"`, `"multiIfIpSubnetMask"`} {
		if !bytes.Contains(asset, []byte(marker)) {
			return fmt.Errorf("%w: unqualified TRENDnet IPv4 Interface edit form", ErrUnsupportedProfile)
		}
	}
	return nil
}

func (c *Client) PlanManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	return c.mutateManagementIPv4(ctx, intent, false)
}

func (c *Client) ApplyManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	return c.mutateManagementIPv4(ctx, intent, true)
}

func (c *Client) mutateManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.Address == nil || intent.Mode != nil && *intent.Mode != switches.IPv4Static || intent.NameServers != nil {
		return switches.Result{}, switches.ErrUnsupported
	}
	source, err := netip.ParseAddr(c.origin.Hostname())
	if err != nil || !source.Unmap().Is4() {
		return switches.Result{}, fmt.Errorf("%w: use the current literal management IPv4 address", switches.ErrInvalidRequest)
	}
	source = source.Unmap()
	var result switches.Result
	err = c.withWriteSession(ctx, apply, func(s *session) error {
		var err error
		result, err = s.mutateManagementIPv4(ctx, intent, source, apply)
		return err
	})
	return result, err
}

func (s *session) mutateManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent, source netip.Addr, apply bool) (switches.Result, error) {
	if !s.dualBoot {
		return switches.Result{}, ErrUnsupportedProfile
	}
	page, err := s.webUIPage(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if err := s.checkManagementIPv4UI(ctx, page); err != nil {
		return switches.Result{}, err
	}
	mac := s.writeMAC
	if !apply {
		mac, err = s.systemBaseMAC(ctx)
		if err != nil || mac == "" || s.client.managementIPv4MAC != "" && mac != s.client.managementIPv4MAC {
			return switches.Result{}, fmt.Errorf("%w: could not confirm TRENDnet base MAC", switches.ErrConflict)
		}
	}
	var cloud struct {
		Mode number `json:"systemCloudMode"`
	}
	if err := s.get(ctx, "sysCloudCtrl", &cloud); err != nil {
		return switches.Result{}, err
	}
	if cloud.Mode != 2 {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet is not confirmed to be locally managed", switches.ErrConflict)
	}
	tables, err := s.managementInterfaces(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	iface, err := tables.selectInterface(source, true)
	if err != nil || !validVID(iface.vlan) {
		return switches.Result{}, fmt.Errorf("%w: could not identify the active TRENDnet management IPv4 and VLAN binding", switches.ErrConflict)
	}
	if iface.method != 1 {
		return switches.Result{}, switches.ErrUnsupported
	}
	var routes []managementRoute
	if err := s.get(ctx, "multiRouteConfigEntry", &routes); err != nil {
		return switches.Result{}, err
	}
	var dns managementDNS
	if err := s.get(ctx, "dnsGlobal", &dns); err != nil {
		return switches.Result{}, err
	}
	before, err := iface.configuration(routes, dns)
	if err != nil {
		return switches.Result{}, err
	}
	// A caller can repeat the configured gateway as part of a static intent.
	// A gateway change would require a separate native route operation.
	if intent.Gateway != nil && *intent.Gateway != before.Configured.Gateway {
		return switches.Result{}, switches.ErrUnsupported
	}
	current := netip.MustParsePrefix(before.Configured.Address)
	proposed := netip.MustParsePrefix(*intent.Address)
	if current.Masked() != proposed.Masked() {
		return switches.Result{}, switches.ErrUnsupported
	}
	after, err := switches.PlanManagementAddress(intent, before)
	if err != nil {
		return switches.Result{}, err
	}
	if current == proposed {
		return switches.Result{Before: before, After: before}, nil
	}
	destination := proposed.Addr()
	if first := destination.As4()[0]; first == 0 || first > 223 {
		return switches.Result{}, fmt.Errorf("%w: address rejected by the TRENDnet IPv4 form", switches.ErrInvalidRequest)
	}
	if decodeIPv4HexAddress(dns.IPv4) == destination {
		return switches.Result{}, fmt.Errorf("%w: IPv4 address is configured as a TRENDnet DNS server", switches.ErrConflict)
	}
	for _, route := range routes {
		if route.NextHop == destination.String() {
			return switches.Result{}, fmt.Errorf("%w: IPv4 address is configured as a TRENDnet route next hop", switches.ErrConflict)
		}
	}
	expectedAddresses, err := tables.addressesAfterMove(iface.index, source, destination)
	if err != nil {
		return switches.Result{}, err
	}
	if apply {
		// The session holds the source-address lock. Reserve the destination
		// too so a second local writer cannot start after the address moves.
		lock, err := writeLock(destination)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	index := strconv.Itoa(int(iface.index))
	newIP := destination.String()
	if err := s.action(ctx, "CheckIPv4", map[string]string{
		"Index": index, "IPv4": newIP, "Mask": iface.mask,
	}, true); err != nil {
		if errors.Is(err, errRPCRejected) {
			err = fmt.Errorf("%w: TRENDnet rejected the proposed IPv4 address", switches.ErrInvalidRequest)
		}
		return switches.Result{}, err
	}
	if !apply {
		return switches.Result{Changed: true, Before: before, After: after}, nil
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	sendErr := s.action(ctx, "IpAddrModify", map[string]string{
		"multiIfIpIndex": index, "multiIfIpAddrAllocMethod": "1", "multiIfIpAddr": newIP,
		"multiIfIpSubnetMask": iface.mask,
	}, true, 2*time.Second)
	// The old address may no longer belong to this device.
	s.token = ""

	check, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	actual, readErr := s.client.verifyManagementIPv4Move(check, newIP, mac, tables.links, expectedAddresses, routes, dns)
	return switches.FinishManagementIPv4(before, after, actual, sendErr == nil, readErr)
}

func (tables managementInterfaces) addressesAfterMove(index number, source, destination netip.Addr) ([]managementAddress, error) {
	addresses := append([]managementAddress(nil), tables.addresses...)
	seen := make(map[number]bool, len(addresses))
	for i, row := range addresses {
		addr, err := netip.ParseAddr(row.Address)
		if row.Index < 1 || seen[row.Index] || err != nil || !addr.Is4() {
			return nil, fmt.Errorf("%w: malformed TRENDnet IPv4 interface table", switches.ErrConflict)
		}
		seen[row.Index] = true
		if addr == destination || addr == source && row.Index != index {
			return nil, fmt.Errorf("%w: IPv4 address is assigned to another TRENDnet interface", switches.ErrConflict)
		}
		if row.Index == index {
			addresses[i].Address = destination.String()
		}
	}
	return addresses, nil
}

func (c *Client) verifyManagementIPv4Move(ctx context.Context, destination, mac string, links []managementLink,
	addresses []managementAddress, routes []managementRoute, dns managementDNS) (switches.ManagementIPv4, error) {
	var result switches.ManagementIPv4
	newOrigin, err := webmgmt.Origin(webmgmt.WithAddress(c.origin, destination), c.origin.Scheme == "http")
	if err != nil {
		return result, err
	}
	fresh := &Client{origin: newOrigin, http: c.http, username: c.username, password: c.password, profile: &stock}
	s, err := fresh.reconnectManagementIPv4(ctx)
	if err != nil {
		return result, err
	}
	defer s.close()
	if _, err := s.identify(ctx); err != nil {
		if errors.Is(err, ErrUnsupportedProfile) {
			err = fmt.Errorf("%w: TRENDnet IPv4 readback reached a different profile", switches.ErrConflict)
		}
		return result, err
	}
	if !s.dualBoot {
		return result, fmt.Errorf("%w: TRENDnet IPv4 readback reached a different profile", switches.ErrConflict)
	}
	gotMAC, err := s.systemBaseMAC(ctx)
	if err != nil {
		return result, err
	}
	if gotMAC != mac {
		return result, fmt.Errorf("%w: TRENDnet IPv4 readback could not identify the same device", switches.ErrConflict)
	}
	var tables managementInterfaces
	if err := s.get(ctx, "multiIfMainEntry", &tables.links); err != nil {
		return result, err
	}
	if !sameManagementRows(configuredManagementLinks(links), configuredManagementLinks(tables.links)) {
		return result, fmt.Errorf("%w: TRENDnet VLAN interface rows changed unexpectedly", switches.ErrConflict)
	}
	if err := s.get(ctx, "multiIfIpEntry", &tables.addresses); err != nil {
		return result, err
	}
	if !sameManagementRows(addresses, tables.addresses) {
		return result, fmt.Errorf("%w: TRENDnet IPv4 address rows changed unexpectedly", switches.ErrConflict)
	}
	var gotRoutes []managementRoute
	if err := s.get(ctx, "multiRouteConfigEntry", &gotRoutes); err != nil {
		return result, err
	}
	if !sameManagementRows(routes, gotRoutes) {
		return result, fmt.Errorf("%w: TRENDnet configured routes changed", switches.ErrConflict)
	}
	var gotDNS managementDNS
	if err := s.get(ctx, "dnsGlobal", &gotDNS); err != nil {
		return result, err
	}
	if gotDNS != dns {
		return result, fmt.Errorf("%w: TRENDnet DNS configuration changed", switches.ErrConflict)
	}
	iface, err := tables.selectInterface(netip.MustParseAddr(destination), true)
	if err != nil {
		return result, fmt.Errorf("%w: could not identify TRENDnet management interface after apply", switches.ErrConflict)
	}
	return iface.configuration(gotRoutes, gotDNS)
}

func configuredManagementLinks(links []managementLink) []managementLink {
	configured := slices.Clone(links)
	for i := range configured {
		configured[i].OperStatus = 0
	}
	return configured
}

func sameManagementRows[T comparable](before, after []T) bool {
	if len(before) != len(after) {
		return false
	}
	counts := make(map[T]int, len(before))
	for _, row := range before {
		counts[row]++
	}
	for _, row := range after {
		counts[row]--
		if counts[row] < 0 {
			return false
		}
	}
	return true
}

func (c *Client) reconnectManagementIPv4(ctx context.Context) (*session, error) {
	retry := time.NewTicker(500 * time.Millisecond)
	defer retry.Stop()
	for {
		key, err := c.loginKey(ctx)
		var status requestStatus
		if err == nil {
			session, loginErr := c.loginWithKey(ctx, key)
			if !errors.As(loginErr, &status) || status.code != http.StatusServiceUnavailable {
				return session, loginErr
			}
		} else {
			if errors.Is(err, errLoginKey) || errors.As(err, &status) && status.absentLoginSurface() {
				return nil, fmt.Errorf("%w: TRENDnet IPv4 readback reached a different login surface", switches.ErrConflict)
			}
			if !errors.Is(err, errRequestTransport) && status.code != http.StatusServiceUnavailable {
				return nil, err
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-retry.C:
		}
	}
}
