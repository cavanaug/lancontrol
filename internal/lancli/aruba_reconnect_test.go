//go:build linux || darwin || windows

package lancli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

const reconnectVersion = "AOS-8 (MODEL: 515), Version 8.13.2.0 LSR\nCompiled on fixture (build 95415) by fixture\nAP uptime is 5 seconds"

// Use a distinct management IP from the driver package fixtures: native
// apply locks are keyed by this address and shared across test processes.
const reconnectAPs = "1 Access Point\n\nName  IP Address      Type  Serial #  radio0 Channel  radio1 Channel\n----  --------------  ----  --------  --------------  --------------\n02:00:00:00:00:10  198.51.100.22*  515  serial-fixture  36  1"
const reconnectPortStatus = `Port Status
-----------
Port  Type   Admin-State  Oper-State  STP-State  Dot3az   Loop-Protect  Storm-Control  Loop-Detection-TX  Loop-Detection-RX
----  ----   -----------  ----------  ---------  ------   ------------  -------------  -----------------  -----------------
eth0  2.5GE  up           up          N/A        Disable  OFF           OFF            0                  0
eth1  GE     up           down        N/A        Disable  OFF           OFF            0                  0
eth2  USB    up           down        N/A        Disable  OFF           OFF            0                  0`
const reconnectPortDetails = `Swarm Port Stats
----------------
Mac Address        AP                 IF Index  Frames  [in]  Frames [out]  Bytes   [in]  Bytes  [out]  Speed     Duplex  Link
-----------        --                 --------  ------------  ------------  ------------  ------------  -----     ------  ----
02:00:00:00:00:10  02:00:00:00:00:10  0         97            33            4120          810           2500Mbps  full    up
02:00:00:00:00:11  02:00:00:00:00:10  1         0             0             0             0             auto      half    down
02:00:00:00:00:12  02:00:00:00:00:10  2         0             0             0             0             auto      auto    down`
const reconnectUplink = `Uplink Table
------------
Type VLAN State Reach State Prio In Use Interface IP Mask GW Sent Lost Cont lost
---- ---- ----- ----------- ---- ------ --------- -- ---- -- ---- ---- ---------
Ethernet 1 UP UP 0 Yes br0 198.51.100.22 255.255.255.0 192.0.2.1 0 0 0
Wired Port Table
----------------
Port State Type Bonding(Admin/Oper/Active)
---- ----- ---- --------------------------
eth0 UP WAN Yes/Yes/Yes
eth1 DOWN WAN Yes/Yes/No`

type reconnectResponse func(conn int, cmd string) (body string, drop bool)

type reconnectFixture struct {
	mu         sync.Mutex
	auth       []int
	trace      []string
	knownHosts string
}

func (f *reconnectFixture) logs() ([]int, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.auth...), strings.Join(f.trace, "\n")
}

