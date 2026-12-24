// Command wifictl manages wireless resources on one standalone access point.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/cavanaug/switchctl/internal/debuglog"
	"github.com/cavanaug/switchctl/internal/drivers/wireless/omada"
	"github.com/cavanaug/switchctl/internal/drivers/wireless/openwrt"
	"github.com/cavanaug/switchctl/internal/version"
	"github.com/cavanaug/switchctl/internal/wificli"
	"github.com/cavanaug/switchctl/internal/wireless"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	cli := wificli.CLI{Version: version.Current(), Connect: connectAP}
	status := cli.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	cancel()
	os.Exit(status)
}

func connectAP(ctx context.Context, target wificli.Target) (wireless.Backend, error) {
	logger := debuglog.FromContext(ctx)
	if target.Replay != "" {
		backend, err := omada.OpenReplay(target.Replay)
		if logger.Enabled(1) && err == nil {
			logger.Printf(1, "replay driver=%q%s outcome=ok", "Omada replay", apDebugIdentity(ctx, backend).LogFields())
		}
		return backend, err
	}
	device, err := openwrt.Open(ctx, target.Host, target.Username, target.VerifiedOnly)
	if logger.Enabled(1) {
		var id debuglog.DeviceIdentity
		if err == nil {
			id = apDebugIdentity(ctx, device)
		}
		debuglog.SSHQualification(ctx, target.Host, "OpenWrt wireless", id, err)
	}
	if err != nil {
		return nil, err
	}
	return device, nil
}

func apDebugIdentity(ctx context.Context, backend wireless.Backend) debuglog.DeviceIdentity {
	id, err := backend.Device(ctx) // The built-in backends return cached identity.
	if err != nil {
		return debuglog.DeviceIdentity{}
	}
	return debuglog.DeviceIdentity{Vendor: id.Vendor, Model: id.Model, Board: id.Board, Firmware: id.Firmware}
}
