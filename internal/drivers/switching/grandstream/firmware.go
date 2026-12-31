package grandstream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	gwnxMagic      = "GWNX"
	gwnxHeaderSize = 256
	gwnxFamilyID   = 6
	maxGWNImage    = 16 << 20
)

var gwnVersionPattern = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+){2,3}$`)

type gwnImageHeader struct {
	version     string
	headerSize  uint32
	payloadSize uint32
	payloadCRC  uint32
	familyID    uint32
}

func parseGWNImage(raw []byte) (gwnImageHeader, error) {
	if len(raw) < gwnxHeaderSize || len(raw) > maxGWNImage {
		return gwnImageHeader{}, fmt.Errorf("%w: Grandstream firmware image size %d is out of range", switches.ErrInvalidRequest, len(raw))
	}
	if string(raw[:4]) != gwnxMagic {
		return gwnImageHeader{}, fmt.Errorf("%w: firmware image is missing GWNX header", switches.ErrInvalidRequest)
	}
	version := strings.TrimSpace(cString(raw[20:36]))
	if !gwnVersionPattern.MatchString(version) {
		return gwnImageHeader{}, fmt.Errorf("%w: Grandstream firmware image version %q is invalid", switches.ErrInvalidRequest, version)
	}
	hdrSize := binary.LittleEndian.Uint32(raw[36:40])
	paySize := binary.LittleEndian.Uint32(raw[40:44])
	payCRC := binary.LittleEndian.Uint32(raw[44:48])
	famID := binary.LittleEndian.Uint32(raw[56:60])
	if hdrSize != gwnxHeaderSize || int(hdrSize)+int(paySize) != len(raw) {
		return gwnImageHeader{}, fmt.Errorf("%w: Grandstream firmware image length does not match header", switches.ErrInvalidRequest)
	}
	if famID != gwnxFamilyID {
		return gwnImageHeader{}, fmt.Errorf("%w: firmware image family %d does not match GWN772x", switches.ErrInvalidRequest, famID)
	}
	if got := crc32.ChecksumIEEE(raw[hdrSize:]); got != payCRC {
		return gwnImageHeader{}, fmt.Errorf("%w: Grandstream firmware payload CRC32 mismatch", switches.ErrInvalidRequest)
	}
	return gwnImageHeader{
		version:     version,
		headerSize:  hdrSize,
		payloadSize: paySize,
		payloadCRC:  payCRC,
		familyID:    famID,
	}, nil
}

func readAndValidateImage(r io.ReadSeeker) ([]byte, gwnImageHeader, string, error) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, gwnImageHeader{}, "", err
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxGWNImage+1))
	if err != nil {
		return nil, gwnImageHeader{}, "", err
	}
	hdr, err := parseGWNImage(raw)
	if err != nil {
		return nil, gwnImageHeader{}, "", err
	}
	sum := sha256.Sum256(raw)
	return raw, hdr, hex.EncodeToString(sum[:]), nil
}

func (d *device) checkFirmwareUpgradeAvailable(ctx context.Context) error {
	var reply struct {
		FWState *int `json:"fwState"`
	}
	if err := d.getJSON(ctx, "fwupgrade_request", nil, &reply); err != nil {
		return err
	}
	if reply.FWState == nil {
		return errors.New("Grandstream firmware availability probe returned no state")
	}
	if *reply.FWState != 0 {
		return fmt.Errorf("%w: Grandstream firmware subsystem is busy (fwState %d)", switches.ErrConflict, *reply.FWState)
	}
	return nil
}

func (d *device) PrepareFirmware(ctx context.Context, source string, keepSettings bool, image io.ReadWriteSeeker) (*switches.FirmwareUpgradePlan, error) {
	if d.mac == "" {
		return nil, switches.ErrUnsupported
	}
	if source != switches.FirmwareFile {
		return nil, fmt.Errorf("%w: Grandstream firmware upgrade requires a local firmware file", switches.ErrUnsupported)
	}
	if !keepSettings {
		return nil, fmt.Errorf("%w: Grandstream firmware upgrade preserves configuration; reset-settings is unsupported", switches.ErrUnsupported)
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return nil, err
	}
	raw, hdr, digest, err := readAndValidateImage(image)
	if err != nil {
		return nil, err
	}
	if hdr.version == d.profile.firmware {
		return nil, nil
	}
	return &switches.FirmwareUpgradePlan{
		Source:       source,
		Activation:   switches.FirmwareFlashAndReboot,
		Model:        d.profile.model,
		Hardware:     d.profile.hardware,
		DeviceID:     d.mac,
		CurrentBuild: d.profile.firmware,
		TargetBuild:  hdr.version,
		SHA256:       digest,
		ImageBytes:   int64(len(raw)),
		KeepSettings: true,
	}, nil
}

func (d *device) DeployFirmware(ctx context.Context, plan switches.FirmwareUpgradePlan, image io.ReadSeeker, saveBackup func([]byte) error) error {
	if d.mac == "" {
		return switches.ErrUnsupported
	}
	if plan.Source != switches.FirmwareFile || plan.Activation != switches.FirmwareFlashAndReboot ||
		plan.Bank != "" || !plan.KeepSettings || !gwnVersionPattern.MatchString(plan.TargetBuild) {
		return switches.ErrInvalidRequest
	}
	raw, hdr, digest, err := readAndValidateImage(image)
	if err != nil {
		return err
	}
	if int64(len(raw)) != plan.ImageBytes || digest != plan.SHA256 || hdr.version != plan.TargetBuild {
		return fmt.Errorf("%w: prepared Grandstream firmware image differs from manifest", switches.ErrConflict)
	}

	lock, err := lockDevice("apply", d.mac)
	if err != nil {
		return err
	}
	defer lock.Close()

	if err := d.checkWriteIdentity(ctx); err != nil {
		return err
	}
	if d.profile.model != plan.Model || d.profile.hardware != plan.Hardware ||
		d.profile.firmware != plan.CurrentBuild || d.mac != plan.DeviceID {
		return fmt.Errorf("%w: connected Grandstream switch differs from prepared firmware plan", switches.ErrConflict)
	}
	// Capture and persist an off-device native backup before locking flash for upload.
	if err := d.waitFlashReady(ctx); err != nil {
		return err
	}
	backup, err := d.NativeBackup(ctx)
	if err != nil {
		return fmt.Errorf("backup Grandstream configuration before upgrade: %w", err)
	}
	if saveBackup != nil {
		if err := saveBackup(backup); err != nil {
			return err
		}
	}

	if err := d.checkFirmwareUpgradeAvailable(ctx); err != nil {
		return err
	}
	installed := false
	defer func() {
		if !installed && d.authenticated && d.token != "" {
			cancelCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = d.postJSON(cancelCtx, "fwupgrade_install", map[string]int{"reqFlag": 0, "saveCfg": 0}, nil, true)
		}
	}()

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.uploadFirmwareImage(ctx, raw); err != nil {
		return err
	}

	var verify struct {
		FWStatus *int `json:"fwStatus"`
	}
	if err := d.getJSON(ctx, "fwupgrade_verify", nil, &verify); err != nil || verify.FWStatus == nil {
		return fmt.Errorf("Grandstream firmware verification failed: %w", err)
	}
	if *verify.FWStatus != 0 {
		switch *verify.FWStatus {
		case 3:
			return fmt.Errorf("%w: Grandstream reported the uploaded image is the same version", switches.ErrConflict)
		case 2:
			return fmt.Errorf("%w: Grandstream rejected firmware image authentication", switches.ErrConflict)
		case 4:
			return fmt.Errorf("%w: Grandstream rejected firmware image checksum", switches.ErrConflict)
		default:
			return fmt.Errorf("%w: Grandstream rejected uploaded firmware image (fwStatus %d)", switches.ErrConflict, *verify.FWStatus)
		}
	}

	// Commit flash and reboot. Do not replay if the switch drops the connection.
	installed = true
	sendErr := d.postJSON(ctx, "fwupgrade_install", map[string]int{"reqFlag": 1, "saveCfg": 1}, nil, true)
	d.authenticated = false
	d.token = ""
	if sendErr != nil {
		return fmt.Errorf("%w: Grandstream firmware install submission did not confirm completion: %v", switches.ErrApplyUncertain, sendErr)
	}
	return nil
}

func (d *device) uploadFirmwareImage(ctx context.Context, raw []byte) error {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "gwn772xfw.bin")
	if err != nil {
		return err
	}
	if _, err := part.Write(raw); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}

	target := *d.origin
	target.Path = setCGIPath
	target.RawQuery = url.Values{"cmd": {"fwupgrade_upload"}}.Encode()
	uploadCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(uploadCtx, http.MethodPost, target.String(), &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if d.token != "" {
		req.Header.Set("Authorization", d.token)
	}
	client := webmgmt.SingleAttempt(d.client)
	client.Timeout = 90 * time.Second
	resp, err := webmgmt.Do(client, req, "Upload firmware")
	if err != nil {
		return fmt.Errorf("upload Grandstream firmware image: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return httpStatusError{cmd: "fwupgrade_upload", code: resp.StatusCode}
	}
	respRaw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(respRaw) > maxBody {
		return errors.New("read complete Grandstream fwupgrade_upload response")
	}
	if len(bytes.TrimSpace(respRaw)) == 0 {
		return nil
	}
	return decodeEnvelope("fwupgrade_upload", respRaw, nil)
}
