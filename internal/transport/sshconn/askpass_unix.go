//go:build (linux || darwin) && !lanctl_portable_password_ssh

package sshconn

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// This helper is an actual OpenSSH auth callback, not a text prompt from the
// PTY. OpenSSH invokes it only after checking the host key on this connection.
// The private FIFO carries the password without putting it in args, env, a
// regular file, or the Scrapligo console stream.
const askpassScript = `#!/bin/sh
set +x
umask 077
dir=${0%/*}
exec 3<"$dir/password" || exit 1
: >"$dir/request" || exit 1
IFS= read -r password <&3 || exit 1
[ -n "$password" ] || exit 1
printf '%s\n' "$password"
`

// The hook observes OpenSSH's presented key without adding any trusted keys.
// Askpass runs only after OpenSSH's ordinary trust check on that connection.
const hostKeyScript = `#!/bin/sh
set +x
umask 077
[ "$1" = HOSTNAME ] || exit 0
dir=${0%/*}
key="$2 $3"
if [ -f "$dir/expected-host-key" ]; then
    IFS= read -r expected <"$dir/expected-host-key" || exit 1
    if [ "$key" != "$expected" ]; then
        : >"$dir/host-key-mismatch"
        exit 1
    fi
fi
printf '%s\n' "$key" >"$dir/host-key"
`

// PasswordPrompt delivers credentials only on an authenticated OpenSSH request.
type PasswordPrompt struct {
	dir          string
	pipe         *os.File
	used         bool
	trackHostKey bool
	hostKey      string
}

// NewPasswordPrompt prepares a one-use OpenSSH password launcher.
func NewPasswordPrompt(ssh string, args []string, trackHostKey bool, expectedHostKey string) (_ *PasswordPrompt, err error) {
	dir, err := os.MkdirTemp("", "lancontrol-ssh-")
	if err != nil {
		return nil, err
	}
	p := &PasswordPrompt{dir: dir, trackHostKey: trackHostKey}
	defer func() {
		if err != nil {
			p.Close()
		}
	}()
	name := filepath.Join(dir, "password")
	if err = unix.Mkfifo(name, 0o600); err != nil {
		return nil, err
	}
	// Keep both ends open during setup so the helper can open its read end
	// before notifying Go, even if it runs ahead of the SSH read loop.
	p.pipe, err = os.OpenFile(name, os.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if err = os.WriteFile(filepath.Join(dir, "askpass"), []byte(askpassScript), 0o700); err != nil {
		return nil, err
	}
	hookEnv := ""
	if trackHostKey {
		if expectedHostKey != "" {
			if err = os.WriteFile(filepath.Join(dir, "expected-host-key"), []byte(expectedHostKey+"\n"), 0o600); err != nil {
				return nil, err
			}
		}
		hook := filepath.Join(dir, "host-key-hook")
		if err = os.WriteFile(hook, []byte(hostKeyScript), 0o700); err != nil {
			return nil, err
		}
		// Pass the private path via the launcher, not OpenSSH token expansion.
		// The script is fixed and OpenSSH's key tokens are positional arguments.
		hookEnv = "\nexport LANCONTROL_SSH_HOST_KEY_HOOK=" + shQuote(hook)
		args = append([]string{"-o", `KnownHostsCommand=/bin/sh -c 'exec "$LANCONTROL_SSH_HOST_KEY_HOOK" "$@"' host-key-hook %I %t %K`}, args...)
	}
	launcher := "#!/bin/sh\nset +x\nexport SSH_ASKPASS=" + shQuote(filepath.Join(dir, "askpass")) +
		"\nexport SSH_ASKPASS_REQUIRE=force" + hookEnv + "\nexec " + shQuote(ssh)
	for _, arg := range args {
		launcher += " " + shQuote(arg)
	}
	err = os.WriteFile(p.Launcher(), []byte(launcher+"\n"), 0o700)
	if err != nil {
		return nil, err
	}
	return p, nil
}

func shQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }

func (p *PasswordPrompt) Launcher() string { return filepath.Join(p.dir, "ssh") }

func (p *PasswordPrompt) HostKeyChanged() bool {
	_, err := os.Stat(filepath.Join(p.dir, "host-key-mismatch"))
	return err == nil
}

func (p *PasswordPrompt) Close() {
	// Unlink first; once the keeper closes, any helper that already opened
	// the FIFO will see EOF and no new reader can block opening it.
	_ = os.RemoveAll(p.dir)
	if p.pipe != nil {
		_ = p.pipe.Close()
	}
}

func (p *PasswordPrompt) Answer(ctx context.Context, provide func() (string, error), expectedHostKey string) error {
	if p.used {
		return nil
	}
	if _, err := os.Stat(filepath.Join(p.dir, "request")); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return ErrPasswordAuth
	}
	p.used = true
	if p.trackHostKey {
		data, err := os.ReadFile(filepath.Join(p.dir, "host-key"))
		if err != nil || len(data) == 0 || len(data) > 32<<10 {
			return ErrHostKeyUnavailable
		}
		p.hostKey = strings.TrimSpace(string(data))
		if fields := strings.Fields(p.hostKey); len(fields) != 2 || fields[1] == "NONE" {
			return ErrHostKeyUnavailable
		}
		if expectedHostKey != "" && p.hostKey != expectedHostKey {
			return ErrHostKeyChanged
		}
	}
	secret, err := getPassword(ctx, provide)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(p.pipe, secret+"\n"); err != nil {
		return ErrPasswordAuth
	}
	return nil
}

func (p *PasswordPrompt) Used() bool { return p.used }

func (p *PasswordPrompt) HostKey() string { return p.hostKey }
