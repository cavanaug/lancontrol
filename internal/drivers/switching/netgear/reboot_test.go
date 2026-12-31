package netgear

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestGS308TNormalReboot(t *testing.T) {
	for _, tc := range []struct {
		name, boot, beforeMAC, afterMAC, afterSerial string
		verifiedOnly, locked, noBoot, olderBoot      bool
		temporarilyOffline                           bool
		failedResponse                               bool
		wantErr                                      error
		wantPosts                                    int
	}{
		{name: "verified fresh boot", wantPosts: 1},
		{name: "verified despite failed response", failedResponse: true, wantPosts: 1},
		{name: "retries readback after temporary outage", temporarilyOffline: true, wantPosts: 1},
		{name: "different MAC after reboot", afterMAC: "02:00:00:00:00:09", wantPosts: 1, wantErr: switches.ErrApplyUncertain},
		{name: "missing serial after reboot", afterSerial: "missing", wantPosts: 1, wantErr: switches.ErrApplyUncertain},
		{name: "changed MAC before submission", beforeMAC: "02:00:00:00:00:09", wantErr: switches.ErrConflict},
		{name: "another configuration change holds the lock", locked: true, wantErr: switches.ErrConflict},
		{name: "acknowledged but unchanged uptime", noBoot: true, wantPosts: 1, wantErr: switches.ErrApplyUncertain},
		{name: "lower uptime outside request window", olderBoot: true, wantPosts: 1, wantErr: switches.ErrApplyUncertain},
		{name: "not bound for another bootloader", boot: "1.0.0.2"},
		{name: "verified-only fresh boot", verifiedOnly: true, wantPosts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, err := rsa.GenerateKey(rand.Reader, 1024)
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var generation, posts, systemReads, postBootReads, unavailableProbes int
			const mac = "02:00:00:00:00:08"
			serial := t.Name()
			boot := "1.0.0.1"
			if tc.boot != "" {
				boot = tc.boot
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				command := r.URL.Query().Get("cmd")
				switch r.Method + " " + r.URL.Path + " " + command {
				case "GET /cgi/get.cgi home_login":
					if tc.temporarilyOffline && posts != 0 && unavailableProbes == 0 {
						unavailableProbes++
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					fmt.Fprint(w, `{"data":{"model":"GS308T","title":"NETGEAR GS308T"}}`)
					return
				case "POST /cgi/set.cgi home_loginAuth":
					generation++
					fmt.Fprint(w, `{"authId":42}`)
					return
				case "POST /cgi/set.cgi home_loginStatus":
					session := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("%032d", generation) + "10001" + key.N.Text(16)))
					http.SetCookie(w, &http.Cookie{Name: "fixture-generation", Value: strconv.Itoa(generation), Path: "/"})
					fmt.Fprintf(w, `{"data":{"status":"ok","firstLogin":false,"sess":%q}}`, session)
					return
				}
				cookie, err := r.Cookie("fixture-generation")
				if err != nil || cookie.Value != strconv.Itoa(generation) || r.Header.Get("X-CSRF-XSID") == "" {
					fmt.Fprint(w, `{"logout":true}`)
					return
				}
				switch r.Method + " " + r.URL.Path + " " + command {
				case "GET /cgi/get.cgi home_home":
					fmt.Fprintf(w, `{"data":{"model":"GS308T","sysSN":%q,"xsrf":"fixture-token","ports":[`, serial)
					for _, prefix := range []string{"g", "l"} {
						for i := 1; i <= 8; i++ {
							fmt.Fprintf(w, `{"port":"%s%d"},`, prefix, i)
						}
					}
					fmt.Fprint(w, `{"port":"All"}]}}`)
				case "GET /cgi/get.cgi sys_info":
					systemReads++
					currentMAC, currentSerial := mac, serial
					days, hours := 1, 2
					if posts == 0 && systemReads > 1 && tc.beforeMAC != "" {
						currentMAC = tc.beforeMAC
					}
					if posts != 0 && generation > 1 {
						postBootReads++
						if !tc.noBoot {
							days, hours = 0, 0
						}
						if tc.olderBoot {
							hours = 1
						}
						if tc.afterMAC != "" {
							currentMAC = tc.afterMAC
						}
						if tc.afterSerial == "missing" {
							currentSerial = ""
						}
					}
					fmt.Fprintf(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12","txtBootVer":%q,
						"sysSN":%q,"macAddr":%q,"sysUpTimeDays":%d,"sysUpTimeHours":%d,"sysUpTimeMins":0,"sysUpTimeSecs":0}}`,
						boot, currentSerial, currentMAC, days, hours)
				case "POST /cgi/set.cgi sys_reboot":
					posts++
					body, err := io.ReadAll(r.Body)
					if err != nil || string(body) != `{"_ds=1&reboot=on&xsrf=fixture-token&_de=1":{}}` {
						t.Error("wrong native reboot form")
					}
					if tc.failedResponse {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					fmt.Fprint(w, `{"status":"ok"}`)
				case "POST /cgi/set.cgi home_logout":
					fmt.Fprint(w, `{"status":"ok"}`)
				default:
					t.Errorf("unexpected request: %s %s %s", r.Method, r.URL.Path, command)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			ctx := t.Context()
			if tc.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) { return "", "fixture", nil })
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Session.Close()
			if tc.boot != "" {
				if conn.Reboot != nil {
					t.Fatal("exposed reboot for an unqualified profile")
				}
				return
			}
			if conn.Reboot == nil {
				t.Fatal("missing native reboot service")
			}
			if tc.locked {
				lock, err := lockDeviceWrite(serial)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			}
			timeout := 750 * time.Millisecond
			if tc.temporarilyOffline {
				timeout = 5 * time.Second
			}
			window, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			result, err := conn.Reboot.Reboot(window)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("reboot returned %v; want %v", err, tc.wantErr)
			}
			mu.Lock()
			defer mu.Unlock()
			if posts != tc.wantPosts {
				t.Fatalf("sent %d reboot commands; want %d", posts, tc.wantPosts)
			}
			if tc.wantPosts > 0 && postBootReads == 0 {
				t.Error("reboot performed no freshly authenticated readback")
			}
			if err == nil && result != (switches.RebootResult{UptimeBeforeSeconds: 93600, UptimeAfterSeconds: 0}) {
				t.Errorf("unexpected reboot result: %+v", result)
			}
		})
	}
}
