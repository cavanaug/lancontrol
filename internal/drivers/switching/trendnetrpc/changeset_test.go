package trendnetrpc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestVLANChangeSetPreviewsCommitsAndSkipsUnchanged(t *testing.T) {
	f, c := newChangeSetFixture(t)
	ops := fixtureVLANOperations()
	preview, err := c.PreviewVLANChangeSet(t.Context(), ops)
	if err != nil || len(preview.Steps) != 2 || preview.Steps[0].Status != "planned" ||
		preview.Steps[0].Step != 3 || preview.Steps[1].After.(*VLAN).Name != "Renamed" {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	f.assertWrites(t)
	result, err := c.CommitVLANChangeSet(t.Context(), ops, &preview)
	if err != nil || !result.Attempted || len(result.Steps) != 2 {
		t.Fatalf("commit: %+v, %v", result, err)
	}
	for _, step := range result.Steps {
		if step.Status != "verified" || step.Persistence == nil ||
			step.Persistence.SaveMode != "separate_save" {
			t.Fatalf("step: %+v", step)
		}
	}
	f.assertWrites(t, "CreateVlanAndWait:100", "TaggedVLAN_Add:100", "TaggedVLAN_Mod:42")

	ops = []changeset.Operation[VLANChange]{ops[1], {
		Step: 9, Mutation: VLANChange{Action: "delete", Intent: VLANIntent{ID: 100}},
	}}
	result, err = c.CommitVLANChangeSet(t.Context(), ops, nil)
	if err != nil || !result.Attempted || result.Steps[0].Status != "unchanged" ||
		result.Steps[0].Persistence != nil || result.Steps[1].Status != "verified" || result.Steps[1].After != nil {
		t.Fatalf("unchanged and delete: %+v, %v", result, err)
	}
	f.assertWrites(t, "CreateVlanAndWait:100", "TaggedVLAN_Add:100", "TaggedVLAN_Mod:42", "TaggedVLAN_Del:100")
	result, err = c.CommitVLANChangeSet(t.Context(), ops, nil)
	if err != nil || result.Attempted || result.Steps[0].Status != "unchanged" || result.Steps[1].Status != "unchanged" {
		t.Fatalf("no-op commit: %+v, %v", result, err)
	}
	f.assertWrites(t, "CreateVlanAndWait:100", "TaggedVLAN_Add:100", "TaggedVLAN_Mod:42", "TaggedVLAN_Del:100")
}

func TestVLANChangeSetRejectsEntireDraftBeforeWrite(t *testing.T) {
	for _, test := range []struct {
		name  string
		setup func(*changeSetFixture, []changeset.Operation[VLANChange])
		want  error
	}{
		{"duplicate VID", func(_ *changeSetFixture, ops []changeset.Operation[VLANChange]) { ops[1].Mutation.Intent.ID = 100 }, ErrUnsupportedProfile},
		{"untagged addition", func(_ *changeSetFixture, ops []changeset.Operation[VLANChange]) {
			ops[1].Mutation.Intent.Untagged = new([]int{8})
		}, ErrUnsupportedProfile},
		{"PVID dependency", func(f *changeSetFixture, ops []changeset.Operation[VLANChange]) {
			f.pvid = "42"
			ops[1].Mutation = VLANChange{Action: "delete", Intent: VLANIntent{ID: 42}}
		}, ErrConflict},
		{"management binding", func(f *changeSetFixture, _ []changeset.Operation[VLANChange]) { f.bound = "42" }, ErrConflict},
		{"malformed bindings", func(f *changeSetFixture, _ []changeset.Operation[VLANChange]) { f.bound = "0" }, ErrConflict},
		{"protected port", func(_ *changeSetFixture, ops []changeset.Operation[VLANChange]) {
			ops[1].Mutation.Intent.Tagged = new([]int{})
		}, ErrConflict},
		{"expected row differs", func(_ *changeSetFixture, ops []changeset.Operation[VLANChange]) {
			ops[1].Mutation.Intent.Expected = &VLAN{ID: 42, Name: "Elsewhere"}
		}, ErrConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, c := newChangeSetFixture(t)
			ops := fixtureVLANOperations()
			test.setup(f, ops)
			result, err := c.CommitVLANChangeSet(t.Context(), ops, nil)
			failed := 1
			if test.name == "malformed bindings" {
				failed = 0
			}
			if !errors.Is(err, test.want) || result.Attempted || result.Steps[1-failed].Status != "not_attempted" ||
				result.Steps[failed].Status != "failed_before_write" {
				t.Fatalf("commit: %+v, %v; want %v", result, err, test.want)
			}
			f.assertWrites(t)
		})
	}
}

