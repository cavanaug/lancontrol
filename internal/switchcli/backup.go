package switchcli

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cavanaug/lancontrol/internal/shellio"
)

func (c *console) exportBackup(ctx context.Context, args []string) error {
	if err := shellio.CheckApply(ctx); err != nil {
		return err
	}
	if c.device.Backup == nil {
		return c.unsupported("export config")
	}
	if len(args) != 1 {
		return errors.New("usage: export config PATH")
	}
	destination := args[0]
	root, err := os.OpenRoot(filepath.Dir(destination))
	if err != nil {
		return err
	}
	defer root.Close()
	dir, err := root.Stat(".")
	if err != nil {
		return err
	}
	if dir.Mode().Perm()&0022 != 0 {
		return errors.New("backup destination directory must not be group- or world-writable")
	}
	data, err := c.device.Backup.NativeBackup(ctx)
	if err != nil {
		return err
	}
	staged := ".lanctl-backup-" + rand.Text()
	file, err := root.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(staged)
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	if err := root.Link(staged, filepath.Base(destination)); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Exported %d bytes of native configuration.\n", len(data))
	return nil
}
