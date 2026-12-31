package lancli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	wiredOpenWrt "github.com/cavanaug/lancontrol/internal/drivers/switching/openwrt"
	"github.com/cavanaug/lancontrol/internal/drivers/wireless/arubainstant"
	"github.com/cavanaug/lancontrol/internal/drivers/wireless/omada"
	wirelessOpenWrt "github.com/cavanaug/lancontrol/internal/drivers/wireless/openwrt"
	"github.com/cavanaug/lancontrol/internal/inventory"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switchcli"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
	"github.com/cavanaug/lancontrol/internal/wificli"
)

type device struct {
	Wired          *switchcli.LanConsole
	Wireless       *wificli.LanConsole
	arubaReconnect *arubainstant.AP
}

func (d *device) Close() {
	if d.Wired != nil {
		d.Wired.Close()
	}
	if d.Wireless != nil {
		d.Wireless.Close()
	}
}

func openDevice(ctx context.Context, target target, in *os.File, out, stderr io.Writer, editor *shellio.Editor) (*device, error) {
	if target.Replay != "" {
		if target.Host != "" || target.Username != "" || target.AllowHTTP {
			return nil, errors.New("wireless replay requires only a local replay directory")
		}
		backend, err := omada.OpenReplay(target.Replay)
		if err != nil {
			return nil, err
		}
		console, err := wificli.NewLanConsole(ctx, backend, wificli.Target{Replay: target.Replay, VerifiedOnly: target.VerifiedOnly}, in, out, stderr, editor)
		if err != nil {
			backend.Close()
			return nil, err
		}
		return &device{Wireless: console}, nil
	}

	resolved, err := inventory.Resolve(target.Host)
	if err != nil {
		return nil, err
	}
	if arubaHint(resolved) {
		backend, err := openArubaWithReconnect(ctx, resolved, target.Username, target.VerifiedOnly, target.reconnectAruba)
		if err != nil {
			return nil, err
		}
		console, err := wificli.NewLanConsole(ctx, backend, wificli.Target{Host: resolved.Host, VerifiedOnly: target.VerifiedOnly}, in, out, stderr, editor)
		if err != nil {
			backend.Close()
			return nil, err
		}
		device := &device{Wireless: console}
		if target.reconnectAruba {
			device.arubaReconnect = backend
		}
		if wired := backend.WiredConnection(); wired != nil {
			device.Wired = switchcli.NewLanConsole(wired, resolved.Host, in, out, editor)
		}
		return device, nil
	}

	wired, sshTarget, sshUser, err := switchcli.DiscoverLanConsole(ctx, target.Host, target.Username, target.AllowHTTP, target.VerifiedOnly, in, out, editor)
	if err != nil {
		return nil, err
	}
	if wired != nil {
		return &device{Wired: wired}, nil
	}
	return openOpenWrt(ctx, sshTarget, sshUser, target.VerifiedOnly, in, out, stderr, editor)
}

func openOpenWrt(ctx context.Context, host, username string, verifiedOnly bool, in *os.File, out, stderr io.Writer, editor *shellio.Editor) (_ *device, err error) {
	if verifiedOnly {
		ctx = webmgmt.WithVerifiedOnly(ctx)
	}
	session, user, bridge, err := wiredOpenWrt.Dial(ctx, host, username)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			session.Close()
		}
	}()
	// Both driver probes run on the same authenticated shell. Only explicit
	// post-authentication capability misses may leave a partial connection.
	wired, err := wiredOpenWrt.QualifySession(ctx, session, user, bridge)
	if err != nil && !errors.Is(err, wiredOpenWrt.ErrNoDSA) {
		return nil, err
	}
	wireless, err := wirelessOpenWrt.QualifySession(ctx, session, verifiedOnly)
	if err != nil && !errors.Is(err, wirelessOpenWrt.ErrNoWireless) {
		return nil, err
	}
	if wired == nil && wireless == nil {
		return nil, fmt.Errorf("%w: OpenWrt endpoint has neither a qualifying DSA bridge nor wireless radios", switches.ErrUnsupported)
	}
	connected := &device{}
	if wired != nil {
		connected.Wired = switchcli.NewLanConsole(wired, host, in, out, editor)
	}
	if wireless != nil {
		connected.Wireless, err = wificli.NewLanConsole(ctx, wireless, wificli.Target{Host: host, VerifiedOnly: verifiedOnly}, in, out, stderr, editor)
		if err != nil {
			return nil, err
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !session.IsOpen() {
		return nil, errors.New("OpenWrt SSH session closed during capability qualification")
	}
	return connected, nil
}