func TestVLANChangeSetPreservesPerStepProtectionWarnings(t *testing.T) {
	f, c := newChangeSetFixture(t)
	ops := fixtureVLANOperations()
	// New tagged-only membership on port 24 is advisory. Removing the
	// existing tagged-only membership on port 25 requires explicit force.
	ops[0].Mutation.Intent.Tagged = new([]int{24})
	ops[1].Mutation.Intent.Tagged = new([]int{})
	ops[1].Force = true
	preview, err := c.PreviewVLANChangeSet(t.Context(), ops)
	if err != nil || !slices.Equal(preview.Steps[0].Warnings, []string{"Adding tagged membership to protected port(s) 24"}) ||
		!slices.Equal(preview.Steps[1].Warnings, []string{"Forcing change on protected port(s) 25"}) {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	f.assertWrites(t)
	result, err := c.CommitVLANChangeSet(t.Context(), ops, &preview)
	if err != nil || !slices.Equal(result.Steps[0].Warnings, preview.Steps[0].Warnings) ||
		!slices.Equal(result.Steps[1].Warnings, preview.Steps[1].Warnings) {
		t.Fatalf("commit: %+v, %v", result, err)
	}
	f.assertWrites(t, "CreateVlanAndWait:100", "TaggedVLAN_Add:100", "TaggedVLAN_Mod:42")
}

func TestVLANChangeSetRejectsStalePreview(t *testing.T) {
	for _, stale := range []string{"device", "bootloader", "object ID", "configuration", "draft", "bindings"} {
		t.Run(stale, func(t *testing.T) {
			f, c := newChangeSetFixture(t)
			ops := fixtureVLANOperations()
			preview, err := c.PreviewVLANChangeSet(t.Context(), ops)
			if err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			switch stale {
			case "device":
				f.mac = "02-00-00-00-00-02"
			case "bootloader":
				f.boot = "unqualified"
			case "object ID":
				f.oid = "1.3.6.1.4.1.28866.3.9"
			case "configuration":
				f.names[42] = "External"
			case "draft":
				ops[1].Mutation.Intent.Name = "Edited"
			case "bindings":
				f.bound = "43"
			}
			f.mu.Unlock()
			result, err := c.CommitVLANChangeSet(t.Context(), ops, &preview)
			want := ErrConflict
			if stale == "bootloader" || stale == "object ID" {
				want = ErrUnsupportedProfile
			}
			if !errors.Is(err, want) || result.Attempted {
				t.Fatalf("stale commit: %+v, %v; want %v", result, err, want)
			}
			f.assertWrites(t)
		})
	}
}

func TestVLANChangeSetReportsPartialAndUncertainResults(t *testing.T) {
	for _, fault := range []string{"drift", "unchanged readback", "unreadable readback", "unexpected PVID"} {
		t.Run(fault, func(t *testing.T) {
			f, c := newChangeSetFixture(t)
			f.fault = fault
			ops := append(fixtureVLANOperations(), changeset.Operation[VLANChange]{
				Step: 10, Mutation: VLANChange{Action: "delete", Intent: VLANIntent{ID: 43}},
			})
			result, err := c.CommitVLANChangeSet(t.Context(), ops, nil)
			var attempted *AttemptedError
			if !errors.As(err, &attempted) || !result.Attempted || result.Steps[0].Status != "verified" ||
				result.Steps[0].Persistence == nil || result.Steps[0].Persistence.SaveMode != "separate_save" ||
				result.Steps[2].Status != "not_attempted" {
				t.Fatalf("commit: %+v, %v", result, err)
			}
			if fault == "drift" {
				if result.Steps[1].Status != "failed_before_write" || result.Steps[1].Persistence != nil {
					t.Fatalf("failed step: %+v", result.Steps[1])
				}
				f.assertWrites(t, "CreateVlanAndWait:100", "TaggedVLAN_Add:100")
				return
			}
			if result.Steps[1].Status != "uncertain" || result.Steps[1].Persistence == nil || result.Steps[1].After != nil {
				t.Fatalf("uncertain step: %+v", result.Steps[1])
			}
			f.assertWrites(t, "CreateVlanAndWait:100", "TaggedVLAN_Add:100", "TaggedVLAN_Mod:42")
		})
	}
}

func TestVLANChangeSetStopsBetweenReserveAndActivate(t *testing.T) {
	f, c := newChangeSetFixture(t)
	f.fault = "reservation drift"
	result, err := c.CommitVLANChangeSet(t.Context(), fixtureVLANOperations(), nil)
	var attempted *AttemptedError
	if !errors.As(err, &attempted) || !result.Attempted || result.Steps[0].Status != "uncertain" ||
		result.Steps[0].Persistence == nil || result.Steps[1].Status != "not_attempted" {
		t.Fatalf("commit after invisible reservation: %+v, %v", result, err)
	}
	f.assertWrites(t, "CreateVlanAndWait:100")
}

func TestVLANChangeSetSharesOneShotLock(t *testing.T) {
	f, c := newChangeSetFixture(t)
	other, err := New(Config{Host: c.origin.String(), AllowHTTP: true, Username: "fixture", Password: "test-only"})
	if err != nil {
		t.Fatal(err)
	}
	pause, resume := make(chan struct{}), make(chan struct{})
	f.pause, f.resume = pause, resume
	defer close(resume)
	done := make(chan error, 1)
	go func() {
		_, err := c.CommitVLANChangeSet(t.Context(), fixtureVLANOperations(), nil)
		done <- err
	}()
	select {
	case <-pause:
	case err := <-done:
		t.Fatalf("commit stopped before the second edit: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("commit did not reach the second edit")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = other.ChangeVLAN(ctx, VLANIntent{ID: 43, Name: "Concurrent"}, "update", true)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("concurrent one-shot write: %v", err)
	}
	resume <- struct{}{}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	f.assertWrites(t, "CreateVlanAndWait:100", "TaggedVLAN_Add:100", "TaggedVLAN_Mod:42")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.logins != 1 {
		t.Fatalf("native logins = %d, want one for the entire commit", f.logins)
	}
}

func TestVLANChangeSetDiscoveryAndVerifiedOnly(t *testing.T) {
	f, client := newChangeSetFixture(t)
	credentials := func() (string, string, error) { return "fixture", "test-only", nil }
	_, info, err := Discover(t.Context(), client.origin.String(), true, credentials)
	if err != nil || !info.VLANChangeSet {
		t.Fatalf("exact change-set discovery: %+v, %v", info, err)
	}
	ctx := webmgmt.WithVerifiedOnly(t.Context())
	verified, info, err := Discover(ctx, client.origin.String(), true, credentials)
	if err != nil || info.VLANChangeSet || info.WriteUIError != nil || info.Draft {
		t.Fatalf("verified-only discovery: %+v, %v", info, err)
	}
	if _, err := verified.CommitVLANChangeSet(t.Context(), fixtureVLANOperations(), nil); !errors.Is(err, ErrUnsupportedProfile) {
		t.Fatalf("verified client commit: %v", err)
	}
	f.assertWrites(t)
}

func fixtureVLANOperations() []changeset.Operation[VLANChange] {
	return []changeset.Operation[VLANChange]{
		{Step: 3, Mutation: VLANChange{Action: "create", Intent: VLANIntent{ID: 100, Name: "Created", Tagged: new([]int{8})}}},
		{Step: 6, Mutation: VLANChange{Action: "update", Intent: VLANIntent{ID: 42, Name: "Renamed"}}},
	}
}

type changeSetFixture struct {
	mu                    sync.Mutex
	key                   []byte
	oid, boot, mac, bound string
	names, egress         map[int]string
	pvid, fault           string
	writes                []string
	logins                int
	reserved              bool
	afterFirstRead        bool
	pause                 chan struct{}
	resume                <-chan struct{}
	bootFixture           *configBootFixture
	ntpFixture            *ntpRPCFixture
	ntpAssetStatus        int
	ipv4Fixture           *managementIPv4RPCFixture
}

func newChangeSetFixture(t *testing.T) (*changeSetFixture, *Client) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	f := &changeSetFixture{
		key: pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}),
		oid: "1.3.6.1.4.1.28866.3.8", boot: "2.00.001", mac: "02-00-00-00-00-01", bound: "1",
		names:  map[int]string{1: "Default", 42: "Existing", 43: "Unrelated"},
		egress: map[int]string{1: "ff:ff:ff:f0:00:00:00:00", 42: "00:00:00:80:00:00:00:00", 43: "00:00:00:00:00:00:00:00"},
		pvid:   "1",
	}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	client, err := New(Config{Host: server.URL, AllowHTTP: true, Username: "fixture", Password: "test-only"})
	if err != nil {
		t.Fatal(err)
	}
	return f, client
}

