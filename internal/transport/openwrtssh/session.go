package openwrtssh

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const readTimeout = 8 * time.Second
const commandBegin = "switchctl-begin"
const commandEnd = "switchctl-end:"
const maxOutput = 2 << 20

const defaultSSHPort = 22

type readShell interface {
	readFrame(context.Context, string, string) (string, error)
	close()
}

// Session serializes framed reads from one OpenWrt SSH shell.
type Session struct {
	mu                 sync.Mutex
	shell              readShell
	binary, host, user string
	port               uint16
}

const sshPolicy = "-o BatchMode=yes -o PreferredAuthentications=publickey " +
	"-o ForwardAgent=no -o ForwardX11=no -o ClearAllForwardings=yes -o ControlPath=none " +
	"-o PermitLocalCommand=no -o RemoteCommand=none -o SessionType=default"

// Dial opens a shell with strict host-key checking and public-key authentication.
// Callers must validate host and user before calling Dial. A zero port uses 22.
func Dial(ctx context.Context, host, user string, port uint16) (*Session, error) {
	binary, err := exec.LookPath(sshExecutable)
	if err != nil {
		return nil, fmt.Errorf("OpenWrt SSH requires the local %s executable on PATH", sshExecutable)
	}
	if port == 0 {
		port = defaultSSHPort
	}
	s := &Session{binary: binary, host: host, user: user, port: port}
	if err := s.openShell(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// Close shuts down the shell. It is safe to call more than once.
func (s *Session) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeLocked()
}

func (s *Session) closeLocked() {
	if s.shell == nil {
		return
	}
	s.shell.close()
	s.shell = nil
}

// Read runs a trusted, read-only shell command and returns its framed output.
// The label is used in diagnostics.
func (s *Session) Read(ctx context.Context, label, command string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shell == nil {
		return "", errors.New("OpenWrt SSH session is closed")
	}
	// Read through the command's exit status rather than waiting for a
	// shell prompt, which may still be buffered from session startup.
	tag := rand.Text()
	begin, end := commandBegin+tag, commandEnd+tag+":"
	input := "(\n" + `printf '\n` + begin + `\n'; (` + "\n" + command + "\n" +
		`); printf '\n` + end + `%s\n' "$?"; )`
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	result, err := s.shell.readFrame(ctx, input, end)
	if err != nil {
		s.closeLocked()
		return "", fmt.Errorf("could not read OpenWrt %s", label)
	}
	output := strings.ReplaceAll(result, "\r\n", "\n")
	_, framed, found := strings.Cut(output, "\n"+begin+"\n")
	body, trailer, hasTrailer := strings.Cut(framed, "\n"+end)
	status, _, complete := strings.Cut(trailer, "\n")
	if !found || !hasTrailer || !complete {
		s.closeLocked()
		return "", fmt.Errorf("OpenWrt %s command returned incomplete output", label)
	}
	if strings.TrimSpace(status) != "0" {
		return "", fmt.Errorf("OpenWrt %s command failed", label)
	}
	return body, nil
}

var errSSHConnection = errors.New("OpenWrt SSH connection failed; check the known host key and SSH public-key credentials")

func frameTrailer(end string) *regexp.Regexp {
	return regexp.MustCompile(`\n` + regexp.QuoteMeta(end) + `[0-9]{1,3}\r?\n`)
}

func (s *Session) execArgs(remoteCommand string) []string {
	port := s.port
	if port == 0 {
		port = defaultSSHPort
	}
	// Older OpenSSH clients do not recognize SessionType, but already use
	// the default session type when executing a remote command.
	args := append([]string{"-o", "IgnoreUnknown=SessionType"}, strings.Fields(sshPolicy)...)
	return append(args, "-T", "-o", "StrictHostKeyChecking=yes",
		"-l", s.user, "-p", strconv.Itoa(int(port)), "--", s.host, remoteCommand)
}

// RunTransaction sends an internal script over a noninteractive SSH exec
// channel. It checks the remote boot ID before transmitting the script. After
// reporting status, the script can wait for stdin to close while verify reads
// back state on the main session.
func (s *Session) RunTransaction(ctx context.Context, label, bootID, script string, verify func(context.Context, string)) (string, error) {
	s.mu.Lock()
	open := s.shell != nil
	s.mu.Unlock()
	if !open {
		return "not_started", errors.New("OpenWrt SSH session is closed")
	}
	tag := rand.Text()
	ready, result := "wifictl-ready-"+tag, "wifictl-result-"+tag
	bootstrap := `boot=$(cat /proc/sys/kernel/random/boot_id) || exit 1; printf '%s %s\n' '` + ready + `' "$boot"; exec sh -s`
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, s.binary, s.execArgs(bootstrap)...)
	failure := fmt.Errorf("could not complete OpenWrt %s", label)
	input, err := command.StdinPipe()
	if err != nil {
		return "not_started", failure
	}
	defer input.Close()
	output, err := command.StdoutPipe()
	if err != nil {
		return "not_started", failure
	}
	defer output.Close()
	if err := command.Start(); err != nil {
		return "not_started", failure
	}
	reader := bufio.NewReaderSize(output, 1024)
	remoteBoot, err := transactionFrame(reader, ready+" ")
	if err != nil || remoteBoot != bootID {
		// No payload was sent. Terminate the unused execution channel.
		input.Close()
		cancel()
		_ = command.Wait()
		if err != nil {
			return "not_started", failure
		}
		return "stale", nil
	}
	report := `report() { printf '%s %s\n' '` + result + `' "$1"; }` + "\n"
	var status string
	if _, err = io.WriteString(input, report+script+"\n"); err == nil {
		status, err = transactionFrame(reader, result+" ")
		if err == nil {
			verify(ctx, status)
		}
	}
	if err != nil {
		cancel()
	}
	input.Close()
	waitErr := command.Wait()
	if err != nil || waitErr != nil {
		return "", failure
	}
	return status, nil
}

func transactionFrame(reader *bufio.Reader, prefix string) (string, error) {
	for range 16 {
		line, err := reader.ReadSlice('\n')
		if err != nil {
			return "", err
		}
		if value, ok := strings.CutPrefix(strings.TrimSpace(string(line)), prefix); ok {
			return value, nil
		}
	}
	return "", errors.New("missing OpenWrt transaction frame")
}
