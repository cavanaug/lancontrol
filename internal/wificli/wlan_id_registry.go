package wificli

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/cavanaug/lancontrol/internal/wireless"
	"github.com/gofrs/flock"
)

const (
	wlanIDLimit       = 512
	wlanRegistryHead  = "lancontrol-wlan-ids-v1\n"
	wlanRegistryRow   = 2*len(wlanFingerprint{}) + len(":512\n")
	wlanRegistryBytes = len(wlanRegistryHead) + len("crc:00000000\n") + wlanIDLimit*wlanRegistryRow
)

type wlanIDRegistry map[wlanFingerprint]int

type wlanIDMemoryRegistry struct {
	mu    sync.Mutex
	state wlanIDRegistry
}

func (r *wlanIDMemoryRegistry) assign(fingerprints []wlanFingerprint) ([]int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Unlike the file store's fresh read, in-memory state must be copied so
	// an exhausted batch cannot leave partially allocated reservations.
	state := make(wlanIDRegistry, len(r.state))
	maps.Copy(state, r.state)
	ids, err := state.assign(fingerprints)
	if err == nil {
		r.state = state
	}
	return ids, err
}

func (r wlanIDRegistry) assign(fingerprints []wlanFingerprint) ([]int, error) {
	var used [wlanIDLimit + 1]bool
	for _, id := range r {
		used[id] = true
	}
	ordered := slices.Clone(fingerprints)
	slices.SortFunc(ordered, func(a, b wlanFingerprint) int { return bytes.Compare(a[:], b[:]) })
	for _, fp := range ordered {
		if _, ok := r[fp]; ok {
			continue
		}
		if len(r) == wlanIDLimit {
			return nil, wireless.OperationFailed("protected WLAN ID registry exhausted (all 512 IDs are reserved)")
		}
		id := int(binary.BigEndian.Uint16(fp[:2])%wlanIDLimit) + 1
		for used[id] {
			id = id%wlanIDLimit + 1
		}
		r[fp], used[id] = id, true
	}
	ids := make([]int, len(fingerprints))
	for i, fp := range fingerprints {
		ids[i] = r[fp]
	}
	return ids, nil
}

func assignWLANRegistry(path string, fingerprints []wlanFingerprint) ([]int, error) {
	lockPath := path + ".lock"
	if _, err := privateWLANRegistryFile(lockPath); err != nil && !os.IsNotExist(err) {
		return nil, wireless.OperationFailed("protected WLAN ID registry lock must be a private regular file")
	}
	lock := flock.New(lockPath, flock.SetPermissions(0600))
	if err := lock.Lock(); err != nil {
		return nil, wireless.OperationFailed("could not lock the protected WLAN ID registry")
	}
	defer lock.Close()
	state, err := readWLANRegistry(path)
	if err != nil {
		return nil, err
	}
	previous := len(state)
	ids, err := state.assign(fingerprints)
	if err != nil {
		return nil, err
	}
	if len(state) != previous {
		if err := writePrivateConfig(context.Background(), path, state.encode()); err != nil {
			return nil, wireless.OperationFailed("could not save the protected WLAN ID registry")
		}
	}
	// Make the reservation durable before emitting IDs. Also sync unchanged
	// state in case a previous caller's rename succeeded but its sync failed.
	if runtime.GOOS != "windows" {
		dir, err := os.Open(filepath.Dir(path))
		if err != nil {
			return nil, wireless.OperationFailed("could not sync the protected WLAN ID registry directory")
		}
		syncErr, closeErr := dir.Sync(), dir.Close()
		if syncErr != nil || closeErr != nil {
			return nil, wireless.OperationFailed("could not sync the protected WLAN ID registry directory")
		}
	}
	return ids, nil
}

func privateWLANRegistryFile(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, wireless.OperationFailed("protected WLAN ID registry must be a private regular file")
	}
	return info, nil
}

func readWLANRegistry(path string) (wlanIDRegistry, error) {
	info, err := privateWLANRegistryFile(path)
	if os.IsNotExist(err) {
		return make(wlanIDRegistry), nil
	}
	unreadable := wireless.OperationFailed("could not read the protected WLAN ID registry as a private regular file")
	if err != nil {
		return nil, unreadable
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, unreadable
	}
	defer file.Close()
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) {
		return nil, unreadable
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(wlanRegistryBytes)+1))
	if err != nil {
		return nil, unreadable
	}
	return decodeWLANRegistry(string(data))
}

func (r wlanIDRegistry) encode() string {
	var out strings.Builder
	out.WriteString(wlanRegistryHead)
	ordered := slices.SortedFunc(maps.Keys(r), func(a, b wlanFingerprint) int { return bytes.Compare(a[:], b[:]) })
	for _, fp := range ordered {
		fmt.Fprintf(&out, "%x:%d\n", fp, r[fp])
	}
	// The checksum detects accidental damage to otherwise well-formed
	// reservations. The owner-private registry is not a trust boundary.
	fmt.Fprintf(&out, "crc:%08x\n", crc32.ChecksumIEEE([]byte(out.String())))
	return out.String()
}

func decodeWLANRegistry(data string) (wlanIDRegistry, error) {
	corrupt := wireless.OperationFailed("protected WLAN ID registry is corrupt or has an unsupported version")
	body, checksum, found := strings.Cut(data, "crc:")
	entries, versionOK := strings.CutPrefix(body, wlanRegistryHead)
	if len(data) > wlanRegistryBytes || !found || !versionOK || !strings.HasSuffix(body, "\n") ||
		checksum != fmt.Sprintf("%08x\n", crc32.ChecksumIEEE([]byte(body))) {
		return nil, corrupt
	}
	state := make(wlanIDRegistry)
	var used [wlanIDLimit + 1]bool
	for line := range strings.SplitSeq(strings.TrimSuffix(entries, "\n"), "\n") {
		if line == "" && entries == "" {
			break
		}
		digest, rawID, ok := strings.Cut(line, ":")
		var fp wlanFingerprint
		id, idErr := strconv.Atoi(rawID)
		if !ok || len(digest) != hex.EncodedLen(len(fp)) || idErr != nil || id < 1 || id > wlanIDLimit ||
			strconv.Itoa(id) != rawID || used[id] || len(state) == wlanIDLimit {
			return nil, corrupt
		}
		if _, err := hex.Decode(fp[:], []byte(digest)); err != nil || hex.EncodeToString(fp[:]) != digest {
			return nil, corrupt
		}
		if _, exists := state[fp]; exists {
			return nil, corrupt
		}
		state[fp], used[id] = id, true
	}
	return state, nil
}
