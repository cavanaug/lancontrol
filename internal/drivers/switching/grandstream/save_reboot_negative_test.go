package grandstream

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestRebootNegativePathsFailUncertain(t *testing.T) {
	origWindow, origAttempt, origPoll := rebootVerifyWindow, rebootAttemptTimeout, rebootPollInterval
	t.Cleanup(func() {
		rebootVerifyWindow, rebootAttemptTimeout, rebootPollInterval = origWindow, origAttempt, origPoll
	})
	rebootVerifyWindow = 180 * time.Millisecond
	rebootAttemptTimeout = 60 * time.Millisecond
	rebootPollInterval = 15 * time.Millisecond

	cases := []struct {
		name     string
		postHook func(f *gwnFixture, offline *atomic.Bool)
	}{
		{
			name: "unchanged boot evidence (uptime does not reset)",
			postHook: func(f *gwnFixture, _ *atomic.Bool) {
				f.mu.Lock()
				f.uptime = 5000
				f.rebootUptime = 5000
				f.mu.Unlock()
			},
		},
		{
			name: "wrong MAC identity on reconnect",
			postHook: func(f *gwnFixture, _ *atomic.Bool) {
				f.mu.Lock()
				f.uptime = 5
				f.mac = "02:00:00:de:ad:01"
				f.mu.Unlock()
			},
		},
		{
			name: "wrong serial identity on reconnect",
			postHook: func(f *gwnFixture, _ *atomic.Bool) {
				f.mu.Lock()
				f.uptime = 5
				f.serial = "WRONG-SERIAL"
				f.mu.Unlock()
			},
		},
		{
			name: "timeout waiting for switch to return",
			postHook: func(_ *gwnFixture, offline *atomic.Bool) {
				offline.Store(true)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			f.uptime = 4000
			f.rebootUptime = 5
			var offline atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if offline.Load() {
					http.Error(w, "offline", http.StatusServiceUnavailable)
					return
				}
				f.ServeHTTP(w, r)
				if r.URL.Path == setCGIPath && r.URL.Query().Get("cmd") == "reboot" {
					tc.postHook(f, &offline)
				}
			}))
			defer srv.Close()

			conn, err := Connect(t.Context(), srv.URL, true, func(bool) (string, string, error) {
				return f.user, f.pass, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			if _, err := conn.Reboot.Reboot(t.Context()); !errors.Is(err, switches.ErrApplyUncertain) {
				t.Fatalf("%s: got %v, want ErrApplyUncertain", tc.name, err)
			}
		})
	}
}

func TestStartupSaveAndProfileGatingNegativePaths(t *testing.T) {
	// Verify 1.0.7.129 keeps StartupConfigRead and StartupSave unbound because
	// get_cfgfile exports running configuration on 1.0.7.128+.
	f129 := newFixture()
	f129.sysVer = "1.0.7.129"
	srv129 := httptest.NewServer(f129)
	defer srv129.Close()

	conn129, err := Connect(t.Context(), srv129.URL, true, func(bool) (string, string, error) {
		return f129.user, f129.pass, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn129.Close()
	if conn129.StartupConfigRead != nil || conn129.StartupSave != nil {
		t.Fatalf("1.0.7.129 must leave StartupConfigRead/StartupSave unbound, got %v/%v",
			conn129.StartupConfigRead, conn129.StartupSave)
	}
	if conn129.ManagementWebRead == nil || conn129.ManagementWebWrite != nil {
		t.Fatalf("1.0.7.129 must bind read-only ManagementWebRead only")
	}
	web, err := conn129.ManagementWebRead.ManagementWeb(t.Context())
	if err != nil || web.IdleTimeoutMinutes != 1 {
		t.Fatalf("ManagementWeb on 1.0.7.129 = %+v, err=%v", web, err)
	}

	// Corrupt header and 1.0.7.128+ running-config header (0x24...) must both be rejected by decodeCfgFile.
	if _, err := decodeCfgFile([]byte("not-a-valid-gwn-header"), profiles[0]); err == nil {
		t.Fatal("decodeCfgFile accepted corrupt header, want error")
	}
	header128Plus := []byte{0x24, 0xce, 0x8a, 0xf4, 0x01, 'G', 'W', 'N', '7', '7', '2', '1', 'P', 0, 0, 0}
	if _, err := decodeCfgFile(header128Plus, profiles[0]); err == nil {
		t.Fatal("decodeCfgFile accepted 1.0.7.128+ running-config header as saved flash, want error")
	}
}
