package trendnetrpc

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestTEG3284WSStartupSave(t *testing.T) {
	for _, tc := range []struct {
		name, fault    string
		want           error
		uncertain      bool
		targets, saves int
	}{
		{name: "fresh progress", targets: 1, saves: 1},
		{name: "fast save with changed persisted membership", fault: "fast", targets: 1, saves: 1},
		{name: "stale success", fault: "stale", uncertain: true, targets: 1, saves: 1},
		{name: "wrong boot slot before save", fault: "different next slot", want: ErrConflict},
		{name: "active transfer", fault: "busy", want: ErrConflict},
		{name: "wrong operation target", fault: "wrong target", uncertain: true, targets: 1},
		{name: "wrong boot slot after save", fault: "changed slot", uncertain: true, targets: 1, saves: 1},
		{name: "wrong persisted PVID", fault: "wrong PVID", uncertain: true, targets: 1, saves: 1},
		{name: "missing persisted VLAN", fault: "missing VLAN", uncertain: true, targets: 1, saves: 1},
		{name: "lost save acknowledgment", fault: "lost acknowledgment", uncertain: true, targets: 1, saves: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newStartupSaveFixture(t, tc.fault)
			saver, ok := any(c).(switches.StartupSaver)
			if !ok {
				t.Fatal("TRENDnet RPC client does not expose startup save")
			}
			ctx := t.Context()
			if tc.fault == "stale" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 750*time.Millisecond)
				defer cancel()
			}
			result, err := saver.SaveStartup(ctx)
			var attemptedWrite *AttemptedError
			switch {
			case tc.uncertain:
				if !errors.As(err, &attemptedWrite) || result.Slot != "" {
					t.Fatalf("expected an uncertain outcome: %+v, %v", result, err)
				}
			case tc.want != nil:
				if !errors.Is(err, tc.want) || errors.As(err, &attemptedWrite) {
					t.Fatalf("expected a preflight rejection: %+v, %v", result, err)
				}
			default:
				if err != nil || result.Slot != "config2" ||
					!slices.Equal(result.VerifiedResources, []string{"physical_vlan_membership", "physical_port_pvids"}) {
					t.Fatalf("startup save: %+v, %v", result, err)
				}
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.targets != tc.targets || f.saves != tc.saves {
				t.Fatalf("native target and save calls = %d, %d; want %d, %d", f.targets, f.saves, tc.targets, tc.saves)
			}
			if err == nil && f.downloads < 2 {
				t.Fatal("save succeeded without downloading the selected startup image before and after")
			}
			if tc.fault == "stale" && f.downloads != 1 {
				t.Fatal("downloaded an already-matching image on stale success; backup and save share operation status")
			}
		})
	}
}

