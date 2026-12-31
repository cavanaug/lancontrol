//go:build (linux || darwin) && !lanctl_portable_password_ssh

package sshconn

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

func openPasswordShell(ctx context.Context, cfg PasswordShellConfig, provide func() (string, error)) (PTY, string, string, error) {
	binary, err := OpenSSH()
	if err != nil {
		return nil, "", "", err
	}
	args := []string{"-F", os.DevNull, "-tt", "-e", "none", "-l", cfg.User, "-p", strconv.Itoa(int(cfg.Port)),
		"-o", "StrictHostKeyChecking=yes", "-o", "UpdateHostKeys=no", "-o", "VerifyHostKeyDNS=no",
		"-o", "ControlPath=none", "-o", "ClearAllForwardings=yes", "-o", "PermitLocalCommand=no",
		"-o", "PreferredAuthentications=password", "-o", "NumberOfPasswordPrompts=1", "-o", "LogLevel=ERROR"}
	if cfg.KnownHosts != "" {
		// OpenSSH parses -o as config syntax and expands tokens in this path.
		if strings.ContainsAny(cfg.KnownHosts, `%$"\`) {
			return nil, "", "", ErrTrustFile
		}
		args = append(args, "-o", `UserKnownHostsFile="`+cfg.KnownHosts+`"`, "-o", "GlobalKnownHostsFile=none")
	}
	args = append(args, "--", cfg.Host)
	p, err := NewPasswordPrompt(binary, args, cfg.TrackHostKey, cfg.ExpectedHostKey)
	if err != nil {
		return nil, "", "", ErrPasswordAuth
	}
	defer p.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Cli.Open also reads a prompt. Count those startup bytes without
	// recording them, so a login banner cannot grow the SDK's buffer until
	// the time limit. Command reads enforce their own per-response bound.
	var startupDone atomic.Bool
	var startupBytes atomic.Int64
	c, err := newLocalPTY(PTYConfig{
		Host: cfg.Host, User: cfg.User, Port: cfg.Port, Binary: p.Launcher(),
		ProfileName: cfg.ProfileName, Profile: cfg.Profile, Height: cfg.Height, Width: cfg.Width,
		Record: func(chunk string) {
			if !startupDone.Load() && startupBytes.Add(int64(len(chunk))) > int64(cfg.MaxStartupBytes) {
				cancel()
			}
		},
	})
	if err != nil {
		return nil, "", "", ErrPrompt
	}
	prompt, err := awaitPasswordShell(ctx, c, p, cfg, provide)
	startupDone.Store(true)
	if startupBytes.Load() > int64(cfg.MaxStartupBytes) {
		c.Close()
		return nil, "", "", ErrOutputLimit
	}
	if err != nil {
		c.Close()
		return nil, "", "", err
	}
	return c, prompt, p.HostKey(), nil
}

func awaitPasswordShell(ctx context.Context, channel *scrapliPTY, p *PasswordPrompt, cfg PasswordShellConfig, provide func() (string, error)) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type loginResult struct {
		prompt string
		err    error
	}
	ready := make(chan loginResult, 1)
	go func() {
		result, err := channel.Open(ctx)
		if err != nil {
			ready <- loginResult{err: ErrPasswordAuth}
			return
		}
		prompt := strings.TrimSpace(result)
		if !cfg.InitialPrompt.MatchString(prompt) {
			ready <- loginResult{err: ErrPrompt}
			return
		}
		ready <- loginResult{prompt: prompt}
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case result := <-ready:
			if result.err == nil && p.Used() && ctx.Err() == nil {
				return result.prompt, nil
			}
			changedKey := p.HostKeyChanged()
			p.Close()
			if changedKey {
				return "", contextOr(ctx, ErrHostKeyChanged)
			}
			if !p.Used() {
				return "", contextOr(ctx, ErrConnection)
			}
			return "", contextOr(ctx, result.err)
		case <-ticker.C:
			if err := p.Answer(ctx, provide, cfg.ExpectedHostKey); err != nil {
				p.Close()
				cancel()
				<-ready
				return "", err
			}
		case <-ctx.Done():
			p.Close()
			<-ready
			return "", ctx.Err()
		}
	}
}
