package openwrt

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/sshmgmt"
)

type firmwareTransport interface {
	sshmgmt.Commander
	sshmgmt.Streamer
}

type firmwareDevice struct {
	session    firmwareTransport
	invalidate func() // Set when maintenance shares a wired session.
}

// ConnectFirmwareUpgrade qualifies the appliance itself. A managed DSA
// bridge is not required to maintain an AP's firmware.
func ConnectFirmwareUpgrade(ctx context.Context, target, username string) (switches.FirmwareUpgrader, func(), error) {
	host, user, _, port, err := parseTarget(target, username)
	if err != nil {
		return nil, nil, err
	}
	session, err := sshmgmt.DialOpenWrt(ctx, host, user, port)
	if err != nil {
		return nil, nil, err
	}
	return firmwareDevice{session: session}, session.Close, nil
}

type firmwareState struct {
	identity switches.Identity
	boot     string
	mac      string
	release  firmware.OpenWrtReleaseSource
}

var (
	kernelBootID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	openWrtBuild = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+ r[0-9]+-[a-f0-9]+$`)
	firmwareSHA  = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

const firmwareStateCommand = `test "$(id -u)" = 0 && test -x /sbin/sysupgrade &&
command -v fwtool >/dev/null && cat /proc/sys/kernel/random/boot_id &&
printf '%s\n' "$(. /lib/functions/system.sh; get_mac_label)" && ubus call system board`

func (d firmwareDevice) state(ctx context.Context) (firmwareState, error) {
	text, err := d.session.Command(ctx, "Read firmware identity", firmwareStateCommand)
	if err != nil {
		return firmwareState{}, err
	}
	parts := strings.SplitN(text, "\n", 3)
	if len(parts) != 3 || !kernelBootID.MatchString(parts[0]) {
		return firmwareState{}, errors.New("missing OpenWrt kernel boot ID or board identity")
	}
	id, err := decodeIdentity(parts[2])
	if err != nil {
		return firmwareState{}, err
	}
	mac, err := net.ParseMAC(parts[1])
	if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" {
		return firmwareState{}, errors.New("missing OpenWrt factory label MAC")
	}
	return firmwareState{identity: id, boot: parts[0], mac: mac.String(), release: firmware.DecodeOpenWrtReleaseSource(parts[2])}, nil
}

func (d firmwareDevice) PrepareFirmware(ctx context.Context, source string, keep bool, image io.ReadWriteSeeker) (*switches.FirmwareUpgradePlan, error) {
	if source != switches.FirmwareFile && source != switches.FirmwareLatest {
		return nil, switches.ErrInvalidRequest
	}
	state, err := d.state(ctx)
	if err != nil {
		return nil, err
	}
	if !canDeployFrom(state.identity) {
		return nil, switches.ErrUnsupported
	}
	stage, err := d.lock(ctx, state.boot)
	if err != nil {
		return nil, err
	}
	defer stage.clean()
	if source == switches.FirmwareLatest {
		if err := stage.latest(ctx, image); err != nil {
			return nil, err
		}
	}
	size, sum, err := firmwareImageDigest(image)
	if err != nil {
		return nil, err
	}
	if source == switches.FirmwareLatest && size == 0 {
		return nil, nil
	}
	plan := &switches.FirmwareUpgradePlan{
		Source: source, Activation: switches.FirmwareFlashAndReboot,
		Model: state.identity.Model, Hardware: state.identity.Hardware, DeviceID: state.mac,
		CurrentBuild: state.identity.Firmware, SHA256: sum, ImageBytes: size, KeepSettings: keep,
	}
	if source == switches.FirmwareFile {
		if err := stage.upload(ctx, image, size); err != nil {
			return nil, err
		}
	}
	build, err := stage.validate(ctx, *plan)
	if err != nil {
		return nil, err
	}
	plan.TargetBuild = build
	return plan, nil
}

func (d firmwareDevice) DeployFirmware(ctx context.Context, plan switches.FirmwareUpgradePlan, image io.ReadSeeker, saveBackup func([]byte) error) error {
	if plan.Activation != switches.FirmwareFlashAndReboot || plan.Bank != "" ||
		(plan.Source != switches.FirmwareLatest && plan.Source != switches.FirmwareFile) ||
		!openWrtBuild.MatchString(plan.TargetBuild) {
		return switches.ErrInvalidRequest
	}
	size, sum, err := firmwareImageDigest(image)
	if err != nil {
		return err
	}
	if size <= 0 || sum != plan.SHA256 || size != plan.ImageBytes {
		return fmt.Errorf("%w: prepared firmware image has changed", switches.ErrConflict)
	}
	state, err := d.state(ctx)
	if err != nil {
		return err
	}
	if state.identity.Model != plan.Model || state.identity.Hardware != plan.Hardware ||
		state.identity.Firmware != plan.CurrentBuild || state.mac != plan.DeviceID {
		return fmt.Errorf("%w: target or running firmware differs from the prepared upgrade", switches.ErrConflict)
	}
	if !canDeployFrom(state.identity) {
		return switches.ErrUnsupported
	}
	stage, err := d.lock(ctx, state.boot)
	if err != nil {
		return err
	}
	defer stage.clean()
	if err := stage.upload(ctx, image, size); err != nil {
		return err
	}
	build, err := stage.validate(ctx, plan)
	if err != nil {
		return err
	}
	if build != plan.TargetBuild {
		return fmt.Errorf("%w: target firmware build differs from the prepared image", switches.ErrConflict)
	}
	var backup bytes.Buffer
	err = stage.run(ctx, "Back up configuration", `
/sbin/sysupgrade -b "$work/config.tar.gz" >/dev/null 2>&1 &&
gzip -t "$work/config.tar.gz" && cat "$work/config.tar.gz"`, nil, &boundedFirmwareOutput{dst: &backup, left: 16 << 20})
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(backup.Bytes(), []byte{0x1f, 0x8b}) {
		return errors.New("OpenWrt did not return a configuration archive")
	}
	if err := saveBackup(backup.Bytes()); err != nil {
		return err
	}
	if d.invalidate != nil {
		defer d.invalidate()
	}
	return stage.install(ctx, plan)
}

func canDeployFrom(id switches.Identity) bool {
	return matchesGLMT6000(id) && openWrtBuild.MatchString(id.Firmware) &&
		firmware.SupportsGLMT6000Build(id.Firmware, false)
}

// The lock is on the appliance so separate controller processes cannot stage
// firmware concurrently. A handoff retains it until OpenWrt reboots.
type firmwareStage struct {
	firmwareDevice
	boot, path string
	handedOff  bool
}

const (
	firmwareLock     = "/tmp/lancontrol-firmware.lock"
	attendedDownload = "Download firmware"
)

func (d firmwareDevice) lock(ctx context.Context, boot string) (*firmwareStage, error) {
	stage := &firmwareStage{firmwareDevice: d, boot: boot, path: firmwareLock + "/" + rand.Text()}
	var out bytes.Buffer
	err := d.session.Transfer(ctx, "Lock firmware staging", boot, `umask 077
if ! mkdir `+firmwareLock+`; then printf busy; exit 0; fi
if ! mkdir `+stage.path+`; then rmdir `+firmwareLock+`; exit 1; fi
printf locked`, nil, &boundedFirmwareOutput{dst: &out, left: 32})
	if err != nil {
		stage.clean()
		return nil, err
	}
	if out.String() == "busy" {
		return nil, fmt.Errorf("%w: an OpenWrt firmware operation is already in progress", switches.ErrConflict)
	}
	if out.String() != "locked" {
		stage.clean()
		return nil, errors.New("could not acquire OpenWrt firmware staging lock")
	}
	return stage, nil
}

func (s *firmwareStage) run(ctx context.Context, label, script string, input io.Reader, output io.Writer) error {
	timeout := 2 * time.Minute
	if label == attendedDownload {
		timeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return s.session.Transfer(ctx, label, s.boot, "umask 077\nwork='"+s.path+"'\n"+
		`test -d "$work" || exit 1
image="$work/firmware.bin"
`+script, input, output)
}

func (s *firmwareStage) clean() {
	if s.handedOff {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	_ = s.run(ctx, "Clean firmware staging", `
test ! -e "$work/installing" || exit 0
rm -f "$image" "$work/firmware.sha256sums" "$work/firmware-manifest.json" "$work/config.tar.gz" "$work/metadata.json" &&
rmdir "$work" && rmdir `+firmwareLock, nil, nil)
}

// Check RAM and /tmp separately. The reserve is for image validation,
// configuration backup and the upgrader; it is not a flash-capacity test.
func firmwareSpaceCheck(size int64) string {
	return fmt.Sprintf(`need=%d
df -Pk /tmp | awk -v n="$need" 'NR == 2 && $4 >= n {ok=1} END {exit !ok}' &&
awk -v n="$need" '$1 == "MemAvailable:" && $2 >= n {ok=1} END {exit !ok}' /proc/meminfo ||
{ printf space; exit 0; }
`, (size+1023)/1024+32*1024)
}

func (s *firmwareStage) upload(ctx context.Context, image io.Reader, size int64) error {
	if size <= 0 || size > switches.MaxFirmwareImage {
		return fmt.Errorf("%w: OpenWrt firmware image is empty or too large", switches.ErrInvalidRequest)
	}
	var out bytes.Buffer
	// Run the capacity check before sending any image bytes.
	err := s.run(ctx, "Check upload capacity", firmwareSpaceCheck(size)+`printf ready`, nil,
		&boundedFirmwareOutput{dst: &out, left: 32})
	if err != nil {
		return err
	}
	if out.String() != "ready" {
		return fmt.Errorf("%w: insufficient available OpenWrt RAM or /tmp space for the image", switches.ErrConflict)
	}
	out.Reset()
	err = s.run(ctx, "Upload firmware", firmwareSpaceCheck(size)+`cat > "$image"`, io.LimitReader(image, size),
		&boundedFirmwareOutput{dst: &out, left: 32})
	if out.String() == "space" {
		return fmt.Errorf("%w: insufficient available OpenWrt RAM or /tmp space for the image", switches.ErrConflict)
	}
	return err
}

func (s *firmwareStage) latest(ctx context.Context, image io.Writer) error {
	var out bytes.Buffer
	err := s.run(ctx, "Check download readiness", firmwareSpaceCheck(switches.MaxFirmwareImage)+`
command -v owut >/dev/null || { printf missing; exit 0; }
printf ready`, nil, &boundedFirmwareOutput{dst: &out, left: 32})
	if err != nil {
		return err
	}
	switch out.String() {
	case "ready":
	case "missing":
		return fmt.Errorf("%w: OpenWrt Attended Sysupgrade requires owut", switches.ErrUnsupported)
	default:
		return fmt.Errorf("%w: insufficient available OpenWrt RAM or /tmp space for Attended Sysupgrade", switches.ErrConflict)
	}
	// The stock BusyBox ash limit is in 512-byte blocks. Bound owut's
	// writes on the appliance, not just the decoded controller stream.
	script := fmt.Sprintf(`ulimit -f %d || exit 1
owut download --image "$image" >/dev/null 2>&1 || exit 1
if test -f "$image"; then cat "$image"; fi`, switches.MaxFirmwareImage/512)
	return s.run(ctx, attendedDownload, script, nil,
		&boundedFirmwareOutput{dst: image, left: switches.MaxFirmwareImage})
}

func (s *firmwareStage) validate(ctx context.Context, plan switches.FirmwareUpgradePlan) (string, error) {
	if !firmwareSHA.MatchString(plan.SHA256) {
		return "", switches.ErrInvalidRequest
	}
	var output bytes.Buffer
	script := firmwareDigestCheck(plan.SHA256)
	if plan.KeepSettings {
		script += `validation=$(/usr/libexec/validate_firmware_image "$image") || exit 1
test "$(printf '%s' "$validation" | jsonfilter -e '@.allow_backup')" = true || exit 1
`
	}
	script += `/sbin/sysupgrade --test "$image" >/dev/null 2>&1 &&
fwtool -q -i "$work/metadata.json" "$image" && cat "$work/metadata.json"`
	err := s.run(ctx, "Validate firmware", script, nil, &boundedFirmwareOutput{dst: &output, left: 64 << 10})
	if err != nil {
		return "", fmt.Errorf("%w: OpenWrt rejected the image, checksum or requested settings policy", switches.ErrConflict)
	}
	var info struct {
		Devices []string `json:"supported_devices"`
		Version struct {
			Dist     string `json:"dist"`
			Version  string `json:"version"`
			Revision string `json:"revision"`
		} `json:"version"`
	}
	if err := json.Unmarshal(output.Bytes(), &info); err != nil {
		return "", errors.New("OpenWrt returned malformed firmware image metadata")
	}
	build := info.Version.Version + " " + info.Version.Revision
	if !slices.Contains(info.Devices, plan.Hardware) || info.Version.Dist != "OpenWrt" || !openWrtBuild.MatchString(build) {
		return "", fmt.Errorf("%w: image does not identify a supported OpenWrt release for the target board", switches.ErrUnsupported)
	}
	return build, nil
}

func firmwareDigestCheck(sum string) string {
	return `checksum=$(sha256sum "$image") || exit 1
test "${checksum%% *}" = '` + sum + "' || exit 1\n"
}

