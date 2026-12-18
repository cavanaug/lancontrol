package hrui

import (
	"context"
	"fmt"
)

// The backup format is supplied by the profile independently of its live driver.
type backupExporter struct {
	device   *Device
	maxBytes int64
	validate func([]byte) error
}

func (b backupExporter) NativeBackup(ctx context.Context) ([]byte, error) {
	data, err := b.device.requestBytes(ctx, "/config_back.cgi?cmd=conf_backup", "", b.maxBytes)
	if err != nil {
		return nil, err
	}
	if err := b.validate(data); err != nil {
		return nil, fmt.Errorf("switch did not return the qualified native backup: %w", err)
	}
	return data, nil
}
