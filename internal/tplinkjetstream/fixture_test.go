package tplinkjetstream

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

var sampleFiles = []string{
	"systemSummaryConfig.json", "port.json", "swtPortCfg.json", "vlanPortCfg.json",
	"vlanCfg.json", "swtLagTableCfg.json", "interface.json",
}

func copySampleFixture(t *testing.T) (string, map[string][]byte) {
	t.Helper()
	directory := t.TempDir()
	original := make(map[string][]byte, len(sampleFiles))
	for _, name := range sampleFiles {
		data, err := os.ReadFile(filepath.Join("testdata", "sg2008", name))
		if err != nil {
			t.Fatal(err)
		}
		original[name] = data
		if err := os.WriteFile(filepath.Join(directory, name), data, 0400); err != nil {
			t.Fatal(err)
		}
	}
	return directory, original
}

func TestOpenFixtureExposesTypedDraftReads(t *testing.T) {
	directory, _ := copySampleFixture(t)
	conn, err := OpenFixture(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if !conn.Draft || conn.Family != "TP-Link JetStream local fixture" || conn.Identity().Model != "SG2008" {
		t.Fatalf("fixture provenance: %+v, identity %+v", conn, conn.Identity())
	}
	if conn.LAG != nil || conn.ManagementIPv4Read != nil || conn.ManagementIPv4Plan != nil {
		t.Fatalf("fixture bound unsupported services: %+v", conn.Services)
	}
	inv, err := conn.Inventory.Inventory(t.Context())
	if err != nil || len(inv.VLANs) != 3 || len(inv.Interfaces) != 8 || inv.LAGs == nil {
		t.Fatalf("inventory = %+v, %v", inv, err)
	}
	vlans, err := conn.VLAN.VLANs(t.Context())
	if err != nil || len(vlans) != 3 || vlans[1].ID != 20 {
		t.Fatalf("VLANs = %+v, %v", vlans, err)
	}
	vlanPorts, err := conn.PortVLAN.PortVLANs(t.Context())
	if err != nil || len(vlanPorts) != 8 || vlanPorts[6].Port != "1/0/7" || vlanPorts[6].PVID != 20 {
		t.Fatalf("port VLANs = %+v, %v", vlanPorts, err)
	}
	status, err := conn.Status.PortStatus(t.Context())
	if err != nil || len(status) != 8 || status[1].LinkUp == nil || !*status[1].LinkUp {
		t.Fatalf("status = %+v, %v", status, err)
	}
}

func TestFixtureMutationsStayInOneConnection(t *testing.T) {
	directory, original := copySampleFixture(t)
	ctx := t.Context()
	conn, err := OpenFixture(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.VLANWrite == nil || conn.InterfaceWrite == nil || conn.VLANEdit == nil || conn.PortEdit == nil {
		t.Fatal("fixture write capabilities were not bound")
	}
	name, pvid, enabled, description := "guest", 30, false, "workbench"
	create := switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 42, Name: &name}}
	update := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{
		Port: "1/0/7", PVID: &pvid, Enabled: &enabled, Description: &description,
	}}
	if result, err := conn.Mutate(ctx, create, false); err != nil || !result.Changed {
		t.Fatalf("VLAN preview = %+v, %v", result, err)
	}
	before, err := conn.Inventory.Inventory(ctx)
	if err != nil || len(before.VLANs) != 3 {
		t.Fatalf("preview changed inventory: %+v, %v", before, err)
	}
	stage, err := conn.PortEdit.(switches.PortLabelEditor).StagePortLabel(ctx, "1/0/7")
	if err != nil {
		t.Fatal(err)
	}
	if err := stage.SetAdmission("tagged-only"); err != nil {
		t.Fatal(err)
	}
	for _, req := range []switches.Mutation{create, update} {
		if result, err := conn.Mutate(ctx, req, true); err != nil || !result.Changed {
			t.Fatalf("%s apply = %+v, %v", req.Resource, result, err)
		}
	}
	if attempted, err := stage.Apply(ctx); attempted || !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("stale port apply = %v, %v", attempted, err)
	}
	if again, err := conn.Mutate(ctx, update, true); err != nil || again.Changed {
		t.Fatalf("duplicate apply = %+v, %v", again, err)
	}
	stage, err = conn.PortEdit.StagePort(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := stage.SetAdmission("tagged-only"); err != nil {
		t.Fatal(err)
	}
	if err := stage.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if attempted, err := stage.Apply(ctx); !attempted || err != nil {
		t.Fatalf("fresh port apply = %v, %v", attempted, err)
	}
	after, err := conn.Inventory.Inventory(ctx)
	if err != nil || len(after.VLANs) != 4 || after.VLANs[3].ID != 42 {
		t.Fatalf("after inventory = %+v, %v", after, err)
	}
	port := after.Interfaces[6]
	if port.PVID == nil || *port.PVID != 30 || port.Enabled == nil || *port.Enabled || port.Admission != "tagged-only" ||
		port.Description == nil || *port.Description != "workbench" {
		t.Fatalf("after port = %+v", port)
	}
	conn.Close()
	if _, err := conn.Inventory.Inventory(ctx); !errors.Is(err, switches.ErrSessionExpired) {
		t.Fatalf("closed fixture inventory error = %v", err)
	}
	for name, want := range original {
		data, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil || !bytes.Equal(data, want) {
			t.Fatalf("input %s changed: %v", name, err)
		}
	}
	reopened, err := OpenFixture(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	again, err := reopened.Inventory.Inventory(ctx)
	if err != nil || len(again.VLANs) != 3 || again.Interfaces[6].PVID == nil || *again.Interfaces[6].PVID != 20 {
		t.Fatalf("reopened inventory = %+v, %v", again, err)
	}
}

func TestOpenFixtureRejectsMissingOversizeOrLinkedFiles(t *testing.T) {
	for _, kind := range []string{"missing", "oversize", "symlink", "directory"} {
		t.Run(kind, func(t *testing.T) {
			directory, _ := copySampleFixture(t)
			path := filepath.Join(directory, "port.json")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			var err error
			switch kind {
			case "oversize":
				err = os.WriteFile(path, make([]byte, (4<<20)+1), 0600)
			case "symlink":
				err = os.Symlink("vlanCfg.json", path)
			case "directory":
				err = os.Mkdir(path, 0700)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := OpenFixture(t.Context(), directory); err == nil {
				t.Fatalf("OpenFixture accepted %s input", kind)
			}
		})
	}
}

func TestOpenFixtureHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := OpenFixture(ctx, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled open error = %v", err)
	}
}
