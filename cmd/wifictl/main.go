// Command wifictl manages wireless resources on one standalone access point.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/cavanaug/switchctl/internal/drivers/wireless/omada"
	"github.com/cavanaug/switchctl/internal/drivers/wireless/openwrt"
	"github.com/cavanaug/switchctl/internal/version"
	"github.com/cavanaug/switchctl/internal/wificli"
	"github.com/cavanaug/switchctl/internal/wireless"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	cli := wificli.CLI{Version: version.Current(), Connect: func(ctx context.Context, target wificli.Target) (wireless.Backend, error) {
		if target.Replay != "" {
			return omada.OpenReplay(target.Replay)
		}
		return openwrt.Open(ctx, target.Host, target.Username)
	}}
	status := cli.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	cancel()
	os.Exit(status)
}
