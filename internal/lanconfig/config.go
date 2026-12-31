// Package lanconfig composes configuration sections. Only each domain's
// adapter interprets its statements and is allowed to invoke a native writer.
package lanconfig

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cavanaug/lancontrol/internal/display"
	"github.com/cavanaug/lancontrol/internal/readsnapshot"
)

type Kind string

const (
	Switch   Kind = "switch"
	Wireless Kind = "wireless"

	backupHeader = "! lanctl backup v1"
	sectionStart = "! lanctl section "
	sectionEnd   = "! lanctl end-section"
	backupEnd    = "! lanctl end"
	reserved     = "! lanctl "
	maxBytes     = 1 << 20
)

var ErrUnsupported = errors.New("unsupported configuration operation")

// Domain represents qualified operations on a single already-connected
// target. A nil Show means this target has no running-config for this domain.
// Export must not write the backup file or disclose credentials; plaintext
// reports that the returned body requires the plaintext file policy and warning.
// Preview must validate and plan without writing, and never include secrets
// or untrusted statement text in reports or errors.
type Domain struct {
	Kind    Kind
	Show    func(context.Context) (string, error)
	Export  func(context.Context) (body string, plaintext bool, err error)
	Preview func(context.Context, string) (Plan, error)
}

// Plan represents a complete domain preview against live state. Apply must
// reuse its preview's baseline and native guards; it is called at most once.
// If nothing changes, Restore never calls Apply.
type Plan struct {
	Changed bool
	Report  string
	Apply   func(context.Context, io.Writer) error
}

type section struct {
	kind Kind
	body string
}

func Show(ctx context.Context, out io.Writer, domains []Domain) error {
	body, _, err := render(readsnapshot.Ensure(ctx), domains, false)
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, body)
	return err
}

// Export writes a single backup (owner-only on Unix). It preserves an existing
// backup if any domain fails or plaintext is disallowed or cannot be warned about.
func Export(ctx context.Context, out, stderr io.Writer, path string, domains []Domain) error {
	body, plaintext, err := render(readsnapshot.Bypass(ctx), domains, true)
	if err != nil {
		return err
	}
	if plaintext {
		if err := CheckPlaintextBackup(); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(stderr, "Warning: no backup key configured. Writing plaintext Wi-Fi credentials to %s.\n", display.Value(path)); err != nil {
			return errors.New("could not warn before writing plaintext backup")
		}
	}
	if err := writeBackup(ctx, path, body); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Wrote configuration backup to %s.\n", display.Value(path))
	return err
}