func TestTEG3284WSStartupSaveVerifiedOnly(t *testing.T) {
	f, direct := newStartupSaveFixture(t, "fast")
	ctx := webmgmt.WithVerifiedOnly(t.Context())
	c, info, err := Discover(ctx, direct.origin.String(), true, func() (string, string, error) {
		return "fixture", "test-only", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.DualBoot {
		t.Fatal("verified-only discovery advertised the fixture-only boot selectors")
	}
	available, ok := any(c).(interface{ StartupSaveAvailable() bool })
	if !ok || !available.StartupSaveAvailable() {
		t.Fatal("verified-only discovery did not advertise the qualified startup save")
	}
	result, err := c.SaveStartup(ctx)
	if err != nil || result.Slot != "config2" {
		t.Fatalf("verified-only save: %+v, %v", result, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.targets != 1 || f.saves != 1 {
		t.Fatalf("verified-only save submitted target %d times and save %d times", f.targets, f.saves)
	}
}

func TestTEG3284WSReadsSavedConfiguration(t *testing.T) {
	for _, tc := range []struct {
		fault     string
		downloads int
		wantErr   error
	}{
		{fault: "fast", downloads: 1},
		{fault: "different next slot", wantErr: ErrUnsupportedProfile},
		{fault: "busy", wantErr: ErrConflict},
		{fault: "read slot changes", downloads: 1, wantErr: ErrConflict},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			f, direct := newStartupSaveFixture(t, tc.fault)
			ctx := webmgmt.WithVerifiedOnly(t.Context())
			c, _, err := Discover(ctx, direct.origin.String(), true, func() (string, string, error) {
				return "fixture", "test-only", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			reader, ok := any(c).(switches.StartupConfigReader)
			if !ok {
				t.Fatal("missing saved configuration reader")
			}
			saved, err := reader.StartupConfig(ctx)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("startup read returned %v; want %v", err, tc.wantErr)
			}
			if err == nil && (saved.Slot != "config2" ||
				!slices.ContainsFunc(saved.VLANs, func(vlan switches.VLAN) bool {
					return vlan.ID == 1 && len(vlan.Untagged) == PortCount
				}) ||
				!slices.ContainsFunc(saved.VLANs, func(vlan switches.VLAN) bool {
					return vlan.ID == 42 && vlan.Name == "" && len(vlan.Tagged) == 0
				})) {
				t.Errorf("incorrect saved VLAN state: %+v", saved)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.targets != 0 || f.saves != 0 || f.downloads != tc.downloads {
				t.Errorf("startup read selected %d targets, saved %d times, and downloaded %d images; want 0, 0, %d",
					f.targets, f.saves, f.downloads, tc.downloads)
			}
		})
	}
}

type startupSaveFixture struct {
	mu                    sync.Mutex
	base                  *changeSetFixture
	t                     *testing.T
	fault, target         string
	targets, saves, polls int
	downloads             int
}

func newStartupSaveFixture(t *testing.T, fault string) (*startupSaveFixture, *Client) {
	t.Helper()
	base, _ := newChangeSetFixture(t)
	f := &startupSaveFixture{base: base, t: t, fault: fault, target: "1"}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	c, err := New(Config{Host: server.URL, AllowHTTP: true, Username: "fixture", Password: "test-only"})
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

func (f *startupSaveFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, "/iss") && strings.HasSuffix(r.URL.Path, ".conf") {
		if r.URL.Path != "/iss2.conf" || !strings.Contains(r.URL.RawQuery, "Gambit=fixture-token") {
			f.t.Errorf("unexpected startup image request: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		f.downloads++
		_, _ = w.Write(syntheticStartupImage(f.fault, f.saves != 0))
		return
	}
	if r.URL.Path != rpcPath {
		f.base.ServeHTTP(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	form, _ := parseStartupFixtureRPC(body)
	switch {
	case form.method == "CommonGet" && form.params["Template"] == "sysConfig":
		next, status := "2", "1"
		if f.fault == "different next slot" || f.fault == "changed slot" && f.saves != 0 ||
			f.fault == "read slot changes" && f.downloads != 0 {
			next = "1"
		}
		if f.fault == "busy" {
			status = "4"
		}
		if f.saves != 0 {
			f.polls++
			if f.polls == 1 && f.fault != "stale" && f.fault != "fast" {
				status = "3"
			}
		}
		f.reply(w, map[string]string{"configCurrStartUpConfigID": "2", "configStartUpConfigID": next,
			"configOperConfigID": f.target, "configOperStatus": status})
	case form.method == "CommonGet" && form.params["Template"] == "sysFW":
		f.reply(w, map[string]string{"fwDlOperStatus": "0", "fwActualBootImageId": "1", "fwNextBootImageId": "1"})
	case form.method == "CommonSet" && form.params["Template"] == "sysConfig":
		switch {
		case len(form.params) == 2 && form.params["configOperConfigID"] == "2":
			f.targets++
			if f.fault != "wrong target" {
				f.target = "2"
			}
		case len(form.params) == 2 && form.params["configOper"] == "3" && f.target == "2":
			f.saves++
			if f.fault == "lost acknowledgment" {
				http.Error(w, "fixture response lost", http.StatusServiceUnavailable)
				return
			}
		default:
			f.t.Errorf("unexpected startup save form: %+v", form.params)
			http.Error(w, "unexpected form", http.StatusBadRequest)
			return
		}
		f.reply(w, nil)
	default:
		f.base.ServeHTTP(w, r)
	}
}

type startupFixtureRPC struct {
	method string
	params map[string]string
}

func parseStartupFixtureRPC(body []byte) (startupFixtureRPC, error) {
	values, err := url.ParseQuery(string(body))
	if err != nil {
		return startupFixtureRPC{}, err
	}
	var rpc struct {
		Method string
		Params map[string]string
	}
	err = json.Unmarshal([]byte(values.Get("RPC")), &rpc)
	return startupFixtureRPC{method: rpc.Method, params: rpc.Params}, err
}

func (f *startupSaveFixture) reply(w http.ResponseWriter, result any) {
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]int{"code": 0}, "result": result})
}

func syntheticStartupImage(fault string, after bool) []byte {
	image := make([]byte, 48)
	copy(image, Model)
	body := bytes.NewBuffer(image)
	body.WriteString("Synthetic startup fixture\n@ 101\t1.3.6.1.2.1.17.7.1.4.3.1\n")
	for _, vid := range []int{1, 42, 43} {
		if vid == 43 && after && fault == "missing VLAN" {
			continue
		}
		var egress, untagged [8]byte
		switch {
		case vid == 1:
			egress = [8]byte{0xff, 0xff, 0xff, 0xf0}
			untagged = egress
		case vid == 42 && (fault != "fast" || after):
			egress[3] = 0x80
		}
		fmt.Fprintf(body, "1\t.5.%d\t 2\t5\n", vid)
		fmt.Fprintf(body, "2\t.1.%d\t 4\t   7\tFixture\n", vid)
		fmt.Fprintf(body, "2\t.2.%d\t 4\t   8\t%s\n", vid, egress[:])
		fmt.Fprintf(body, "2\t.4.%d\t 4\t   8\t%s\n", vid, untagged[:])
		fmt.Fprintf(body, "2\t.5.%d\t 2\t1\n", vid)
	}
	body.WriteString("@ 102\t1.3.6.1.2.1.17.7.1.4.5.1\n")
	for port := 1; port <= PortCount; port++ {
		pvid := 1
		if fault == "wrong PVID" && after && port == 25 {
			pvid = 42
		}
		fmt.Fprintf(body, "2\t.1.%d\t 66\t%s\n", port, strconv.Itoa(pvid))
	}
	body.WriteString("CKSUM:")
	// Match the existing driver's non-cryptographic image integrity check.
	var sum uint32
	for i, b := range body.Bytes()[48:] {
		sum += uint32(b) << (8 * (1 - i%2))
	}
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	return binary.BigEndian.AppendUint16(body.Bytes(), ^uint16(sum))
}
