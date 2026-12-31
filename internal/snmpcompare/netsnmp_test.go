package main

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestNetSNMPReferenceCollector(t *testing.T) {
	if os.Getenv("LANCONTROL_SNMPD_NETSNMP") != "1" {
		t.Skip("set LANCONTROL_SNMPD_NETSNMP=1 to run the independent loopback agent")
	}
	dir := t.TempDir()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	target := "udp:" + conn.LocalAddr().String()
	conn.Close()
	clientConfig := "defVersion 2c\ndefCommunity fixture-only\n"
	if err := os.WriteFile(filepath.Join(dir, "snmp.conf"), []byte(clientConfig), 0600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "snmpd.conf")
	if err := os.WriteFile(config, []byte("agentAddress "+target+"\nrocommunity fixture-only 127.0.0.1\n"+
		"rocommunity fixture-ifx 127.0.0.1 "+ifXRoot+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	server := exec.CommandContext(ctx, "snmpd", "-f", "-C", "-c", config)
	server.Env = append(os.Environ(), "SNMP_PERSISTENT_DIR="+dir, "SNMPCONFPATH="+dir)
	if err := server.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = server.Wait()
	})
	ep := endpoint{target: target, config: dir}
	ep.warm(ctx)
	view := ep.collect(ctx, []string{systemRoot, ifRoot, ifXRoot})
	for root, result := range view {
		if result.Error != "" || len(result.Rows) == 0 {
			t.Errorf("independent agent walk %s: error=%s, rows=%d", root, result.Error, len(result.Rows))
		}
	}
	got := ep.request(ctx, "snmpget", "", false, sysUptime, ifIndex+".0")
	if got.Error != "" || len(got.Rows) != 2 || got.Rows[0].Syntax != "Timeticks" || got.Rows[1].Syntax != "exception" {
		t.Errorf("independent agent GET: %+v", got)
	}
	got = ep.request(ctx, "snmpbulkget", "", false, endOfMIBProbe)
	if got.Error != "" || len(got.Rows) == 0 || got.Rows[0].Value != "endOfMibView" {
		t.Errorf("independent agent GETBULK termination: %+v", got)
	}
	restricted := t.TempDir()
	if err := os.WriteFile(filepath.Join(restricted, "snmp.conf"), []byte("defVersion 2c\ndefCommunity fixture-ifx\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ep.config = restricted
	for _, tool := range []string{"snmpwalk", "snmpbulkwalk"} {
		result := ep.request(ctx, tool, ifXRoot, true, ifXRoot)
		if result.Error != "" || len(result.Rows) == 0 {
			t.Errorf("restricted %s terminated without data: %+v", tool, result)
		}
	}
}
