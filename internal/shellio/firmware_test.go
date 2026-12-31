package shellio

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/firmware"
)

type testReleaseReader func(context.Context) (firmware.OpenWrtReleaseInventory, error)

func (read testReleaseReader) OpenWrtReleases(ctx context.Context) (firmware.OpenWrtReleaseInventory, error) {
	return read(ctx)
}

func TestOpenWrtReleaseNoticeOnlyShowsAvailableReleases(t *testing.T) {
	for _, tc := range []struct {
		name, latest, newer string
		err                 error
		want                string
	}{
		{name: "current release"},
		{name: "same series", latest: "25.12.7", want: "Release available"},
		{name: "newer series only", newer: "26.06.1", want: "Newer series (separate upgrade)"},
		{name: "lookup failed", latest: "25.12.7", err: errors.New("release service unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			reader := testReleaseReader(func(ctx context.Context) (firmware.OpenWrtReleaseInventory, error) {
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > 3*time.Second {
					t.Fatal("connect notice used an unbounded lookup")
				}
				return firmware.OpenWrtReleaseInventory{
					Running:     firmware.ImageBuild{Version: "25.12.6", Revision: "r33311-981c978eff", Kernel: "6.12.112"},
					Latest:      firmware.ImageBuild{Version: tc.latest},
					NewerSeries: firmware.ImageBuild{Version: tc.newer},
					SingleImage: true,
				}, tc.err
			})
			ShowOpenWrtReleaseNotice(t.Context(), &out, reader)
			if tc.want == "" {
				if out.Len() != 0 {
					t.Fatalf("unexpected notice: %s", &out)
				}
			} else if !strings.Contains(out.String(), "New OpenWrt firmware release available:") ||
				!strings.Contains(out.String(), tc.want) {
				t.Fatalf("notice missing %q: %s", tc.want, &out)
			} else if !strings.Contains(out.String(), "Firmware version") || !strings.Contains(out.String(), "Revision") ||
				!strings.Contains(out.String(), "Kernel version") || !strings.Contains(out.String(), "r33311-981c978eff") ||
				!strings.Contains(out.String(), "6.12.112") || strings.Contains(out.String(), "Source") {
				t.Fatalf("notice did not use the firmware, revision and kernel columns: %s", &out)
			}
		})
	}
}
