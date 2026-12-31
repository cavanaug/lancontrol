package lancli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
)

type shellSSH interface {
	SSHOpen() bool
	ReconnectSSH(context.Context) error
}

func (s *commandSession) executeShell(ctx context.Context, words []string, notices io.Writer, interactive bool) error {
	if s.ssh == nil || s.localDraftCommand(words) {
		return s.execute(ctx, words)
	}
	failureDraftNotice := func() string {
		if interactive {
			return s.draftNotice()
		}
		return "" // Piped input stops, and runShell reports any draft it discards.
	}
	reconnect := func() error {
		if err := s.ssh.ReconnectSSH(ctx); err != nil {
			return fmt.Errorf("Aruba SSH reconnect failed%s: %w", failureDraftNotice(), err)
		}
		fmt.Fprintf(notices, "Aruba SSH reconnected%s.\n", s.draftNotice())
		return nil
	}
	alreadyReconnected := !s.ssh.SSHOpen()
	if alreadyReconnected {
		if err := reconnect(); err != nil {
			return err
		}
	}
	hadDraft := s.pending()
	err := s.execute(ctx, words)
	if s.ssh.SSHOpen() {
		return err
	}
	if retryAfterSSHDrop(words) {
		if err != nil && !alreadyReconnected && ctx.Err() == nil {
			if reconnectErr := reconnect(); reconnectErr != nil {
				return fmt.Errorf("%w (read interrupted: %v)", reconnectErr, err)
			}
			if err := s.execute(ctx, words); err != nil {
				return fmt.Errorf("Aruba SSH read retry failed%s: %w", failureDraftNotice(), err)
			}
			return nil
		}
		return err
	}
	if err == nil {
		return nil
	}
	draft := failureDraftNotice()
	if hadDraft && !s.pending() {
		draft = "; local draft was cleared"
	}
	return fmt.Errorf("Aruba SSH disconnected; command was not replayed%s; verify current state before retrying a change: %w", draft, err)
}

func (s *commandSession) draftNotice() string {
	if s.pending() {
		return "; local draft retained (inspect with show pending or discard with abort)"
	}
	if s.configuring() {
		return "; local configuration mode retained"
	}
	return ""
}

// Existing local drafts can be inspected or abandoned even when the AP is
// unreachable. In particular, do not require reconnect to abort a draft.
func (s *commandSession) localDraftCommand(words []string) bool {
	return (s.active != nil && slices.EqualFunc(words, []string{"show", "pending"}, strings.EqualFold)) ||
		(len(words) == 1 && slices.Contains([]string{"abort", "end", "exit", "quit"}, strings.ToLower(words[0])))
}

// These exact typed reads render only after their data has been collected.
// Never use a prefix match (including "show"), or retry an edit, preview,
// visual pane, local file operation or compound command.
func retryAfterSSHDrop(words []string) bool {
	return slices.EqualFunc(words, []string{"show", "interfaces", "status"}, strings.EqualFold) ||
		slices.EqualFunc(words, []string{"show", "wlans"}, strings.EqualFold)
}
