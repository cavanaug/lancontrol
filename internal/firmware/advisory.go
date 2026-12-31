package firmware

import (
	"context"
	"fmt"
	"io"

	"github.com/cavanaug/lancontrol/internal/display"
)

type warningOutputKey struct{}

// WithWarningOutput sends non-fatal firmware advisories to a diagnostic stream.
func WithWarningOutput(ctx context.Context, out io.Writer) context.Context {
	if out == nil {
		return ctx
	}
	return context.WithValue(ctx, warningOutputKey{}, out)
}

// WarnOpenWrt compares the reported release when no compatible profile matches.
func WarnOpenWrt(ctx context.Context, running string) {
	out, _ := ctx.Value(warningOutputKey{}).(io.Writer)
	latestOpenWrtRelease := deviceCatalog.openWrtRelease
	if out == nil || running == latestOpenWrtRelease {
		return
	}
	if older("OpenWrt", running, latestOpenWrtRelease) {
		fmt.Fprintf(out, "Warning: OpenWrt %s may be incompatible; upgrade to OpenWrt %s, the latest stable release tracked by this build.\n",
			display.Value(running), latestOpenWrtRelease)
		return
	}
	fmt.Fprintf(out, "Warning: OpenWrt release %s may be incompatible; this build tracks OpenWrt %s as the latest stable release. Check the OpenWrt release index for your device.\n",
		display.Value(running), latestOpenWrtRelease)
}
