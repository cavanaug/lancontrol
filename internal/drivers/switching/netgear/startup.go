package netgear

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
)

func (d *device) startupSaveAvailable() bool {
	id := d.Identity()
	return id.Model == "GS308T" && id.Firmware == "1.0.5.12" && id.Boot == "1.0.0.1" &&
		strings.TrimSpace(d.serial) != "" && d.serial != "0"
}

func (d *device) SaveStartup(ctx context.Context) (switches.StartupSaveResult, error) {
	if !d.startupSaveAvailable() {
		return switches.StartupSaveResult{}, switches.ErrUnsupported
	}
	token, unlock, err := d.beginConfigurationSession(ctx, true)
	if err != nil {
		return switches.StartupSaveResult{}, err
	}
	defer unlock()
	identity, err := d.readSystemInfo(ctx)
	if err != nil {
		return switches.StartupSaveResult{}, err
	}
	if !d.profile.matches(identity.identity()) || identity.Boot != d.Identity().Boot ||
		identity.Serial != d.serial || identity.baseMAC() == "" {
		return switches.StartupSaveResult{}, fmt.Errorf("%w: could not confirm NETGEAR startup save identity", switches.ErrConflict)
	}
	previous, err := d.readStartupConfig(ctx, token, identity)
	if err != nil {
		return switches.StartupSaveResult{}, fmt.Errorf("%w: cannot qualify NETGEAR startup export: %v", switches.ErrConflict, err)
	}

	var expected *startupVLANConfig
	if previous.vlans != nil {
		expected, err = d.readRunningStartupVLANs(ctx)
	} else if d.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.StartupSaveResult{}, switches.UnqualifiedWriter("Startup save without physical VLAN and PVID readback")
	} else if previous.dhcp {
		err = d.confirmRunningDHCP(ctx)
	} else {
		err = errors.New("no qualified startup VLAN or DHCP scope")
	}
	if err != nil {
		return switches.StartupSaveResult{}, fmt.Errorf("%w: cannot qualify NETGEAR running settings: %v", switches.ErrConflict, err)
	}
	token, err = d.startupFormToken(ctx)
	if err != nil {
		return switches.StartupSaveResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return switches.StartupSaveResult{}, err
	}

	// The stock home_save handler takes no configuration fields and copies
	// the running config to startup storage before replying.
	var ack struct{ Status, MsgType string }
	if err := d.postForm(ctx, "home_save", "empty=1", token, &ack); err != nil || ack.Status != "ok" || ack.MsgType != "save_success" {
		return switches.StartupSaveResult{}, fmt.Errorf("%w: NETGEAR did not acknowledge startup save", switches.ErrApplyUncertain)
	}
	resources, err := d.verifyStartupSave(ctx, identity, expected)
	if err != nil {
		return switches.StartupSaveResult{}, fmt.Errorf("%w: NETGEAR startup verification: %v", switches.ErrApplyUncertain, err)
	}
	return switches.StartupSaveResult{VerifiedResources: resources}, nil
}

func (d *device) startupFormToken(ctx context.Context) (string, error) {
	var home homeInfo
	if err := d.get(ctx, "home_home", &home); err != nil {
		return "", err
	}
	if home.Model != d.Identity().Model || home.Serial != d.serial {
		return "", fmt.Errorf("%w: NETGEAR startup save identity changed", switches.ErrConflict)
	}
	if !validFormToken(home.XSRF) {
		return "", errors.New("NETGEAR did not issue a startup form token")
	}
	return home.XSRF, nil
}

func (d *device) verifyStartupSave(ctx context.Context, identity nativeSystemInfo, expected *startupVLANConfig) ([]string, error) {
	token, err := d.startupFormToken(ctx)
	if err != nil {
		return nil, err
	}
	saved, err := d.readStartupConfig(ctx, token, identity)
	if err != nil {
		return nil, err
	}
	if expected == nil {
		if !saved.dhcp {
			return nil, errors.New("startup did not report the expected DHCP mode")
		}
		if err := d.confirmRunningDHCP(ctx); err != nil {
			return nil, err
		}
		return []string{"management_ipv4_mode"}, nil
	}
	running, err := d.readRunningStartupVLANs(ctx)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(running, expected) || !reflect.DeepEqual(saved.vlans, expected) {
		return nil, errors.New("saved VLAN names, physical membership or PVIDs disagree with running settings")
	}
	return []string{"vlan_names", "physical_vlan_membership", "physical_port_pvids"}, nil
}

func (d *device) confirmRunningDHCP(ctx context.Context) error {
	settings, err := d.ManagementIPv4(ctx)
	if err != nil {
		return err
	}
	if settings.Mode != switches.IPv4DHCP {
		return errors.New("only explicit DHCP mode is qualified for the startup management scope")
	}
	return nil
}

func (d *device) readStartupConfig(ctx context.Context, token string, identity nativeSystemInfo) (startupConfig, error) {
	if !validFormToken(token) {
		return startupConfig{}, errors.New("NETGEAR did not issue a startup export token")
	}
	var reply struct{ Status, Filename string }
	if err := d.postForm(ctx, "file_http_export", "fileType=1", token, &reply); err != nil {
		return startupConfig{}, err
	}
	if reply.Status != "ok" {
		return startupConfig{}, errors.New("NETGEAR rejected the startup text export")
	}
	filename, err := url.Parse(reply.Filename)
	if err != nil || filename.IsAbs() || filename.Host != "" || filename.User != nil ||
		filename.RawPath != "" || filename.RawQuery != "" || filename.ForceQuery || filename.Fragment != "" {
		return startupConfig{}, errors.New("invalid NETGEAR startup export location")
	}
	// Resolve relative paths the same way as the stock HTTP File Export page.
	page := d.origin.ResolveReference(&url.URL{Path: "/html/maintain_export_http.html"})
	endpoint := page.ResolveReference(filename)
	if endpoint.Path != "/tmp/startup-config.cfg" {
		return startupConfig{}, errors.New("unexpected NETGEAR startup export location")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return startupConfig{}, errors.New("could not create NETGEAR startup download request")
	}
	request.Header.Set("Cache-Control", "no-cache")
	response, err := d.client.Do(request)
	if err != nil {
		return startupConfig{}, errors.New("NETGEAR startup download failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return startupConfig{}, errors.New("NETGEAR startup download did not return a configuration")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	defer clear(data)
	if err != nil || len(data) > maxBody {
		return startupConfig{}, errors.New("NETGEAR startup download was incomplete")
	}
	return decodeStartupConfig(data, identity)
}
