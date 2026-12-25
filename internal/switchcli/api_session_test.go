package switchcli

import (
	"bytes"
	"encoding/json"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestAPISessionCommitAndExit(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	in := strings.NewReader(`{"op":"stage","method":"patch","path":"/vlans/30","body":{"name":"unexpected","untagged_ports":[]}}
{"op":"stage","method":"post","path":"/vlans","body":{"vlan_id":42,"name":"guest"}}
{"op":"stage","method":"patch","path":"/vlans/42","body":{"tagged_ports":["1/0/7"]}}
{"op":"commit"}
{"op":"stage","method":"patch","path":"/vlans/42","body":{"name":"guests"}}
{"op":"commit"}
{"op":"exit"}
`)
	var out bytes.Buffer
	if err := runAPI(t.Context(), []string{"session", "--host", target}, in, &out); err != nil {
		t.Fatalf("session: %v\n%s", err, &out)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 7 {
		t.Fatalf("expected seven responses: %s", &out)
	}
	if !strings.Contains(lines[0], `"code":"invalid_request"`) {
		t.Errorf("session accepted a write to untagged membership: %s", lines[0])
	}
	lines = lines[1:]
	for i, line := range lines {
		var reply struct {
			Version int             `json:"api_version"`
			Data    json.RawMessage `json:"data"`
			Error   json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &reply); err != nil || reply.Version != 1 || reply.Data == nil || reply.Error != nil {
			t.Fatalf("response %d: %s", i+1, line)
		}
		if i == 2 && !bytes.Contains(reply.Data, []byte(`"tagged_ports":["1/0/7"]`)) {
			t.Fatalf("commit did not verify the dependent tagged membership: %s", line)
		}
		if i == 2 && (!bytes.Contains(reply.Data, []byte(`"persistence":{"save_mode":"unknown"}`)) ||
			bytes.Contains(reply.Data, []byte(`"startup_verification"`))) {
			t.Fatalf("commit did not report save mode alone: %s", line)
		}
		if i == 4 && !bytes.Contains(reply.Data, []byte(`"name":"guests"`)) {
			t.Fatalf("second commit did not verify the rename: %s", line)
		}
	}
}
