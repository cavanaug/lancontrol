package tplinkjetstream

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReplaySyslogOptionalDestinationStore(t *testing.T) {
	dir, _ := copySampleFixture(t)
	ctx := t.Context()
	original, err := OpenFixture(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	if original.SyslogRead != nil {
		t.Fatal("older captures should not claim a syslog read")
	}
	body := `{"success":true,"errorcode":0,"timeout":false,"data":[
		{"index":1,"hostIp":"192.0.2.10","udpPort":5140,"severity":5,"status":1},
		{"index":2,"hostIp":"0.0.0.0","udpPort":514,"severity":6,"status":0},
		{"index":3,"hostIp":"2001:db8::9","udpPort":514,"severity":0,"status":0}
	]}`
	if err := os.WriteFile(filepath.Join(dir, "remoteLog.json"), []byte(body), 0400); err != nil {
		t.Fatal(err)
	}
	conn, err := OpenFixture(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.SyslogRead == nil || conn.SyslogWrite != nil {
		t.Fatal("captured syslog store should bind only a read")
	}
	got, err := conn.SyslogRead.Syslog(ctx)
	if err != nil || got.Enabled != nil || len(got.Destinations) != 2 {
		t.Fatalf("syslog state = %+v, %v", got, err)
	}
	active, inactive := got.Destinations[0], got.Destinations[1]
	if active.Port != 5140 || active.Enabled == nil || !*active.Enabled ||
		inactive.Severity == nil || *inactive.Severity != 0 || inactive.Enabled == nil || *inactive.Enabled {
		t.Fatalf("wrong remote destinations: %+v", got)
	}
}