func (f *changeSetFixture) assertWrites(t *testing.T, want ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.writes, want) {
		t.Fatalf("BatchPost calls = %v, want %v", f.writes, want)
	}
}

func (f *changeSetFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(result any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]int{"code": 0}, "result": result})
	}
	if f.ipv4Fixture != nil && f.ipv4Fixture.serve(w, r, reply) {
		return
	}
	switch r.URL.Path {
	case keyPath:
		_, _ = w.Write(f.key)
	case loginPath:
		f.logins++
		_, _ = io.WriteString(w, `{"error":{"code":0},"gambit":"fixture-token"}`)
	case "/wmi/logout":
		_, _ = io.WriteString(w, "OK")
	case "/main.html":
		if f.afterFirstRead && f.pause != nil {
			close(f.pause)
			f.pause = nil
			<-f.resume
		}
		_, _ = io.WriteString(w, `<script src="/static/js/app.d38fe595.gzip.js"></script>`)
		if f.ntpAssetStatus != 0 {
			_, _ = io.WriteString(w, `"chunk-1467741d":"bcb9ec04"`)
		}
	case ntpAsset:
		if f.ntpAssetStatus != http.StatusOK {
			http.Error(w, "fixture UI asset unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "wrong System Time asset")
	case "/iss1.conf":
		image := make([]byte, 56)
		copy(image, Model)
		copy(image[48:], "CKSUM:\x1c\x25")
		_, _ = w.Write(image)
	case "/iss/specific/phyInfEntry.js":
		rows := make([]map[string]string, PortCount)
		for i := range rows {
			media := "1"
			if i >= 24 {
				media = "2"
			}
			rows[i] = map[string]string{"phyInfIndex": strconv.Itoa(i + 1), "phyInfMediaType": media,
				"phyInfAdminStatus": "1", "phyInfLinkStatus": "2", "phyInfportDescription": ""}
		}
		reply(rows)
	case rpcPath:
		body, _ := io.ReadAll(r.Body)
		form, err := url.ParseQuery(string(body))
		var rpc struct {
			Method string
			Params json.RawMessage
		}
		if err != nil || form.Get("Gambit") != "fixture-token" ||
			json.Unmarshal([]byte(form.Get("RPC")), &rpc) != nil {
			http.Error(w, "invalid RPC", http.StatusBadRequest)
			return
		}
		var template struct{ Template string }
		switch {
		case rpc.Method == "CommonGet" && json.Unmarshal(rpc.Params, &template) == nil:
			if result := f.read(template.Template); result != nil {
				reply(result)
				if template.Template == "laPortChannelEntry" && len(f.writes) == 2 && !f.afterFirstRead {
					f.afterFirstRead = true
					if f.fault == "drift" {
						f.names[43] = "External"
					}
				}
				return
			}
		case rpc.Method == "BatchPost" && f.ntpFixture != nil:
			f.ntpFixture.edit(w, rpc.Params, reply)
			return
		case rpc.Method == "BatchPost" && f.write(rpc.Params):
			reply(nil)
			return
		case f.bootFixture != nil && f.bootFixture.handle(rpc.Method, rpc.Params, reply):
			return
		}
		http.Error(w, "unhandled RPC", http.StatusBadRequest)
	default:
		http.NotFound(w, r)
	}
}

func (f *changeSetFixture) read(template string) any {
	if f.ntpFixture != nil {
		if state := f.ntpFixture.read(template); state != nil {
			return state
		}
	}
	if f.bootFixture != nil {
		if state := f.bootFixture.read(template); state != nil {
			return state
		}
	}
	switch template {
	case "sysSystemInfo":
		return map[string]string{"sysInfoDescr": Model, "sysInfoFirmwareVersion": Firmware,
			"sysInfoBootloaderVersion": f.boot, "sysInfoObjectID": f.oid}
	case "sysSystemCtrl":
		return map[string]string{"systemSwitchBaseMacAddress": f.mac}
	case "sysConfig":
		return map[string]int{"configCurrStartUpConfigID": 1, "configStartUpConfigID": 2}
	case "multiIfMainEntry":
		return []map[string]string{{"multiIfIpBindVlanId": f.bound}}
	case "dot1qVlanStaticEntry":
		if f.fault == "unreadable readback" && len(f.writes) == 3 {
			return nil
		}
		rows := make([]map[string]string, 0, len(f.names))
		for _, id := range []int{1, 42, 43, 100} {
			if name, exists := f.names[id]; exists {
				untagged := "00:00:00:00:00:00:00:00"
				if id == 1 {
					untagged = f.egress[1]
				}
				if id == 42 && f.pvid == "42" {
					untagged = f.egress[42]
				}
				rows = append(rows, map[string]string{"Count": strconv.Itoa(len(f.names)),
					"dot1qVlanStaticVlanId": strconv.Itoa(id), "dot1qVlanStaticName": name,
					"dot1qVlanStaticEgressPorts": f.egress[id], "dot1qVlanStaticUntaggedPorts": untagged})
			}
		}
		return rows
	case "dot1qPortVlanEntry":
		rows := make([]map[string]string, PortCount)
		for i := range rows {
			pvid := "1"
			if i == 24 {
				pvid = f.pvid
			}
			if i == 7 && f.fault == "unexpected PVID" && len(f.writes) == 3 {
				pvid = "100"
			}
			rows[i] = map[string]string{"dot1qPortIndex": strconv.Itoa(i + 1), "dot1qPvid": pvid,
				"dot1qPortAcceptableFrameTypes": "1", "dot1qPortIngressFiltering": "1"}
		}
		return rows
	case "laPortChannelEntry":
		rows := make([]map[string]string, stockLAGCount)
		for i := range rows {
			rows[i] = map[string]string{"laPortChannelIfIndex": strconv.Itoa(PortCount + i + 1),
				"laPortChannelMemberList": "00:00:00:00:00:00:00:00", "laPortChannelMode": "4"}
		}
		return rows
	}
	return nil
}

func (f *changeSetFixture) write(raw json.RawMessage) bool {
	var rows []map[string]string
	var row map[string]string
	array := json.Unmarshal(raw, &rows) == nil && len(rows) == 1
	if array {
		row = rows[0]
	} else if json.Unmarshal(raw, &row) != nil {
		return false
	}
	action, id := row["FuncName"], row["dot1qVlanStaticVlanId"]
	f.writes = append(f.writes, fmt.Sprintf("%s:%s", action, id))
	switch action {
	case "CreateVlanAndWait":
		if !array || f.reserved || id != "100" || len(row) != 2 {
			return false
		}
		f.reserved = true
		if f.fault == "reservation drift" {
			f.bound = "100"
		}
	case "TaggedVLAN_Add":
		bitmap := row["dot1qVlanStaticEgressPorts"]
		if !array || !f.reserved || id != "100" || row["dot1qVlanStaticName"] != "Created" ||
			(bitmap != "0100000000000000" && bitmap != "0000010000000000") ||
			row["dot1qVlanStaticUntaggedPorts"] != "0000000000000000" || len(row) != 5 {
			return false
		}
		f.names[100], f.egress[100] = "Created", fixtureReadBitmap(bitmap)
	case "TaggedVLAN_Mod":
		bitmap := row["dot1qVlanStaticEgressPorts"]
		if !array || id != "42" || (bitmap != "0000008000000000" && bitmap != "0000000000000000") ||
			row["dot1qVlanStaticUntaggedPorts"] != "0000000000000000" || len(row) != 5 {
			return false
		}
		if f.fault != "unchanged readback" {
			f.names[42], f.egress[42] = row["dot1qVlanStaticName"], fixtureReadBitmap(bitmap)
		}
	case "TaggedVLAN_Del":
		if array || !reflect.DeepEqual(row, map[string]string{"FuncName": "TaggedVLAN_Del", "dot1qVlanStaticVlanId": "100"}) {
			return false
		}
		delete(f.names, 100)
	default:
		return false
	}
	return true
}

func fixtureReadBitmap(bitmap string) string {
	octets := make([]string, 8)
	for i := range octets {
		octets[i] = bitmap[2*i : 2*i+2]
	}
	return strings.Join(octets, ":")
}
