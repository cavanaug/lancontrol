package trendnetrpc

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestTEG3284WSConfigurationBootSelection(t *testing.T) {
	for _, tc := range []struct {
		name, target, next, status string
		ignoreWrite                bool
		changeOther                bool
		want                       error
	}{
		{name: "select", target: "config2", next: "1", status: "0"},
		{name: "select current for next boot", target: "config1", next: "2", status: "0"},
		{name: "no-op", target: "config2", next: "2", status: "0"},
		{name: "transfer in progress", target: "config2", next: "1", status: "3", want: ErrConflict},
		{name: "unchanged readback", target: "config2", next: "1", status: "0", ignoreWrite: true},
		{name: "firmware selector changed too", target: "config2", next: "1", status: "0", changeOther: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, client := newChangeSetFixture(t)
			state := &configBootFixture{t: t, next: tc.next, status: tc.status, nextImage: "1",
				ignoreWrite: tc.ignoreWrite, changeOther: tc.changeOther}
			f.mu.Lock()
			f.bootFixture = state
			f.mu.Unlock()
			before, err := client.ConfigurationBoot(t.Context())
			if err != nil || before.Current != "config1" || before.NextBoot != "config"+tc.next {
				t.Fatalf("read configuration slots: %+v, %v", before, err)
			}
			intent := &switches.BootSelection{NextBoot: tc.target}
			preview, err := client.SelectConfigurationBoot(t.Context(), intent, "update", false)
			if !errors.Is(err, tc.want) || (err == nil && preview.Changed != (tc.target != before.NextBoot)) {
				t.Fatalf("preview: %+v, %v", preview, err)
			}
			f.mu.Lock()
			writes := state.writes
			f.mu.Unlock()
			if writes != 0 {
				t.Fatal("preview made a native write")
			}
			result, err := client.SelectConfigurationBoot(t.Context(), intent, "update", true)
			var uncertain *AttemptedError
			if tc.ignoreWrite || tc.changeOther {
				if !errors.As(err, &uncertain) {
					t.Fatalf("missing uncertain outcome: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("apply: %+v, %v", result, err)
			}
			if err == nil {
				actual, err := client.ConfigurationBoot(t.Context())
				if err != nil || actual.Current != "config1" || actual.NextBoot != tc.target || !reflect.DeepEqual(result.After, actual) {
					t.Fatalf("readback: %+v, %v", actual, err)
				}
			}
		})
	}
}

func TestTEG3284WSFirmwareBootSelection(t *testing.T) {
	f, client := newChangeSetFixture(t)
	state := &configBootFixture{t: t, next: "2", status: "0", nextImage: "1"}
	f.mu.Lock()
	f.bootFixture = state
	f.mu.Unlock()
	before, err := client.FirmwareBoot(t.Context())
	if err != nil || before.Current != "image1" || before.NextBoot != "image1" || len(before.Images) != 2 {
		t.Fatalf("firmware inventory: %+v, %v", before, err)
	}
	intent := &switches.BootSelection{NextBoot: "image2"}
	preview, err := client.SelectFirmwareBoot(t.Context(), intent, "update", false)
	if err != nil || !preview.Changed {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	f.mu.Lock()
	writes := state.writes
	f.mu.Unlock()
	if writes != 0 {
		t.Fatal("preview made a native write")
	}
	result, err := client.SelectFirmwareBoot(t.Context(), intent, "update", true)
	if err != nil || !result.Changed {
		t.Fatalf("select image: %+v, %v", result, err)
	}
	actual, err := client.FirmwareBoot(t.Context())
	if err != nil || actual.Current != "image1" || actual.NextBoot != "image2" || !reflect.DeepEqual(result.After, actual) {
		t.Fatalf("firmware readback: %+v, %v", actual, err)
	}
	config, err := client.ConfigurationBoot(t.Context())
	if err != nil || config.Current != "config1" || config.NextBoot != "config2" {
		t.Fatalf("firmware selection altered configuration selection: %+v, %v", config, err)
	}
}

func TestTEG3284WSFirmwareBootDetectsConfigurationDrift(t *testing.T) {
	f, client := newChangeSetFixture(t)
	f.mu.Lock()
	f.bootFixture = &configBootFixture{t: t, next: "1", status: "0", nextImage: "1", changeOther: true}
	f.mu.Unlock()
	_, err := client.SelectFirmwareBoot(t.Context(), &switches.BootSelection{NextBoot: "image2"}, "update", true)
	var uncertain *AttemptedError
	if !errors.As(err, &uncertain) {
		t.Fatalf("apply with changed configuration selector: got %v, want an uncertain outcome", err)
	}
}

type configBootFixture struct {
	t                       *testing.T
	next, status, nextImage string
	ignoreWrite             bool
	changeOther             bool
	writes                  int
}

func (f *configBootFixture) read(template string) any {
	switch template {
	case "sysConfig":
		return map[string]string{"configCurrStartUpConfigID": "1", "configStartUpConfigID": f.next, "configOperStatus": f.status}
	case "sysFW":
		return map[string]string{"fwDlOperStatus": "0", "fwActualBootImageId": "1", "fwNextBootImageId": f.nextImage}
	case "fwInfoEntry":
		return []map[string]string{{"fwInfoImageID": "1", "fwInfoVersion": "1.00.003"}, {"fwInfoImageID": "2", "fwInfoVersion": "1.00.002"}}
	default:
		return nil
	}
}

func (f *configBootFixture) handle(method string, raw json.RawMessage, reply func(any)) bool {
	if method != "CommonSet" {
		return false
	}
	var form map[string]string
	if err := json.Unmarshal(raw, &form); err != nil || len(form) != 2 {
		f.t.Errorf("unexpected boot selection form: %s", raw)
		return false
	}
	var nativeID string
	var destination *string
	switch form["Template"] {
	case "sysConfig":
		nativeID, destination = form["configStartUpConfigID"], &f.next
	case "sysFW":
		nativeID, destination = form["fwNextBootImageId"], &f.nextImage
	}
	if destination == nil || (nativeID != "1" && nativeID != "2") {
		f.t.Errorf("unexpected boot selection form: %s", raw)
		return false
	}
	f.writes++
	if !f.ignoreWrite {
		*destination = nativeID
	}
	if f.changeOther {
		switch form["Template"] {
		case "sysConfig":
			f.nextImage = "2"
		case "sysFW":
			f.next = "2"
		}
	}
	reply(nil)
	return true
}