func (s *firmwareStage) install(ctx context.Context, plan switches.FirmwareUpgradePlan) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var out bytes.Buffer
	args := `-n "$image"`
	if plan.KeepSettings {
		// Let sysupgrade create its own archive: it checks and aborts if
		// creating it fails. The controller backup was already saved.
		args = `"$image"`
	}
	err := s.run(ctx, "Install firmware", `(
`+firmwareDigestCheck(plan.SHA256)+`) && test -x /sbin/sysupgrade && command -v setsid >/dev/null ||
{ printf rejected; exit 0; }
touch "$work/installing" || { printf rejected; exit 0; }
# The native upgrade tears down SSH. Acknowledge from the independent
# process that takes ownership of the install, before running sysupgrade.
setsid sh -c '
  /sbin/sysupgrade "$@" </dev/null >/dev/null 2>&1 &
  printf submitted
' lanctl `+args+` </dev/null
result=$?
exit "$result"`, nil, &boundedFirmwareOutput{dst: &out, left: 32})
	if out.String() == "rejected" && err == nil {
		return fmt.Errorf("%w: prepared image could not be locked for flashing", switches.ErrConflict)
	}
	if out.String() != "submitted" {
		return fmt.Errorf("%w: OpenWrt did not confirm the firmware handoff; the configuration backup is in the prepared directory", switches.ErrApplyUncertain)
	}
	s.handedOff = true
	return nil
}

func firmwareImageDigest(image io.ReadSeeker) (int64, string, error) {
	if _, err := image.Seek(0, io.SeekStart); err != nil {
		return 0, "", err
	}
	digest := sha256.New()
	size, err := io.Copy(digest, io.LimitReader(image, switches.MaxFirmwareImage+1))
	if err != nil || size > switches.MaxFirmwareImage {
		return 0, "", fmt.Errorf("%w: could not read firmware image or it exceeds the size limit", switches.ErrInvalidRequest)
	}
	_, err = image.Seek(0, io.SeekStart)
	return size, hex.EncodeToString(digest.Sum(nil)), err
}

type boundedFirmwareOutput struct {
	dst  io.Writer
	left int
}

func (w *boundedFirmwareOutput) Write(data []byte) (int, error) {
	if len(data) > w.left {
		return 0, errors.New("OpenWrt firmware response exceeds the size limit")
	}
	n, err := w.dst.Write(data)
	w.left -= n
	return n, err
}
