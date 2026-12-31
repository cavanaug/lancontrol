package trendnetrest

import (
	"bytes"
	"context"
	"errors"
	"path"
	"regexp"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

var backupPath = regexp.MustCompile(`^/?backup/[A-Za-z0-9][A-Za-z0-9_.-]*\.cfg$`)

func (d *device) NativeBackup(ctx context.Context) ([]byte, error) {
	if d.profile.draft || !d.writeUI {
		return nil, switches.ErrUnsupported
	}
	var reply struct {
		Config struct {
			URL  string `json:"backupURL"`
			Name string `json:"fileName"`
		} `json:"configBackup"`
	}
	if err := d.get(ctx, "/api/system/config/backup", &reply); err != nil {
		return nil, err
	}
	download := reply.Config.URL
	if !backupPath.MatchString(download) || path.Base(download) != reply.Config.Name {
		return nil, errors.New("TRENDnet returned an unqualified backup download")
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.token == "" {
		return nil, errors.New("TRENDnet session is closed")
	}
	data, err := d.request(ctx, "GET", "/"+strings.TrimPrefix(download, "/"), d.token, nil, maxBody)
	if err != nil {
		return nil, err
	}
	// The qualified UI serves binary .cfg data as text/plain. Error pages
	// from this endpoint are text, even when served with HTTP 200.
	if bytes.IndexByte(data, 0) < 0 {
		return nil, errors.New("TRENDnet backup download did not return native binary data")
	}
	return data, nil
}
