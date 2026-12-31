package tplink

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func fixtureBackupPayload(model string, totalLen int) []byte {
	if totalLen < minBackupBytes {
		totalLen = minBackupBytes
	}
	buf := make([]byte, totalLen)
	copy(buf[0:4], backupMagic)
	buf[4] = 0x01
	copy(buf[5:9], []byte{192, 0, 2, 10})
	copy(buf[9:13], []byte{255, 255, 255, 0})
	copy(buf[13:17], []byte{192, 0, 2, 1})
	copy(buf[backupModelOffset:], append([]byte(model), 0))
	copy(buf[backupSecondMagic:backupSecondMagic+4], backupMagic)
	return buf
}

func TestTL108ENativeBackup(t *testing.T) {
	validPayload := fixtureBackupPayload("TL-SG108E", 2258)

	for _, tc := range []struct {
		name           string
		verifiedOnly   bool
		status         int
		contentType    string
		disposition    string
		contentLength  string
		body           []byte
		driftMAC       bool
		wantErr        bool
		wantConflict   bool
		wantExactBytes bool
	}{
		{
			name:           "valid export under verified-only",
			verifiedOnly:   true,
			status:         http.StatusOK,
			contentType:    "application/octet-stream; name=config.cfg",
			disposition:    "attachment; filename=config.cfg",
			contentLength:  strconv.Itoa(len(validPayload)),
			body:           validPayload,
			wantExactBytes: true,
		},
		{
			name:           "valid export in default mode",
			verifiedOnly:   false,
			status:         http.StatusOK,
			contentType:    "application/octet-stream; name=config.cfg",
			disposition:    "attachment; filename=config.cfg",
			contentLength:  strconv.Itoa(len(validPayload)),
			body:           validPayload,
			wantExactBytes: true,
		},
		{
			name:         "rejects HTML login page returned with HTTP 200",
			verifiedOnly: true,
			status:       http.StatusOK,
			contentType:  "text/html",
			body:         []byte("<script>\nvar logonInfo = new Array(\n0,\n0,0);\n</script><form id=\"form0\" method=\"post\" name=\"submitForm\" action=\"/logon.cgi\"></form>"),
			wantErr:      true,
		},
		{
			name:         "rejects HTTP 500 error response",
			verifiedOnly: true,
			status:       http.StatusInternalServerError,
			contentType:  "application/octet-stream; name=config.cfg",
			disposition:  "attachment; filename=config.cfg",
			body:         validPayload,
			wantErr:      true,
		},
		{
			name:         "rejects wrong content-type",
			verifiedOnly: true,
			status:       http.StatusOK,
			contentType:  "text/plain",
			disposition:  "attachment; filename=config.cfg",
			body:         validPayload,
			wantErr:      true,
		},
		{
			name:         "rejects missing attachment filename",
			verifiedOnly: true,
			status:       http.StatusOK,
			contentType:  "application/octet-stream",
			disposition:  "inline",
			body:         validPayload,
			wantErr:      true,
		},
		{
			name:          "rejects truncated download (Content-Length mismatch)",
			verifiedOnly:  true,
			status:        http.StatusOK,
			contentType:   "application/octet-stream; name=config.cfg",
			disposition:   "attachment; filename=config.cfg",
			contentLength: strconv.Itoa(len(validPayload) + 100),
			body:          validPayload,
			wantErr:       true,
		},
		{
			name:          "rejects short payload",
			verifiedOnly:  true,
			status:        http.StatusOK,
			contentType:   "application/octet-stream; name=config.cfg",
			disposition:   "attachment; filename=config.cfg",
			contentLength: "16",
			body:          validPayload[:16],
			wantErr:       true,
		},
		{
			name:          "rejects wrong header magic",
			verifiedOnly:  true,
			status:        http.StatusOK,
			contentType:   "application/octet-stream; name=config.cfg",
			disposition:   "attachment; filename=config.cfg",
			contentLength: strconv.Itoa(len(validPayload)),
			body:          append([]byte{0x00, 0x00, 0x00, 0x00}, validPayload[4:]...),
			wantErr:       true,
		},
		{
			name:          "rejects wrong model string in backup header",
			verifiedOnly:  true,
			status:        http.StatusOK,
			contentType:   "application/octet-stream; name=config.cfg",
			disposition:   "attachment; filename=config.cfg",
			contentLength: strconv.Itoa(len(validPayload)),
			body:          fixtureBackupPayload("TL-SG105E", 2258),
			wantErr:       true,
		},
		{
			name:         "rejects identity MAC drift before backup",
			verifiedOnly: true,
			status:       http.StatusOK,
			contentType:  "application/octet-stream; name=config.cfg",
			disposition:  "attachment; filename=config.cfg",
			body:         validPayload,
			driftMAC:     true,
			wantErr:      true,
			wantConflict: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			infoReads := 0
			backupGets := 0
			writes := 0

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.URL.Path {
				case "/":
					fmt.Fprint(w, `<form id="form0" method="post" name="submitForm" action="/logon.cgi"><input name="username"><input name="password">www.tp-link.com</form>`)
				case loginPath:
					fmt.Fprint(w, `<script>var logonInfo = new Array(0, 0, 0);</script>`)
				case identityPath:
					infoReads++
					mac := "02:00:00:10:8e:01"
					if tc.driftMAC && infoReads > 1 {
						mac = "02:00:00:10:8e:99"
					}
					fmt.Fprintf(w, `<script>var info_ds = {descriStr:["TL-SG108E"],macStr:[%q],ipStr:["192.0.2.10"],netmaskStr:["255.255.255.0"],gatewayStr:["192.0.2.1"],firmwareStr:[%q],hardwareStr:["TL-SG108E 4.0"]};</script>`, mac, sg108e.Firmware)
				case backupDownloadPath:
					backupGets++
					if r.Method != http.MethodGet {
						t.Errorf("backup used method %s, want GET", r.Method)
					}
					if r.URL.Query().Get("btnBackup") != "Backup Config" {
						t.Errorf("unexpected backup query %q", r.URL.RawQuery)
					}
					if tc.contentType != "" {
						w.Header().Set("Content-Type", tc.contentType)
					}
					if tc.disposition != "" {
						w.Header().Set("Content-Disposition", tc.disposition)
					}
					if tc.contentLength != "" {
						w.Header().Set("Content-Length", tc.contentLength)
					}
					w.WriteHeader(tc.status)
					_, _ = w.Write(tc.body)
				case logoutPath:
					fmt.Fprint(w, "ok")
				default:
					writes++
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			ctx := context.Background()
			if tc.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) {
				return "admin", "fixture-password", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if conn.Backup == nil {
				t.Fatal("TL-SG108E Backup service not bound")
			}

			got, err := conn.Backup.NativeBackup(ctx)
			if tc.wantErr {
				if err == nil || len(got) != 0 {
					t.Fatalf("NativeBackup = %d bytes, %v; want error", len(got), err)
				}
				if tc.wantConflict && !errors.Is(err, switches.ErrConflict) {
					t.Fatalf("NativeBackup err = %v, want ErrConflict", err)
				}
				if writes != 0 {
					t.Fatalf("backup issued %d unexpected requests", writes)
				}
				return
			}
			if err != nil {
				t.Fatalf("NativeBackup failed: %v", err)
			}
			if tc.wantExactBytes && !bytes.Equal(got, tc.body) {
				t.Fatalf("NativeBackup returned %d bytes, mismatch with fixture", len(got))
			}
			if backupGets != 1 || writes != 0 {
				t.Fatalf("backupGets=%d writes=%d, want 1/0", backupGets, writes)
			}
		})
	}
}
