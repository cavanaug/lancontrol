//go:build windows || lanctl_portable_password_ssh

package sshconn

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// The in-process client provides authenticated remote PTY streams without
// requiring a local terminal, ssh.exe, or an external password helper.
func openPasswordShell(ctx context.Context, cfg PasswordShellConfig, provide func() (string, error)) (PTY, string, string, error) {
	verify, err := passwordHostKeys(cfg.KnownHosts)
	if err != nil {
		return nil, "", "", err
	}
	address := net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port)))
	var dialer net.Dialer
	raw, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, "", "", contextOr(ctx, ErrConnection)
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	keep := false
	defer func() {
		stop()
		if !keep {
			_ = raw.Close()
		}
	}()

	var trustMu sync.Mutex // the host callback can run again on rekey
	var hostKey string
	var verificationErr, credentialErr error
	passwordCalled := false
	conn, channels, requests, err := ssh.NewClientConn(raw, address, &ssh.ClientConfig{
		User: cfg.User,
		HostKeyCallback: func(host string, addr net.Addr, key ssh.PublicKey) error {
			trustMu.Lock()
			defer trustMu.Unlock()
			if err := verify(host, addr, key); err != nil {
				verificationErr = ErrConnection
				return verificationErr
			}
			presented := key.Type() + " " + base64.StdEncoding.EncodeToString(key.Marshal())
			if cfg.ExpectedHostKey != "" && presented != cfg.ExpectedHostKey || hostKey != "" && presented != hostKey {
				verificationErr = ErrHostKeyChanged
				return verificationErr
			}
			hostKey = presented
			return nil
		},
		Auth: []ssh.AuthMethod{ssh.PasswordCallback(func() (string, error) {
			trustMu.Lock()
			verified := hostKey != "" && verificationErr == nil
			trustMu.Unlock()
			if !verified || passwordCalled {
				return "", ErrPasswordAuth
			}
			passwordCalled = true
			secret, err := getPassword(ctx, provide)
			credentialErr = err
			return secret, err
		})},
	})
	trustMu.Lock()
	verifiedKey, trustErr := hostKey, verificationErr
	trustMu.Unlock()
	if err != nil {
		for _, reason := range []error{ctx.Err(), trustErr, credentialErr} {
			if reason != nil {
				return nil, "", "", reason
			}
		}
		if passwordCalled {
			return nil, "", "", ErrPasswordAuth
		}
		return nil, "", "", ErrConnection
	}
	client := ssh.NewClient(conn, channels, requests)
	if !passwordCalled || verifiedKey == "" {
		return nil, "", "", ErrPasswordAuth
	}
	remote, err := client.NewSession()
	if err != nil {
		return nil, "", "", contextOr(ctx, ErrPrompt)
	}
	stdin, err := remote.StdinPipe()
	if err != nil {
		return nil, "", "", contextOr(ctx, ErrPrompt)
	}
	if err := remote.RequestPty("vt100", int(cfg.Height), int(cfg.Width), ssh.TerminalModes{ssh.ECHO: 1}); err != nil {
		return nil, "", "", contextOr(ctx, ErrPrompt)
	}
	// Collect both remote output streams through the same bounded queue.
	// Do not rely on a newline: CLI prompts are usually unterminated.
	pty := &streamPTY{conn: raw, input: stdin, chunks: make(chan []byte, 4), done: make(chan struct{}), closed: make(chan struct{})}
	remote.Stdout, remote.Stderr = pty, pty
	if err := remote.Shell(); err != nil {
		pty.Close()
		return nil, "", "", contextOr(ctx, ErrPrompt)
	}
	go func() {
		_ = remote.Wait()
		close(pty.done)
	}()
	prompt, err := pty.initialPrompt(ctx, cfg.InitialPrompt.Match, cfg.MaxStartupBytes)
	if err != nil {
		pty.Close()
		return nil, "", "", err
	}
	if !stop() || ctx.Err() != nil {
		pty.Close()
		return nil, "", "", ctx.Err()
	}
	keep = true
	return pty, prompt, verifiedKey, nil
}

func passwordHostKeys(explicit string) (ssh.HostKeyCallback, error) {
	if explicit != "" {
		check, err := knownhosts.New(explicit)
		if err != nil {
			return nil, ErrTrustFile
		}
		return check, nil
	}
	var candidates, files []string
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".ssh", "known_hosts"), filepath.Join(home, ".ssh", "known_hosts2"))
	}
	if root := os.Getenv("ProgramData"); filepath.IsAbs(root) {
		candidates = append(candidates, filepath.Join(root, "ssh", "ssh_known_hosts"), filepath.Join(root, "ssh", "ssh_known_hosts2"))
	}
	for _, file := range candidates {
		info, err := os.Stat(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return nil, ErrTrustFile
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		return nil, ErrConnection
	}
	check, err := knownhosts.New(files...)
	if err != nil {
		return nil, ErrTrustFile
	}
	return check, nil
}

// streamPTY transports remote terminal data over authenticated SSH streams.
// Application writes are serialized by the caller; SSH may write stdout and
// stderr concurrently. Close releases both streams even if a writer stalls.
type streamPTY struct {
	conn         net.Conn
	input        io.Writer
	chunks       chan []byte
	done, closed chan struct{}
	once         sync.Once
}

func (p *streamPTY) Write(data []byte) (int, error) {
	select {
	case <-p.closed:
		return 0, io.ErrClosedPipe
	case p.chunks <- bytes.Clone(data):
		return len(data), nil
	}
}

func (p *streamPTY) initialPrompt(ctx context.Context, match func([]byte) bool, limit int) (string, error) {
	var received, lineStart int
	var output bytes.Buffer
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-p.done:
			return "", ErrPrompt
		case chunk := <-p.chunks:
			received += len(chunk)
			if received > limit {
				return "", ErrOutputLimit
			}
			last := output.Len()
			output.Write(chunk)
			if i := bytes.LastIndexAny(output.Bytes()[last:], "\r\n"); i >= 0 {
				lineStart = last + i + 1
			}
			line := output.Bytes()[lineStart:]
			if len(line) <= 512 && match(line) {
				return string(line), nil
			}
		}
	}
}

func (p *streamPTY) WriteCommand(ctx context.Context, input string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// A remote peer can withhold SSH channel window updates and stall writes.
	// Closing the connection unblocks the writer without replaying the command.
	stop := context.AfterFunc(ctx, p.Close)
	defer stop()
	_, err := io.WriteString(p.input, input+"\n")
	return contextOr(ctx, err)
}

func (p *streamPTY) Read() ([]byte, error) {
	select {
	case chunk := <-p.chunks:
		return chunk, nil
	default:
	}
	select {
	case <-p.done:
		// A final chunk may have been queued between the first poll and
		// observing completion. Drain it before reporting EOF.
		select {
		case chunk := <-p.chunks:
			return chunk, nil
		default:
			return nil, io.EOF
		}
	default:
		return nil, nil
	}
}

func (p *streamPTY) Close() {
	p.once.Do(func() {
		close(p.closed)
		_ = p.conn.Close()
	})
}
