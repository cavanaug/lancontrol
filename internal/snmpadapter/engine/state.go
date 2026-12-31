package engine

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

const (
	stateVersion = "lanctl-snmp-engine-v1"
	maxStateSize = 300

	// The previous daemon used the same layout and reservation protocol.
	// Accept its marker on read; persist always writes the current marker.
	previousStateVersion = "switchctl-snmp-engine-v1"
)

type enginePrefix [5]byte

type engineState struct {
	id    [len(enginePrefix{}) + 16]byte
	boots uint32 // zero means no file
}

func load(dir *os.Root, name, targetKey string, prefix enginePrefix) (engineState, error) {
	if err := verifyDirectory(dir); err != nil {
		return engineState{}, err
	}
	file, err := openStateFile(dir, name)
	if identityErr := verifyDirectory(dir); identityErr != nil {
		if file != nil {
			identityErr = errors.Join(identityErr, file.Close())
		}
		return engineState{}, identityErr
	}
	if errors.Is(err, os.ErrNotExist) {
		return engineState{}, nil
	}
	if err != nil {
		return engineState{}, err
	}
	data, err := io.ReadAll(io.LimitReader(file, maxStateSize+1))
	if err := errors.Join(err, file.Close()); err != nil {
		return engineState{}, err
	}
	if len(data) > maxStateSize {
		return engineState{}, errors.New("engine state file is too large")
	}

	fields := strings.Split(string(data), "\n")
	if len(fields) != 5 || (fields[0] != stateVersion && fields[0] != previousStateVersion) || fields[1] != targetKey || fields[4] != "" {
		return engineState{}, errors.New("invalid engine state format, version, or target")
	}
	var state engineState
	if len(fields[2]) != hex.EncodedLen(len(state.id)) {
		return engineState{}, errors.New("invalid engine ID length")
	}
	if _, err := hex.Decode(state.id[:], []byte(fields[2])); err != nil {
		return engineState{}, errors.New("invalid engine ID encoding")
	}
	if !bytes.Equal(state.id[:len(prefix)], prefix[:]) {
		return engineState{}, errors.New("engine ID does not match the configured enterprise and format")
	}
	boots, err := strconv.ParseUint(fields[3], 10, 31)
	if err != nil || boots == 0 || strconv.FormatUint(boots, 10) != fields[3] {
		return engineState{}, errors.New("invalid engine boots value")
	}
	state.boots = uint32(boots)
	return state, nil
}

func persist(dir *os.Root, name, targetKey string, state engineState) error {
	if err := verifyDirectory(dir); err != nil {
		return err
	}
	temp := ".snmp-engine-" + rand.Text()
	file, err := dir.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer dir.Remove(temp)
	_, err = fmt.Fprintf(file, "%s\n%s\n%x\n%d\n", stateVersion, targetKey, state.id, state.boots)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := verifyDirectory(dir); err != nil {
		return err
	}
	if err := replaceFile(dir, temp, name); err != nil {
		return err
	}
	if err := syncDirectory(dir); err != nil {
		return err
	}
	return verifyDirectory(dir)
}
