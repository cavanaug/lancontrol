package switchcli

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/cavanaug/switchctl/internal/drivers/switching"
)

func showBackup(args []string, out, errOut io.Writer) error {
	usage := "usage: show config --model MODEL --file BACKUP"
	if len(args) == 0 || args[0] != "config" {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet("show config", flag.ContinueOnError)
	flags.SetOutput(errOut)
	flags.Usage = func() { fmt.Fprintln(errOut, usage) }
	model := flags.String("model", "", "native backup model")
	path := flags.String("file", "", "path to the backup")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *model == "" || *path == "" || flags.NArg() != 0 {
		return errors.New(usage)
	}
	profile, err := switching.Backup(*model)
	if err != nil {
		return err
	}
	file, err := os.Open(*path)
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(profile.Size)+1))
	if err != nil {
		return err
	}
	if profile.Validate != nil {
		if err := profile.Validate(data); err != nil {
			return err
		}
	}
	if profile.Decode == nil {
		fmt.Fprintf(out, "! %s native startup configuration: %d bytes\n", profile.Identity.Model, len(data))
		fmt.Fprintln(out, "! Model marker and payload checksum verified. Resource decoding is unavailable for this format.")
		return nil
	}
	vlans, ports, err := profile.Decode(data)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "! %s saved configuration (hardware %s / firmware %s profile)\n",
		profile.Identity.Model, profile.Identity.Hardware, profile.Identity.Firmware)
	fmt.Fprintln(out, "! Partial view: VLANs, physical-port membership and PVIDs.")
	fmt.Fprintln(out, "! Layout checked; image identity and checksum are not verified.")
	for _, vlan := range vlans {
		fmt.Fprintf(out, "vlan %d\n", vlan.ID)
		if vlan.Name != "" {
			fmt.Fprintln(out, " name "+sessionDisplayValue(vlan.Name))
		}
		if len(vlan.Tagged) > 0 {
			fmt.Fprintf(out, " tagged ports %s\n", strings.Join(vlan.Tagged, ","))
		}
		if len(vlan.Untagged) > 0 {
			fmt.Fprintf(out, " untagged ports %s\n", strings.Join(vlan.Untagged, ","))
		}
		fmt.Fprintln(out, "!")
	}
	for _, port := range ports {
		fmt.Fprintf(out, "interface port %s\n switchport pvid %d\n!\n", port.Port, port.PVID)
	}
	return nil
}

func (c *console) exportBackup(ctx context.Context, args []string) error {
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
	staged := ".switchctl-backup-" + rand.Text()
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