func startReconnectFixture(t *testing.T, rotateKey bool, reply reconnectResponse) *reconnectFixture {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]ssh.Signer, 2)
	for i := range keys {
		_, raw, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			listener.Close()
			t.Fatal(err)
		}
		keys[i], err = ssh.NewSignerFromKey(raw)
		if err != nil {
			listener.Close()
			t.Fatal(err)
		}
	}
	f := &reconnectFixture{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var workers sync.WaitGroup
		defer workers.Wait()
		for n := 1; ; n++ {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			workers.Go(func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
				config := &ssh.ServerConfig{PasswordCallback: func(meta ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
					f.mu.Lock()
					f.auth = append(f.auth, n)
					f.mu.Unlock()
					if meta.User() != "admin" || string(password) != "fixture-only-password" {
						return nil, fmt.Errorf("invalid fixture login")
					}
					return nil, nil
				}}
				key := keys[0]
				if rotateKey && n > 1 {
					key = keys[1]
				}
				config.AddHostKey(key)
				server, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for req := range channels {
					if req.ChannelType() != "session" {
						_ = req.Reject(ssh.UnknownChannelType, "fixture only")
						continue
					}
					ch, requests, err := req.Accept()
					if err == nil {
						f.serve(n, ch, requests, reply)
					}
					return
				}
			})
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-done })
	dir := t.TempDir()
	f.knownHosts = filepath.Join(dir, "known hosts")
	address := listener.Addr().String()
	// Both keys are intentionally preapproved by OpenSSH. Reconnect must
	// additionally pin the key actually presented by the original shell.
	files := map[string]string{
		f.knownHosts:                      knownhosts.Line([]string{address}, keys[0].PublicKey()) + "\n" + knownhosts.Line([]string{address}, keys[1].PublicKey()) + "\n",
		filepath.Join(dir, "config.yaml"): "auth:\n  fixture:\n    username: admin\n    env: LANCONTROL_FIXTURE_PASSWORD\n",
		filepath.Join(dir, "inventory"):   "Host fixture-ap\n    Uri ssh://" + address + "\n    Vendor Aruba\n    Model AP-515\n    Auth fixture\n",
	}
	for name, contents := range files {
		if err := os.WriteFile(name, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("LANCONTROL_CONFIG", filepath.Join(dir, "config.yaml"))
	t.Setenv("LANCONTROL_INVENTORY", filepath.Join(dir, "inventory"))
	t.Setenv("LANCONTROL_ARUBA_KNOWN_HOSTS", f.knownHosts)
	t.Setenv("LANCONTROL_FIXTURE_PASSWORD", "fixture-only-password")
	return f
}

func (f *reconnectFixture) serve(n int, ch ssh.Channel, requests <-chan *ssh.Request, reply reconnectResponse) {
	defer ch.Close()
	const base = "02:00:00:00:00:10"
	prompt := base + "# "
	pty := false
	for req := range requests {
		switch req.Type {
		case "pty-req":
			pty = true
			_ = req.Reply(true, nil)
		case "shell":
			_ = req.Reply(pty, nil)
			if !pty {
				return
			}
			_, _ = io.WriteString(ch, prompt)
			scan := bufio.NewScanner(ch)
			for scan.Scan() {
				cmd := scan.Text()
				if cmd == "" {
					_, _ = io.WriteString(ch, "\r\n"+prompt)
					continue
				}
				f.mu.Lock()
				f.trace = append(f.trace, fmt.Sprintf("%d %s", n, cmd))
				f.mu.Unlock()
				body, drop := reply(n, cmd)
				if drop {
					return
				}
				if cmd == "configure terminal" {
					prompt = base + " (config) # "
				} else if cmd == "exit" || cmd == "end" {
					prompt = base + "# "
				}
				_, _ = fmt.Fprintf(ch, "%s\r\n%s\r\n%s", cmd, strings.ReplaceAll(body, "\n", "\r\n"), prompt)
			}
			return
		default:
			_ = req.Reply(false, nil)
		}
	}
}

func reconnectStock(cmd string) string {
	switch cmd {
	case "show version":
		return reconnectVersion
	case "show swarm mode":
		return "Swarm Mode : Standalone"
	case "show aps":
		return reconnectAPs
	case "show port status":
		return reconnectPortStatus
	case "show port status details":
		return reconnectPortDetails
	case "show ap bss-table":
		return "bss  ess  port\n---  ---  ----\n\nNum APs:0"
	case "show network":
		return "Profile Name  ESSID  Clients  Type  Band  Authentication Method  Key Management  IP Assignment  Status  Zone  Coding  Active\n------------  -----  -------  ----  ----  ---------------------  --------------  -------------  ------  ----  ------  ------"
	default:
		return "% Invalid input"
	}
}

func runReconnectShell(t *testing.T, input string, globalOptions ...string) (string, string, int) {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(t.TempDir(), "input"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(input); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	var out, stderr bytes.Buffer
	args := append(globalOptions, "shell", "--output", "simple", "connect", "fixture-ap")
	status := Run(ctx, args, file, &out, &stderr, "test")
	return out.String(), stderr.String(), status
}

func TestArubaShellSharesIdentityWithinPortsPaneOnly(t *testing.T) {
	f := startReconnectFixture(t, false, func(_ int, cmd string) (string, bool) {
		if cmd == "show uplink status" {
			return reconnectUplink, false
		}
		return reconnectStock(cmd), false
	})
	out, stderr, code := runReconnectShell(t, "show visual ports\nshow visual ports\nexit\n")
	auth, trace := f.logs()
	const identity = "1 show swarm mode\n1 show aps\n"
	const pane = "1 show port status\n1 show port status details\n1 show uplink status"
	want := "1 show version\n" + identity + pane + "\n" + identity + pane + "\n" + identity + pane
	if code != 0 || len(auth) != 1 || strings.Count(out, "Visual-Ports") != 3 || strings.Contains(stderr, "ports pane unavailable") {
		t.Fatalf("ports panes did not render: exit=%d stderr=%s\n%s", code, stderr, out)
	}
	if trace != want {
		t.Fatalf("expected admission identity at startup and one fresh identity check per explicit pane:\n%s", trace)
	}
}

func TestArubaShellReconnectRetriesReadAndKeepsBothDomains(t *testing.T) {
	tmpDir := filepath.Join(t.TempDir(), "SSH helper % directory")
	if err := os.Mkdir(tmpDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmpDir)
	statusReads := 0 // only the original connection accesses this counter
	f := startReconnectFixture(t, false, func(conn int, cmd string) (string, bool) {
		if conn == 1 && cmd == "show port status details" {
			statusReads++
			if statusReads == 2 { // first read is the automatic ports pane
				return "", true
			}
		}
		return reconnectStock(cmd), false
	})
	out, stderr, code := runReconnectShell(t, "show interfaces status\nshow wlans\nexit\n", "--debug", "2", "--debug-output", "stderr")
	auth, trace := f.logs()
	if code != 0 || len(auth) != 2 || !strings.Contains(out, "eth0") || !strings.Contains(trace, "2 show port status details\n2 show swarm mode\n2 show aps\n2 show ap bss-table\n2 show network") {
		t.Fatalf("reconnect lost a domain or did not retry the read: code=%d auth=%v\nout=%s\nstderr=%s\ntrace=%s", code, auth, out, stderr, trace)
	}
	for _, expected := range []string{"ssh/connect", "Identify device", "ssh/reconnect", "Read port details"} {
		if !strings.Contains(stderr, expected) {
			t.Fatalf("missing %q in SSH debug output:\n%s", expected, stderr)
		}
	}
	t.Logf("Fixture Aruba shell trace:\n%s", stderr)
}

func TestArubaShellReconnectDoesNotReplayUncertainCommit(t *testing.T) {
	var mu sync.Mutex
	active, pending := "name before", ""
	f := startReconnectFixture(t, false, func(_ int, cmd string) (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		switch cmd {
		case "show running-config | include ^name[[:space:]]":
			return active, false
		case "show uncommitted-config":
			return pending, false
		case "configure terminal", "exit":
			return "", false
		case "name after":
			pending = cmd
			return "", false
		case "commit apply no-save":
			active, pending = pending, ""
			return "", true // Applied by the fixture; acknowledgement lost.
		}
		return reconnectStock(cmd), false
	})
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	var out, notices bytes.Buffer
	dev, err := openDevice(ctx, target{Host: "fixture-ap", reconnectAruba: true}, nil, &out, &notices, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := bindSession(dev, &out, &notices)
	defer s.close()
	command := func(line string) error { return s.executeShell(ctx, strings.Fields(line), &notices, true) }
	for _, line := range []string{"configure session", "hostname after"} {
		if err := command(line); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
	}
	if !s.pending() {
		t.Fatal("hostname was not staged")
	}
	if err := command("commit"); !errors.Is(err, switches.ErrApplyUncertain) || !strings.Contains(err.Error(), "command was not replayed; local draft was cleared") {
		t.Fatalf("commit did not report its uncertain outcome and cleared draft: %v", err)
	}
	if auth, trace := f.logs(); len(auth) != 1 || !strings.Contains(trace, "1 commit apply no-save") {
		t.Fatalf("interrupted commit was replayed or never reached the AP: auth=%v\n%s", auth, trace)
	}
	if err := command("show interfaces status"); err != nil {
		t.Fatalf("next command did not reconnect: %v", err)
	}
	info, err := dev.Wired.Connection().SystemInfoRead.SystemInfo(ctx)
	if err != nil || info.Settings == nil || info.Settings.Name == nil || *info.Settings.Name != "after" {
		t.Fatalf("same service did not read the committed value after reconnect: %v, %v", info, err)
	}
	if auth, trace := f.logs(); len(auth) != 2 || strings.Count(trace, " commit apply no-save") != 1 || strings.Contains(trace, "2 configure terminal") || strings.Contains(trace, "2 name after") {
		t.Fatalf("replacement PTY received a mutating command: auth=%v\n%s", auth, trace)
	}
}

func TestArubaShellReconnectRejectsChangedKeyAndIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, cmd, changed, diagnostic string
		newKey                         bool
		wantAuth                       int
	}{
		{name: "preapproved different server key", newKey: true, wantAuth: 1, diagnostic: "host key differs from the original"},
		{name: "different serial on original key", cmd: "show aps", changed: strings.Replace(reconnectAPs, "serial-fixture", "different-serial", 1), wantAuth: 2, diagnostic: "identity or operating mode changed"},
		{name: "different mode on original key", cmd: "show swarm mode", changed: "Swarm Mode : Cluster", wantAuth: 2, diagnostic: "identity or operating mode changed"},
		{name: "different build on original key", cmd: "show version", changed: strings.Replace(reconnectVersion, "95415", "95416", 1), wantAuth: 2, diagnostic: "unsupported Aruba Instant model or firmware build"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startReconnectFixture(t, tc.newKey, func(conn int, cmd string) (string, bool) {
				if conn == 1 && cmd == "show ap bss-table" {
					return "", true
				}
				if conn == 2 && cmd == tc.cmd {
					return tc.changed, false
				}
				return reconnectStock(cmd), false
			})
			_, stderr, code := runReconnectShell(t, "show wlans\n")
			auth, trace := f.logs()
			if code == 0 || len(auth) != tc.wantAuth || !strings.Contains(stderr, tc.diagnostic) || strings.Contains(trace, "2 show ap bss-table") {
				t.Fatalf("unqualified replacement: code=%d auth=%v stderr=%s\n%s", code, auth, stderr, trace)
			}
		})
	}
}

