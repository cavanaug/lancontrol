package tplink

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	backupPagePath     = "/ConfigRpm.htm"
	backupDownloadPath = "/config_back.cgi"
	maxBackupBytes     = 1 << 20
	minBackupBytes     = 48
	backupModelOffset  = 23
	backupSecondMagic  = 44
)

var (
	backupMagic = []byte{0x23, 0x89, 0x23, 0x89}
	backupModel = []byte("TL-SG108E\x00")
)

// NativeBackup downloads and validates the switch's native binary configuration
// backup from /config_back.cgi?btnBackup=Backup+Config without modifying,
// saving, or rebooting switch state.
//
// The stock ConfigRpm.htm page describes this download as the switch's current
// configuration and suggests saving before backup. Because this build has a
// separate Save form and does not prove whether config_back.cgi reflects
// unsaved running state or saved flash, StartupConfigRead and StartupSave
// remain separate and unbound.
func (d *device) NativeBackup(ctx context.Context) ([]byte, error) {
	mac, err := d.readIdentity(ctx)
	if err != nil {
		return nil, err
	}
	if d.mac != "" && mac != d.mac {
		return nil, fmt.Errorf("%w: TP-Link identity changed before configuration backup", switches.ErrConflict)
	}

	target := *d.origin
	target.Path = backupDownloadPath
	target.RawQuery = url.Values{"btnBackup": {"Backup Config"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, errors.New("could not create TP-Link backup download request")
	}
	req.Header.Set("Referer", d.origin.String()+backupPagePath)
	req.Header.Set("Cache-Control", "no-cache")

	resp, err := webmgmt.Do(webmgmt.SingleAttempt(d.client), req, "Download configuration")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("TP-Link backup download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, responseStatus{path: backupDownloadPath, code: resp.StatusCode}
	}

	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/octet-stream") {
		return nil, errors.New("TP-Link backup download did not return a binary configuration file")
	}
	disp, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	if err != nil || !strings.EqualFold(disp, "attachment") || params["filename"] != "config.cfg" {
		return nil, errors.New("TP-Link backup download did not advertise config.cfg attachment")
	}
	if resp.ContentLength == 0 || resp.ContentLength > maxBackupBytes {
		return nil, errors.New("TP-Link backup download advertised an invalid size")
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBackupBytes+1))
	if err != nil {
		clear(data)
		return nil, errors.New("TP-Link backup download was incomplete")
	}
	if len(data) > maxBackupBytes {
		clear(data)
		return nil, errors.New("TP-Link backup download exceeded maximum size")
	}
	if resp.ContentLength > 0 && int64(len(data)) != resp.ContentLength {
		clear(data)
		return nil, errors.New("TP-Link backup download was truncated")
	}
	if err := validateBackup(data); err != nil {
		clear(data)
		return nil, err
	}
	return data, nil
}

func validateBackup(data []byte) error {
	if len(data) < minBackupBytes {
		return errors.New("TP-Link backup file is too short")
	}
	lower := bytes.ToLower(data[:min(len(data), 512)])
	if bytes.Contains(lower, []byte("<!doctype")) ||
		bytes.Contains(lower, []byte("<html")) ||
		bytes.Contains(lower, []byte("<script")) ||
		loginForm.Match(data) ||
		loginSuccess.Match(data) {
		return errors.New("TP-Link returned an HTML or login page instead of a configuration backup")
	}
	if !bytes.Equal(data[:len(backupMagic)], backupMagic) {
		return errors.New("TP-Link backup file header magic does not match TL-SG108E v4")
	}
	if !bytes.Equal(data[backupModelOffset:backupModelOffset+len(backupModel)], backupModel) {
		return errors.New("TP-Link backup file model header does not match TL-SG108E")
	}
	if !bytes.Equal(data[backupSecondMagic:backupSecondMagic+len(backupMagic)], backupMagic) {
		return errors.New("TP-Link backup file section marker does not match TL-SG108E v4")
	}
	return nil
}
