package netgear

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cavanaug/switchctl/internal/switches"
)

const cliFamily = "NETGEAR GS308T Remote Diagnostics CLI"

// A clear-screen escape can be split between Telnet negotiation and the
// first read, leaving its [H or [J suffix before Username in libscrapli.
const cliUsernamePattern = `(?im)^(?:\[[HJ])*(?:username|user name|user|login):[ \t]*$`
const cliPasswordPattern = `(?im)^password:[ \t]*$`
const cliPagerPattern = `(?m)^[ \t]*--More--[ \t]*\z`
const cliOperationTimeout = 8 * time.Second

type cliDevice struct {
	session *nativeCLI
	prompt  string
	model   profile
	mu      sync.Mutex
}

func ConnectCLI(ctx context.Context, target string, credentials switches.Credentials) (*switches.Connection, error) {
	origin, err := url.Parse(target)
	if err != nil || origin.Scheme != "telnet" || origin.Hostname() == "" || origin.User != nil ||
		(origin.Path != "" && origin.Path != "/") || strings.ContainsAny(target, "?#") {
		return nil, fmt.Errorf("%w: provide a telnet://HOST[:PORT] origin", switches.ErrInvalidRequest)
	}
	port := uint64(60000)
	if origin.Port() != "" {
		port, err = strconv.ParseUint(origin.Port(), 10, 16)
		if err != nil || port == 0 {
			return nil, fmt.Errorf("%w: Telnet port must be between 1 and 65535", switches.ErrInvalidRequest)
		}
	}
	username, password, err := credentials(true)
	if err != nil {
		return nil, err
	}
	if !cliLoginField(username) || !cliLoginField(password) {
		return nil, fmt.Errorf("%w: NETGEAR Telnet requires a username and password without control characters", switches.ErrInvalidRequest)
	}
	// Telnet is selected only by an explicit origin, never by a web probe.
	session, err := openNativeCLI(ctx, origin.Hostname(), uint16(port), username, password)
	if err != nil {
		return nil, err
	}
	d := &cliDevice{session: session}
	if err := d.qualify(ctx); err != nil {
		d.Close()
		return nil, err
	}
	return &switches.Connection{
		Session: d, Family: cliFamily, Services: switches.Services{
			VLAN: d, PortVLAN: d, MAC: d, STP: d, LAG: d, LLDP: d, LLDPLocal: d, Status: d,
		},
	}, nil
}

func (d *cliDevice) Identity() switches.Identity { return d.model.identity }

func (d *cliDevice) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closeSession()
}

func (d *cliDevice) closeSession() {
	if d.session == nil {
		return
	}
	d.session.close()
	d.session = nil
}

var hostnamePrompt = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{0,63}#$`)

func (d *cliDevice) qualify(ctx context.Context) error {
	prompt, err := d.session.getPrompt(ctx)
	if err != nil {
		return errors.New("could not read the NETGEAR Telnet privileged prompt")
	}
	d.prompt = strings.TrimSpace(prompt)
	if !hostnamePrompt.MatchString(d.prompt) {
		return errors.New("NETGEAR Telnet login did not reach the privileged prompt")
	}
	version, err := d.show(ctx, "show version", "")
	if err != nil {
		return err
	}
	firmware, _, _ := strings.Cut(cliField(version, "Firmware Version"), " (")
	boot := cliField(version, "Loader Version")
	matchesVersion := func(p profile) bool {
		return firmware == p.identity.Firmware
	}
	if !slices.ContainsFunc(profiles, matchesVersion) {
		return fmt.Errorf("%w: NETGEAR Remote Diagnostics firmware", switches.ErrUnsupported)
	}
	// show version omits the model. Read only the first page of
	// show running-config and do not expose the native configuration.
	metadata, err := d.show(ctx, "show running-config", "q")
	if err != nil {
		return err
	}
	model := cliField(metadata, "! Model")
	for _, candidate := range profiles {
		if matchesVersion(candidate) && model == candidate.identity.Model {
			d.model = candidate
			d.model.identity.Boot = boot
			return nil
		}
	}
	return fmt.Errorf("%w: NETGEAR Remote Diagnostics model", switches.ErrUnsupported)
}

func cliLoginField(value string) bool {
	return value != "" && !strings.Contains(value, "\xff") &&
		!strings.ContainsFunc(value, func(r rune) bool { return r < ' ' || r == 127 })
}

func (d *cliDevice) show(ctx context.Context, command, pagerKey string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.session == nil {
		return "", errors.New("NETGEAR Telnet session is closed")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	text, rejected, err := d.session.show(ctx, command, d.prompt, pagerKey)
	if rejected {
		return "", fmt.Errorf("NETGEAR CLI rejected %s", command)
	}
	if err != nil || len(text) > maxBody {
		d.closeSession()
		return "", fmt.Errorf("could not read complete NETGEAR CLI response for %s", command)
	}
	return text, nil
}

func cliField(text, field string) string {
	for line := range strings.SplitSeq(text, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if ok && strings.TrimSpace(key) == field {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (d *cliDevice) portLabel(index int) string {
	if index < d.model.ports {
		return "g" + strconv.Itoa(index+1)
	}
	return "l" + strconv.Itoa(index-d.model.ports+1)
}