func render(ctx context.Context, domains []Domain, backup bool) (string, bool, error) {
	ordered, err := available(domains)
	if err != nil {
		return "", false, err
	}
	var out strings.Builder
	end := "end"
	if backup {
		end = backupEnd
		for _, domain := range ordered {
			if domain.Export == nil {
				return "", false, fmt.Errorf("%s export: %w", domain.Kind, ErrUnsupported)
			}
		}
		fmt.Fprintln(&out, backupHeader)
	}
	var plaintext bool
	for _, domain := range ordered {
		var body string
		if backup {
			var warning bool
			body, warning, err = domain.Export(ctx)
			plaintext = plaintext || warning
		} else {
			body, err = domain.Show(ctx)
		}
		if err != nil {
			return "", false, fmt.Errorf("%s configuration: %w", domain.Kind, err)
		}
		if !validText(body) || strings.TrimSpace(body) == "" || !strings.HasSuffix(body, "\n") || strings.HasPrefix(body, reserved) || strings.Contains(body, "\n"+reserved) {
			return "", false, fmt.Errorf("%s configuration section could not be framed", domain.Kind)
		}
		fmt.Fprintf(&out, "%s%s\n%s%s\n", sectionStart, domain.Kind, body, sectionEnd)
	}
	fmt.Fprintln(&out, end)
	if backup && out.Len() > maxBytes {
		return "", false, errors.New("configuration backup exceeds 1 MiB")
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	return out.String(), plaintext, nil
}

// Restore validates the entire backup's framing and destination capabilities
// before previewing each included domain. It never dispatches a mixed change
// without a joint native guard (none is currently available).
func Restore(ctx context.Context, out io.Writer, path string, domains []Domain, apply bool) error {
	ctx = readsnapshot.Bypass(ctx)
	data, err := readBackup(path)
	if err != nil {
		return err
	}
	defer clear(data)
	sections, err := parse(string(data))
	if err != nil {
		return err
	}
	ordered, err := available(domains)
	if err != nil {
		return err
	}
	previews := make(map[Kind]func(context.Context, string) (Plan, error), len(ordered))
	for _, domain := range ordered {
		previews[domain.Kind] = domain.Preview
	}
	for _, section := range sections {
		if previews[section.kind] == nil {
			return fmt.Errorf("%s restore: %w", section.kind, ErrUnsupported)
		}
	}
	plans := make([]Plan, len(sections))
	var previewErr error
	for i, section := range sections {
		plan, err := previews[section.kind](ctx, section.body)
		if err != nil {
			previewErr = errors.Join(previewErr, fmt.Errorf("%s preview: %w", section.kind, err))
		}
		plans[i] = plan
	}
	if previewErr != nil {
		return previewErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var changes bool
	for i, plan := range plans {
		changes = changes || plan.Changed
		if plan.Report != "" {
			if _, err := fmt.Fprintf(out, "%s:\n%s\n", sections[i].kind, strings.TrimSuffix(plan.Report, "\n")); err != nil {
				return err
			}
		}
	}
	if changes && len(sections) != 1 {
		const reason = "a mixed switch and wireless backup with changes cannot be applied without a joint native guard"
		if apply {
			return fmt.Errorf("%w: %s", ErrUnsupported, reason)
		}
		if _, err := fmt.Fprintln(out, reason+"."); err != nil {
			return err
		}
	}
	if !apply {
		_, err := fmt.Fprintln(out, "Preview only; no changes applied.")
		return err
	}
	if !changes {
		_, err := fmt.Fprintln(out, "No changes to settings specified by the backup. Omitted settings were not compared.")
		return err
	}
	if plans[0].Apply == nil {
		return fmt.Errorf("%s apply: %w", sections[0].kind, ErrUnsupported)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return plans[0].Apply(ctx, out)
}

func available(domains []Domain) ([]Domain, error) {
	var ordered []Domain
	seen := make(map[Kind]bool)
	for _, domain := range domains {
		if domain.Show == nil {
			continue
		}
		if !validKind(domain.Kind) || seen[domain.Kind] {
			return nil, errors.New("invalid or duplicate running configuration domain")
		}
		seen[domain.Kind] = true
		ordered = append(ordered, domain)
	}
	if len(ordered) == 0 {
		return nil, fmt.Errorf("show running-config: %w", ErrUnsupported)
	}
	slices.SortFunc(ordered, func(a, b Domain) int { return strings.Compare(string(a.Kind), string(b.Kind)) })
	return ordered, nil
}

func parse(text string) ([]section, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !validText(text) {
		return nil, errors.New("configuration backup must contain valid UTF-8 text")
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) < 2 || lines[0] != backupHeader {
		return nil, errors.New("expected a v1 lanctl backup created by copy running-config")
	}
	bad := func(line int) error { return fmt.Errorf("invalid configuration backup framing at line %d", line) }
	var sections []section
	seen := make(map[Kind]bool)
	for i := 1; i < len(lines); i++ {
		if lines[i] == backupEnd && i == len(lines)-1 && len(sections) != 0 {
			return sections, nil
		}
		name, ok := strings.CutPrefix(lines[i], sectionStart)
		kind := Kind(name)
		if !ok || !validKind(kind) || seen[kind] {
			return nil, bad(i + 1)
		}
		seen[kind] = true
		first := i + 1
		for i = first; i < len(lines) && !strings.HasPrefix(lines[i], reserved); i++ {
		}
		if i == len(lines) || i == first || lines[i] != sectionEnd {
			return nil, bad(i + 1)
		}
		body := strings.Join(lines[first:i], "\n") + "\n"
		if strings.TrimSpace(body) == "" {
			return nil, bad(first + 1)
		}
		sections = append(sections, section{kind, body})
	}
	return nil, bad(len(lines) + 1)
}

func validText(text string) bool {
	return utf8.ValidString(text) && !strings.ContainsFunc(text, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t'
	})
}

func validKind(kind Kind) bool { return kind == Switch || kind == Wireless }
