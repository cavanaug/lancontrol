package snmpadapter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cavanaug/lancontrol/internal/snmpadapter/internal/statefile"
	"github.com/gofrs/flock"
)

type indexStore struct {
	path, target string
}

type indexFile struct {
	Version int         `json:"version"`
	Target  string      `json:"target"`
	Ports   []indexPort `json:"ports"`
}

type indexPort struct {
	Port  string `json:"port"`
	Index int32  `json:"index"`
}

func (p *indexPort) UnmarshalJSON(data []byte) error {
	return decodeIndexObject(json.NewDecoder(bytes.NewReader(data)), map[string]any{
		"port": &p.Port, "index": &p.Index,
	})
}

func (s *indexStore) assign(ports []string) (map[string]int32, error) {
	result := make(map[string]int32, len(ports))
	for _, port := range ports {
		if _, exists := result[port]; exists || !validPortID(port) {
			return nil, fmt.Errorf("invalid or duplicate physical port ID %q", port)
		}
		result[port] = 0
	}

	dir := filepath.Dir(s.path)
	lock := flock.New(s.path + ".lock")
	locked, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, errors.New("another process is updating ifIndex state")
	}
	defer lock.Unlock()

	state, err := s.load()
	if err != nil {
		return nil, err
	}
	assigned := make(map[string]int32, len(state.Ports))
	used := make(map[int32]bool, len(state.Ports))
	for _, reservation := range state.Ports {
		if !validPortID(reservation.Port) || reservation.Index <= 0 ||
			assigned[reservation.Port] != 0 || used[reservation.Index] {
			return nil, errors.New("invalid or duplicate ifIndex reservation")
		}
		assigned[reservation.Port] = reservation.Index
		used[reservation.Index] = true
	}

	ordered := slices.Clone(ports)
	slices.Sort(ordered)
	previous := len(state.Ports)
	reserve := func(port string, index int32) {
		state.Ports = append(state.Ports, indexPort{Port: port, Index: index})
		assigned[port] = index
		used[index] = true
	}
	for _, port := range ordered {
		number, err := strconv.ParseInt(port, 10, 32)
		if err == nil && number > 0 && strconv.FormatInt(number, 10) == port &&
			assigned[port] == 0 && !used[int32(number)] {
			reserve(port, int32(number))
		}
	}
	next := int64(1)
	for _, port := range ordered {
		if assigned[port] == 0 {
			for next <= math.MaxInt32 && used[int32(next)] {
				next++
			}
			if next > math.MaxInt32 {
				return nil, errors.New("ifIndex space exhausted")
			}
			reserve(port, int32(next))
		}
		result[port] = assigned[port]
	}
	if len(state.Ports) != previous {
		if err := s.save(dir, state); err != nil {
			return nil, err
		}
	}
	// Even an unchanged file may be a visible rename from a previous
	// process whose directory sync did not complete.
	if err := syncDirectory(dir); err != nil {
		return nil, err
	}
	return result, nil
}

func validPortID(port string) bool {
	return port != "" && strings.TrimSpace(port) == port && utf8.ValidString(port)
}

func (s *indexStore) load() (indexFile, error) {
	file, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return indexFile{Version: 1, Target: s.target, Ports: []indexPort{}}, nil
	}
	if err != nil {
		return indexFile{}, err
	}
	defer file.Close()
	var state indexFile
	decoder := json.NewDecoder(file)
	if err := decodeIndexObject(decoder, map[string]any{
		"version": &state.Version, "target": &state.Target, "ports": &state.Ports,
	}); err != nil {
		return indexFile{}, fmt.Errorf("read ifIndex state: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return indexFile{}, errors.New("unexpected trailing data in ifIndex state")
	}
	if state.Version != 1 || state.Target != s.target || state.Ports == nil {
		return indexFile{}, errors.New("invalid ifIndex state version, target, or port list")
	}
	return state, nil
}

// Reject duplicate fields rather than let a later value replace reservations.
func decodeIndexObject(decoder *json.Decoder, fields map[string]any) error {
	start, err := decoder.Token()
	if err != nil {
		return err
	}
	if start != json.Delim('{') {
		return errors.New("expected an ifIndex state object")
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return err
		}
		name := key.(string) // A JSON member key is always a string.
		value, ok := fields[name]
		if !ok {
			return fmt.Errorf("unexpected or duplicate ifIndex field %q", name)
		}
		if err := decoder.Decode(value); err != nil {
			return err
		}
		delete(fields, name)
	}
	_, err = decoder.Token()
	return err
}

func (s *indexStore) save(dir string, state indexFile) error {
	file, err := os.CreateTemp(dir, ".ifindex-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(state)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return statefile.Replace(file.Name(), s.path)
}

func syncDirectory(dir string) error {
	// Windows cannot sync an ordinary directory handle. Replace uses a
	// write-through move there.
	if runtime.GOOS == "windows" {
		return nil
	}
	file, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}
