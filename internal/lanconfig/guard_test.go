package lanconfig

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestMixedRestoreNeverWritesChanges(t *testing.T) {
	for _, tc := range []struct {
		name            string
		wifiChanged     bool
		wifiErr         error
		apply           bool
		wantErr         bool
		wantGuardNotice bool
	}{
		{name: "matching wireless assertions still block a switch write", apply: true, wantErr: true},
		{name: "two changing domains", wifiChanged: true, apply: true, wantErr: true},
		{name: "mixed preview", wifiChanged: true, wantGuardNotice: true},
		{name: "rejected wireless grammar", wifiErr: errors.New("invalid WLAN configuration"), apply: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var previews []Kind
			var commits int
			fixture := func(kind Kind, body string, changed bool, err error) Domain {
				return Domain{Kind: kind,
					Show:   func(context.Context) (string, error) { return body, nil },
					Export: func(context.Context) (string, bool, error) { return body, false, nil },
					Preview: func(context.Context, string) (Plan, error) {
						previews = append(previews, kind)
						return Plan{Changed: changed, Report: "Preview complete.\n", Apply: func(context.Context, io.Writer) error {
							commits++
							return nil
						}}, err
					},
				}
			}
			domains := []Domain{fixture(Switch, switchBody, true, nil), fixture(Wireless, wifiBody, tc.wifiChanged, tc.wifiErr)}
			path := filepath.Join(t.TempDir(), "mixed.conf")
			if err := Export(t.Context(), io.Discard, io.Discard, path, domains); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err := Restore(t.Context(), &out, path, domains, tc.apply)
			if (err != nil) != tc.wantErr || !reflect.DeepEqual(previews, []Kind{Switch, Wireless}) || commits != 0 ||
				strings.Contains(out.String(), "joint native guard") != tc.wantGuardNotice {
				t.Fatalf("error %v, previews %v, commits %d, output %q", err, previews, commits, &out)
			}
		})
	}
}

func TestRestoreValidatesFramingAndCapabilitiesBeforePreview(t *testing.T) {
	template := backupHeader + "\n" + sectionStart + "switch\n" + switchBody + sectionEnd + "\n"
	good := template + backupEnd + "\n"
	const canary = "secret-from-untrusted-file"
	for _, tc := range []struct{ name, backup string }{
		{"unknown version", strings.Replace(good, "v1", "v2", 1)},
		{"missing close", template},
		{"trailing text", good + canary},
		{"invalid UTF-8", good + "\xff"},
		{"terminal control", strings.Replace(good, "Office", "\x1b[31m", 1)},
		{"unknown domain", strings.Replace(good, "switch\n", canary+"\n", 1)},
		{"duplicate domain", template + strings.TrimPrefix(good, backupHeader+"\n")},
		{"bad section delimiter", strings.Replace(good, sectionEnd, "! lanctl "+canary, 1)},
		{"unsupported wireless domain", template + sectionStart + "wireless\n" + wifiBody + sectionEnd + "\n" + backupEnd + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "invalid.conf")
			if err := os.WriteFile(path, []byte(tc.backup), 0600); err != nil {
				t.Fatal(err)
			}
			domain := Domain{Kind: Switch,
				Show: func(context.Context) (string, error) { return switchBody, nil },
				Preview: func(context.Context, string) (Plan, error) {
					t.Fatal("preview called before rejecting framing or absent capabilities")
					return Plan{}, nil
				},
			}
			if err := Restore(t.Context(), io.Discard, path, []Domain{domain}, true); err == nil || strings.Contains(err.Error(), canary) {
				t.Fatalf("malformed or unsupported backup was accepted or echoed: %v", err)
			}
		})
	}
}

func TestExportRequiresWarningBeforeReplacingPlaintextBackup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not allow plaintext backup export")
	}
	path := filepath.Join(t.TempDir(), "backup.conf")
	const old = "existing backup"
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	domain := Domain{Kind: Wireless,
		Show:   func(context.Context) (string, error) { return wifiBody, nil },
		Export: func(context.Context) (string, bool, error) { return wifiBody, true, nil },
	}
	if err := Export(t.Context(), io.Discard, rejectingWriter{}, path, []Domain{domain}); err == nil {
		t.Fatal("backup written without plaintext warning")
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != old {
		t.Fatalf("existing backup was not preserved: %v", err)
	}
	var warnings bytes.Buffer
	if err := Export(t.Context(), io.Discard, &warnings, path, []Domain{domain}); err != nil ||
		!strings.Contains(warnings.String(), "plaintext Wi-Fi credentials") {
		t.Fatalf("backup did not warn: %v", err)
	}
}

func TestWindowsMixedPlaintextBackupLeavesDestinationUntouched(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows backup policy")
	}
	domains := []Domain{
		{Kind: Switch, Show: func(context.Context) (string, error) { return switchBody, nil },
			Export: func(context.Context) (string, bool, error) { return switchBody, false, nil }},
		{Kind: Wireless, Show: func(context.Context) (string, error) { return wifiBody, nil },
			Export: func(context.Context) (string, bool, error) { return wifiBody, true, nil }},
	}
	for _, tc := range []struct {
		name     string
		existing bool
	}{{"new", false}, {"existing", true}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "backup.conf")
			const old = "existing backup"
			if tc.existing {
				if err := os.WriteFile(path, []byte(old), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var out, stderr bytes.Buffer
			err := Export(t.Context(), &out, &stderr, path, domains)
			if err == nil || !strings.Contains(err.Error(), "Windows") || !strings.Contains(err.Error(), "--key-profile") {
				t.Error("expected a Windows plaintext backup error with backup-key guidance")
			}
			if out.Len() != 0 || stderr.Len() != 0 {
				t.Error("rejected backup reported a write or warned that it would write")
			}
			entries, err := os.ReadDir(dir)
			if err != nil || !tc.existing && len(entries) != 0 || tc.existing && len(entries) != 1 {
				t.Fatal("rejected backup left an unexpected file")
			}
			if tc.existing {
				if body, err := os.ReadFile(path); err != nil || string(body) != old {
					t.Fatal("rejected backup changed the existing destination")
				}
			}
		})
	}
}

func TestExportRejectsWhitespaceOnlySection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backup.conf")
	domain := Domain{Kind: Switch,
		Show:   func(context.Context) (string, error) { return switchBody, nil },
		Export: func(context.Context) (string, bool, error) { return "\n \t\n", false, nil },
	}
	if err := Export(t.Context(), io.Discard, io.Discard, path, []Domain{domain}); err == nil {
		t.Fatal("export produced a section that restore would reject")
	}
}

type rejectingWriter struct{}

func (rejectingWriter) Write([]byte) (int, error) { return 0, errors.New("fixture writer failure") }
