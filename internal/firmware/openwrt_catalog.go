package firmware

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const openWrtDownloads = "https://downloads.openwrt.org"

type firmwareCatalog struct{ client *http.Client }

// OpenWrtReleaseSource is board metadata obtained from an authenticated device.
// The catalog lookup uses the target to fetch public metadata and compares the
// board identifier locally.
type OpenWrtReleaseSource struct {
	Board, Target string
	Running       ImageBuild
}

type ImageBuild struct {
	Version, Revision, Kernel string
	BuiltAt                   time.Time
}

type OpenWrtReleaseInventory struct {
	Running, Latest, NewerSeries ImageBuild
	SingleImage                  bool
}

type OpenWrtReleaseReader interface {
	OpenWrtReleases(context.Context) (OpenWrtReleaseInventory, error)
}

func DecodeOpenWrtReleaseSource(board string) OpenWrtReleaseSource {
	var info struct {
		Board   string `json:"board_name"`
		Kernel  string `json:"kernel"`
		Release struct {
			Target    string          `json:"target"`
			Version   string          `json:"version"`
			Revision  string          `json:"revision"`
			BuildDate json.RawMessage `json:"builddate"`
		} `json:"release"`
	}
	if json.Unmarshal([]byte(board), &info) != nil {
		return OpenWrtReleaseSource{}
	}
	source := OpenWrtReleaseSource{
		Board: info.Board, Target: info.Release.Target,
		Running: ImageBuild{Version: info.Release.Version, Revision: info.Release.Revision, Kernel: info.Kernel},
	}
	if seconds, err := strconv.ParseInt(strings.Trim(string(info.Release.BuildDate), `"`), 10, 64); err == nil && seconds > 0 {
		source.Running.BuiltAt = time.Unix(seconds, 0).UTC()
	}
	return source
}

func (source OpenWrtReleaseSource) OpenWrtReleases(ctx context.Context) (OpenWrtReleaseInventory, error) {
	latest, newer, err := publicFirmwareCatalog.available(ctx, source.Running.Version, source.Target, source.Board)
	return OpenWrtReleaseInventory{
		Running:     source.Running,
		Latest:      latest,
		NewerSeries: newer,
		SingleImage: source.Board == GLMT6000Board,
	}, err
}

var publicFirmwareCatalog = firmwareCatalog{client: &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}}

var (
	openWrtTarget   = regexp.MustCompile(`^[a-zA-Z0-9_-]+/[a-zA-Z0-9_-]+$`)
	openWrtRevision = regexp.MustCompile(`^r[0-9]+-[a-f0-9]+$`)
)

type catalogRelease struct {
	version string
	parts   []uint64
}

func (c firmwareCatalog) available(ctx context.Context, running, target, board string) (latest, newer ImageBuild, err error) {
	current := OpenWrtReleaseParts(running)
	if !openWrtTarget.MatchString(target) || board == "" || current == nil {
		return latest, newer, errors.New("OpenWrt release catalog requires a stable release and a valid board target")
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var listing struct {
		Versions []string `json:"versions_list"`
	}
	found, err := c.get(ctx, "/.versions.json", &listing)
	if err != nil {
		return latest, newer, err
	}
	if !found || !slices.ContainsFunc(listing.Versions, func(version string) bool {
		return OpenWrtReleaseParts(version) != nil
	}) {
		return latest, newer, errors.New("OpenWrt release catalog did not report any stable releases")
	}
	var sameSeries, newerSeries []catalogRelease
	for _, version := range listing.Versions {
		parts := OpenWrtReleaseParts(version)
		if parts == nil || slices.Compare(parts, current) <= 0 {
			continue
		}
		release := catalogRelease{version, parts}
		if slices.Equal(parts[:2], current[:2]) {
			sameSeries = append(sameSeries, release)
		} else {
			newerSeries = append(newerSeries, release)
		}
	}
	latest, err = c.latestSupported(ctx, sameSeries, target, board)
	if err == nil {
		newer, err = c.latestSupported(ctx, newerSeries, target, board)
	}
	return latest, newer, err
}

func (c firmwareCatalog) latestSupported(ctx context.Context, releases []catalogRelease, target, board string) (ImageBuild, error) {
	slices.SortFunc(releases, func(a, b catalogRelease) int { return slices.Compare(b.parts, a.parts) })
	for i, release := range releases {
		if i > 0 && release.version == releases[i-1].version {
			continue
		}
		var metadata struct {
			Version  string `json:"version_number"`
			Revision string `json:"version_code"`
			Target   string `json:"target"`
			Kernel   struct {
				Version string `json:"version"`
			} `json:"linux_kernel"`
			Profiles map[string]struct {
				SupportedDevices []string `json:"supported_devices"`
			} `json:"profiles"`
		}
		found, err := c.get(ctx, "/releases/"+release.version+"/targets/"+target+"/profiles.json", &metadata)
		if err != nil {
			return ImageBuild{}, err
		}
		if !found {
			continue
		}
		if metadata.Target != target || metadata.Version != release.version || metadata.Profiles == nil {
			return ImageBuild{}, errors.New("OpenWrt release catalog returned mismatched profile metadata")
		}
		for profile, info := range metadata.Profiles {
			if profile == board || slices.Contains(info.SupportedDevices, board) {
				build := ImageBuild{Version: metadata.Version, Kernel: metadata.Kernel.Version}
				if openWrtRevision.MatchString(metadata.Revision) {
					build.Revision = metadata.Revision
				}
				return build, nil
			}
		}
	}
	return ImageBuild{}, nil
}

func (c firmwareCatalog) get(ctx context.Context, path string, data any) (bool, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, openWrtDownloads+path, nil)
	if err != nil {
		return false, err
	}
	response, err := c.client.Do(request)
	if err != nil {
		return false, fmt.Errorf("query the OpenWrt release catalog: %w", err)
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusNotFound:
		return false, nil
	case http.StatusOK:
	default:
		return false, fmt.Errorf("OpenWrt release catalog returned HTTP %d", response.StatusCode)
	}
	const maxMetadata = 2 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, maxMetadata+1))
	if err != nil || len(body) > maxMetadata || json.Unmarshal(body, data) != nil {
		return false, errors.New("OpenWrt release catalog returned unreadable or invalid metadata")
	}
	return true, nil
}
