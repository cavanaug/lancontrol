package shellio

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/cavanaug/lancontrol/internal/firmware"
)

func ShowOpenWrtReleases(out io.Writer, inventory firmware.OpenWrtReleaseInventory) error {
	status := "No newer release in this series"
	if inventory.Latest.Version != "" {
		status = "Release available"
	}
	return ShowOpenWrtImages(out, inventory, status)
}

func ShowOpenWrtImages(out io.Writer, inventory firmware.OpenWrtReleaseInventory, latestStatus string) error {
	table := NewTable(out, "Image", "Firmware version", "Revision", "Kernel version", "Build date", "Status")
	row := func(name string, build firmware.ImageBuild, status string) {
		date := ""
		if !build.BuiltAt.IsZero() {
			date = build.BuiltAt.UTC().Format(time.DateOnly)
		}
		table.Row(name, build.Version, build.Revision, build.Kernel, date, status)
	}
	running, latest := "", ""
	if inventory.SingleImage {
		running, latest = "image:", "image-latest:"
	}
	row(running, inventory.Running, "Running")
	row(latest, inventory.Latest, latestStatus)
	if inventory.NewerSeries.Version != "" {
		row("", inventory.NewerSeries, "Newer series (separate upgrade)")
	}
	return table.Flush()
}

// ShowOpenWrtReleaseNotice is best-effort presentation after a successful
// connect. It reports whether a notice was printed.
func ShowOpenWrtReleaseNotice(ctx context.Context, out io.Writer, device any) bool {
	reader, ok := device.(firmware.OpenWrtReleaseReader)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return printOpenWrtReleaseNotice(out, lookupOpenWrtReleaseNotice(ctx, reader))
}

func lookupOpenWrtReleaseNotice(ctx context.Context, reader firmware.OpenWrtReleaseReader) firmware.OpenWrtReleaseInventory {
	releases, err := reader.OpenWrtReleases(ctx)
	if err != nil || ctx.Err() != nil {
		return firmware.OpenWrtReleaseInventory{}
	}
	return releases
}

func printOpenWrtReleaseNotice(out io.Writer, releases firmware.OpenWrtReleaseInventory) bool {
	if releases.Latest.Version == "" && releases.NewerSeries.Version == "" {
		return false
	}
	if _, err := fmt.Fprintln(out, "New OpenWrt firmware release available:"); err != nil {
		return false
	}
	return ShowOpenWrtReleases(out, releases) == nil
}

// OpenWrtReleaseNotice checks the catalog without delaying a terminal prompt.
// The console renders results between commands so they cannot interrupt editing.
type OpenWrtReleaseNotice struct {
	result <-chan firmware.OpenWrtReleaseInventory
	cancel context.CancelFunc
}

func (n *OpenWrtReleaseNotice) Start(ctx context.Context, device any) {
	n.Cancel()
	reader, ok := device.(firmware.OpenWrtReleaseReader)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	result := make(chan firmware.OpenWrtReleaseInventory, 1)
	n.result, n.cancel = result, cancel
	go func() {
		defer cancel()
		result <- lookupOpenWrtReleaseNotice(ctx, reader)
	}()
}

func (n *OpenWrtReleaseNotice) PrintOnConnect(out io.Writer) bool {
	printed := n.PrintReady(out)
	if n.result != nil {
		fmt.Fprintln(out, "Checking OpenWrt firmware releases in the background. Updates appear at the next prompt after the check completes.")
	}
	return printed
}

func (n *OpenWrtReleaseNotice) PrintReady(out io.Writer) bool {
	select {
	case releases := <-n.result:
		n.Cancel()
		return printOpenWrtReleaseNotice(out, releases)
	default:
		return false
	}
}

func (n *OpenWrtReleaseNotice) Cancel() {
	if n.cancel != nil {
		n.cancel()
		*n = OpenWrtReleaseNotice{}
	}
}