func TestArubaShellReconnectReportsPipedDraftDiscardWithoutReplaying(t *testing.T) {
	reads := 0
	f := startReconnectFixture(t, false, func(conn int, cmd string) (string, bool) {
		if cmd == "show running-config | include ^name[[:space:]]" {
			return "name before", false
		}
		if conn == 1 && cmd == "show port status details" {
			reads++
			return reconnectPortDetails, reads == 2
		}
		return reconnectStock(cmd), false
	})
	_, stderr, code := runReconnectShell(t, "configure session\nhostname after\nshow visual ports\ncommit\n")
	auth, trace := f.logs()
	if code == 0 || len(auth) != 1 || strings.Contains(trace, "commit apply no-save") ||
		!strings.Contains(stderr, "command was not replayed") || !strings.Contains(stderr, "piped shell stopped and discarded its local draft") || strings.Contains(stderr, "local draft retained") {
		t.Fatalf("piped failure did not report unreplayed command and discarded draft: code=%d auth=%v stderr=%s\n%s", code, auth, stderr, trace)
	}
}

func TestArubaShellReconnectPreservesDraftWithoutDeviceWrites(t *testing.T) {
	f := startReconnectFixture(t, false, func(conn int, cmd string) (string, bool) {
		if cmd == "show running-config | include ^name[[:space:]]" {
			return "name before", false
		}
		if cmd == "show port status details" {
			return reconnectPortDetails, conn == 1
		}
		return reconnectStock(cmd), false
	})
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	var out, notices bytes.Buffer
	dev, err := openDevice(ctx, target{Host: "fixture-ap", reconnectAruba: true}, nil, &out, &notices, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := bindSession(dev, &out, &notices)
	defer s.close()
	command := func(line string) error { return s.executeShell(ctx, strings.Fields(line), &notices, true) }
	for _, line := range []string{"configure session", "hostname after"} {
		if err := command(line); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
	}
	if err := command("show visual ports"); err == nil || !strings.Contains(err.Error(), "local draft retained") {
		t.Fatalf("unclassified pane did not report that it preserved the local draft: %v", err)
	}
	if err := command("show pending"); err != nil || !s.pending() || !strings.Contains(out.String(), "hostname after") {
		t.Fatalf("pending draft was not available offline: %v; output=%s", err, out.String())
	}
	if auth, trace := f.logs(); len(auth) != 1 {
		t.Fatalf("offline inspection or unclassified pane replayed the connection: %v\n%s", auth, trace)
	}
	if err := command("show interfaces status"); err != nil || !s.pending() || !strings.Contains(notices.String(), "local draft retained") {
		t.Fatalf("draft not preserved through reconnect: err=%v; notices=%s", err, notices.String())
	}
	if err := command("abort"); err != nil || s.pending() || !strings.Contains(out.String(), "Pending changes discarded") {
		t.Fatalf("explicit abort did not discard the retained draft: %v; output=%s", err, out.String())
	}
	if auth, trace := f.logs(); len(auth) != 2 || strings.Contains(trace, "configure terminal") || strings.Contains(trace, "commit apply") || strings.Contains(trace, " name after") {
		t.Fatalf("reconnect turned a draft into a native write: auth=%v\n%s", auth, trace)
	}
}

func TestArubaOneShotDoesNotRetryAfterSSHDrop(t *testing.T) {
	f := startReconnectFixture(t, false, func(_ int, cmd string) (string, bool) {
		return reconnectStock(cmd), cmd == "show port status details"
	})
	var out, stderr bytes.Buffer
	code := Run(t.Context(), []string{"command", "--host", "fixture-ap", "show", "interfaces", "status"}, nil, &out, &stderr, "test")
	if auth, trace := f.logs(); code == 0 || len(auth) != 1 || strings.Contains(stderr.String(), "reconnect") {
		t.Fatalf("one-shot must retain fail-fast behavior: code=%d auth=%v stderr=%s\n%s", code, auth, stderr.String(), trace)
	}
}
