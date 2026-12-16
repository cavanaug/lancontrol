package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/gofrs/flock"
)

const shellHistoryLimit = 100

func shellHistoryPath() (string, error) {
	dir := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "switchctl", "history.json"), nil
}

func loadShellHistory(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var commands []string
	if err := json.Unmarshal(data, &commands); err != nil {
		return nil, err
	}
	return commands[max(0, len(commands)-shellHistoryLimit):], nil
}

func appendShellHistory(commands []string, line string) []string {
	if len(commands) == 0 || commands[len(commands)-1] != line {
		commands = append(commands, line)
	}
	return commands[max(0, len(commands)-shellHistoryLimit):]
}

func saveShellHistory(path string, lines []string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// Lock the read/modify/replace sequence across shells. Readers see either
	// the old or the new complete file without taking the lock.
	lock := flock.New(path + ".lock")
	if err := lock.Lock(); err != nil {
		return err
	}
	defer lock.Close()

	commands, err := loadShellHistory(path)
	if err != nil {
		return err
	}
	for _, line := range lines {
		commands = appendShellHistory(commands, line)
	}

	file, err := os.CreateTemp(dir, ".history-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(commands)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
