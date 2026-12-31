package netgear

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type vlanBatchFixture struct {
	mu                                        sync.Mutex
	serial, name                              string
	defaultVLANName                           string
	defaultVLANKind                           int
	tagged, lagMember                         bool
	homeReads, maxVLANs                       int
	posts                                     []string
	skipMembershipWrite                       bool
	loseTokenAfterCreate                      bool
	addLAGAfterCreate                         bool
	loseSerialAfterCreate                     bool
	changePVIDAfterTag                        bool
	loopEnabled, loopFault, loopPolicyChanged int
	loopQuiescent, loopIgnore, loopDiverge    bool
	loopLivePort, loopLogOnly                 bool
	mirrorSession                             switches.MirrorSession
	mirrorFailAt                              int
	mirrorReset                               bool
	cableWrongPort                            bool
}

func openVLANBatchFixture(t *testing.T, ctx context.Context) (*switches.Connection, *vlanBatchFixture) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	session := base64.StdEncoding.EncodeToString([]byte("0123456789abcdefghijklmnopqrstuv10001" + key.N.Text(16)))
	f := &vlanBatchFixture{serial: t.Name(), maxVLANs: 64, defaultVLANName: "Default", defaultVLANKind: 1}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		cmd := r.URL.Query().Get("cmd")
		wantToken := fmt.Sprintf("fixture-%d", len(f.posts))
		switch {
		case r.Method == http.MethodPost && cmd == "home_loginAuth":
			io.WriteString(w, `{"authId":42}`)
		case r.Method == http.MethodPost && cmd == "home_loginStatus":
			fmt.Fprintf(w, `{"data":{"status":"ok","firstLogin":false,"sess":%q}}`, session)
		case r.Method == http.MethodPost:
			if cmd != "home_logout" {
				f.posts = append(f.posts, cmd)
			}
			var payload map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload) != 1 {
				t.Error("invalid native configuration form")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for encoded := range payload {
				form, err := url.ParseQuery(encoded)
				if err != nil || form.Get("xsrf") != wantToken || form.Get("_ds") != "1" || form.Get("_de") != "1" {
					t.Errorf("%s did not use the current native form token and envelope", cmd)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch cmd {
				case "diag_copper":
					if len(form) != 4 || form.Get("selEntry") != "6" {
						t.Errorf("unexpected cable trigger: %v", form)
					}
					index := 6
					if f.cableWrongPort {
						index++
					}
					fmt.Fprintf(w, `{"status":"ok","ports":[{"port":%d,"result":"txtOpenCable","failloc":"yes","failloc_min":0,"failloc_max":4}]}`, index)
					return
				case "mirror_port":
					if len(f.posts) == f.mirrorFailAt {
						w.WriteHeader(http.StatusBadGateway)
						return
					}
					if f.mirrorReset {
						switch len(f.posts) {
						case 1:
							if form.Get("sessionMode") != "1" || form.Get("dstPort") != "g8" ||
								form.Get("mirrorDirect") != "0" || !slices.Equal(form["selEntry"], []string{"4", "6"}) {
								t.Errorf("unexpected mirror source clear: %v", form)
							}
							f.mirrorSession.RXSourcePorts, f.mirrorSession.TXSourcePorts = nil, nil
						case 2:
							if form.Get("sessionMode") != "0" || form.Get("dstPort") != "0" || form.Get("mirrorDirect") != "-1" ||
								form.Get("selEntry") != "" {
								t.Errorf("unexpected mirror reset: %v", form)
							}
							f.mirrorSession = switches.MirrorSession{}
						default:
							t.Error("unexpected extra mirror write")
						}
						break
					}
					expectedRows := []string{"6", "5", "4"}
					step := len(f.posts) - 1
					if step >= len(expectedRows) || form.Get("selEntry") != expectedRows[step] ||
						form.Get("sessionMode") != "1" || form.Get("dstPort") != "g8" ||
						form.Get("mirrorDirect") != strconv.Itoa(step+1) {
						t.Errorf("unexpected mirror delta: %v", form)
					}
					f.mirrorSession.Enabled, f.mirrorSession.DestinationPort = true, "g8"
					if step == 0 || step == 1 {
						f.mirrorSession.RXSourcePorts = append(f.mirrorSession.RXSourcePorts, fmt.Sprintf("g%d", 7-step))
					}
					if step == 0 || step == 2 {
						f.mirrorSession.TXSourcePorts = append(f.mirrorSession.TXSourcePorts, fmt.Sprintf("g%d", 7-step))
					}
				case "home_logout":
					if form.Get("empty") != "1" {
						t.Error("logout did not use the stock empty form")
					}
				case "loop_protect":
					if len(form) != 7 || (form.Get("admin") != "0" && form.Get("admin") != "1") ||
						form.Get("txInterval") != "5" || form.Get("rxPdu") != "2" || form.Get("disableTimer") != "120" {
						t.Errorf("unexpected global loop form: %v", form)
					}
					if !f.loopIgnore {
						f.loopEnabled, _ = strconv.Atoi(form.Get("admin"))
					}
					if f.loopDiverge {
						f.loopPolicyChanged = 1
					}
				case "vlan_confAdd":
					if form.Get("vlan") != "120" || form.Get("name") != "Lab" || f.name != "" {
						t.Errorf("unexpected VLAN create: %v", form)
					}
					f.name, f.lagMember = form.Get("name"), f.addLAGAfterCreate
				case "vlan_membership":
					if form.Get("vlan") != "120" || form.Get("state") != "1" || f.name != "Lab" {
						t.Errorf("unexpected VLAN selection: %v", form)
					}
					for i := range 16 {
						prefix, want := "vlan_", "0"
						if i >= 8 {
							prefix = "vlanLag_"
						} else if i == 6 {
							want = "2"
						}
						if form.Get(prefix+strconv.Itoa(i)) != want {
							t.Errorf("unexpected membership value for native slot %d", i)
						}
					}
					f.tagged = !f.skipMembershipWrite
				case "vlan_conf":
					if form.Get("selEntry") != "120" || form.Get("name") != "Bench" || f.name != "Lab" || !f.tagged {
						t.Errorf("unexpected VLAN rename: %v", form)
					}
					f.name = form.Get("name")
				case "vlan_confDel":
					if form.Get("selEntry") != "120" || form.Get("name") != f.name {
						t.Errorf("unexpected VLAN deletion: %v", form)
					}
					f.name, f.tagged = "", false
				default:
					t.Errorf("unexpected native write %q", cmd)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
			}
			nextToken := fmt.Sprintf("fixture-%d", len(f.posts))
			if cmd == "vlan_confAdd" && f.loseTokenAfterCreate {
				nextToken = ""
			}
			fmt.Fprintf(w, `{"status":"ok","xsrf":%q}`, nextToken)
		case cmd == "home_login":
			io.WriteString(w, `{"data":{"model":"GS308T","title":"NETGEAR GS308T"}}`)
		case cmd == "sys_info":
			serial := f.serial
			if f.loseSerialAfterCreate && f.name != "" {
				serial = ""
			}
			fmt.Fprintf(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12","txtBootVer":"1.0.0.1","sysSN":%q}}`, serial)
		case cmd == "home_home":
			f.homeReads++
			fmt.Fprintf(w, `{"data":{"model":"GS308T","sysSN":%q,"xsrf":%q,"ports":[
				{"port":"g1"},{"port":"g2"},{"port":"g3"},{"port":"g4"},{"port":"g5"},{"port":"g6"},{"port":"g7"},{"port":"g8"},
				{"port":"l1"},{"port":"l2"},{"port":"l3"},{"port":"l4"},{"port":"l5"},{"port":"l6"},{"port":"l7"},{"port":"l8"},{"port":"All"}]}}`,
				f.serial, wantToken)
		case cmd == "vlan_conf":
			fmt.Fprintf(w, `{"data":{"mgmtVid":1,"videoVid":0,"voiceVid":0,"maxlen":32,"maxvlans":%d,"vlans":[{"vlan":1,"name":%q,"type":%d}`, f.maxVLANs, f.defaultVLANName, f.defaultVLANKind)
			if f.name != "" {
				fmt.Fprintf(w, `,{"vlan":120,"name":%q,"type":2}`, f.name)
			}
			io.WriteString(w, `]}}`)
		case cmd == "vlan_status":
			fmt.Fprintf(w, `{"data":{"vlans":[{"vlan":1,"name":%q,"mbrs":"g1 - g8, l1 - l8"}`, f.defaultVLANName)
			if f.name != "" {
				members := ""
				if f.tagged {
					members = "g7"
				}
				fmt.Fprintf(w, `,{"vlan":120,"name":%q,"mbrs":%q}`, f.name, members)
			}
			io.WriteString(w, `]}}`)
		case cmd == "vlan_intf":
			io.WriteString(w, `{"data":{"ports":[`)
			for i := range 16 {
				if i != 0 {
					io.WriteString(w, ",")
				}
				pvid, members, tagged := 1, "1", ""
				if i == 6 && f.tagged {
					members, tagged = "1,120", "120"
				}
				if i == 7 && f.tagged && f.changePVIDAfterTag {
					pvid = 120
				}
				fmt.Fprintf(w, `{"pvid":%d,"af":0,"mbrStr":%q,"tagMbrStr":%q,"untagMbrStr":"1","if":1,"ppri":3,"dynamicMbrStr":"","forbidMbrStr":""}`, pvid, members, tagged)
			}
			io.WriteString(w, `]}}`)
		case cmd == "port_port":
			io.WriteString(w, `{"data":{"ports":[`)
			for i := 1; i <= 8; i++ {
				if i > 1 {
					io.WriteString(w, ",")
				}
				link := 1
				if f.loopQuiescent {
					link = 0
				}
				if f.loopLivePort && i == 1 {
					link = 1
				}
				fmt.Fprintf(w, `{"ifindex":%d,"admin":1,"link":%d,"speed":"Auto","flowCtrl":0,"duplex":2}`, i, link)
			}
			io.WriteString(w, `]}}`)
		case cmd == "lag_mbr":
			slot := r.URL.Query().Get("lagId")
			g7State := 0
			if f.lagMember && slot == "0" {
				g7State = 1
			}
			fmt.Fprintf(w, `{"data":{"selLag":%s,"ports":[{"state":0},{"state":0},{"state":0},{"state":0},{"state":0},{"state":0},{"state":%d},{"state":0}]}}`, slot, g7State)
		case cmd == "lag_cfg":
			io.WriteString(w, `{"data":{"ports":[`)
			for i := 1; i <= 8; i++ {
				if i > 1 {
					io.WriteString(w, ",")
				}
				fmt.Fprintf(w, `{"id":"l%d","admin":1,"lagType":0,"actPort":""}`, i)
			}
			io.WriteString(w, `]}}`)
		case cmd == "diag_copper":
			io.WriteString(w, `{"data":{"ports":[`)
			for i := range 8 {
				if i > 0 {
					io.WriteString(w, ",")
				}
				io.WriteString(w, `{"result":"txtUntested"}`)
			}
			io.WriteString(w, `]}}`)
		case cmd == "loop_protect":
			fmt.Fprintf(w, `{"data":{"admin":%d,"txInterval":5,"rxPdu":2,"disableTimer":120,"ports":[`, f.loopEnabled)
			for i := range 16 {
				if i != 0 {
					io.WriteString(w, ",")
				}
				flag, action := 0, 1
				if i == 0 {
					flag, action = f.loopFault, 1+f.loopPolicyChanged
					if f.loopLogOnly {
						action = 0
					}
				}
				fmt.Fprintf(w, `{"state":0,"status":1,"act":%d,"loop":%d,"loopCnt":0,"lastTime":0}`, action, flag)
			}
			io.WriteString(w, `]}}`)
		case cmd == "mirror_port":
			mode, dest := 0, "0"
			if f.mirrorSession.Enabled {
				mode, dest = 1, f.mirrorSession.DestinationPort
			}
			fmt.Fprintf(w, `{"data":{"sessionMode":%d,"dstPort":%q,"dsts":["g1","g2","g3","g4","g5","g6","g7","g8"],"ports":[`, mode, dest)
			for i := range 17 {
				if i > 0 {
					io.WriteString(w, ",")
				}
				label := fmt.Sprintf("g%d", i+1)
				direction := 0
				switch rx, tx := slices.Contains(f.mirrorSession.RXSourcePorts, label), slices.Contains(f.mirrorSession.TXSourcePorts, label); {
				case rx && tx:
					direction = 1
				case rx:
					direction = 2
				case tx:
					direction = 3
				}
				fmt.Fprintf(w, `{"mirrorDirect":%d}`, direction)
			}
			io.WriteString(w, `]}}`)
		case cmd == "": // Public fingerprint probes for other families.
			http.NotFound(w, r)
		default:
			t.Errorf("unexpected native read %q", cmd)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) { return "", "fixture", nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn, f
}

func vlanBatchOperations() []changeset.Operation[switches.Mutation] {
	name, members := "Lab", []string{"g7"}
	return []changeset.Operation[switches.Mutation]{
		{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 120, Name: &name}}},
		{Step: 3, Mutation: switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 120, Tagged: &members}}},
		{Step: 4, Mutation: switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 120}}},
	}
}

func requireVLANBatch(t *testing.T, conn *switches.Connection) changeset.Service[switches.Mutation] {
	t.Helper()
	if conn.ChangeSet == nil {
		t.Fatal("GS308T VLAN change-set service is unavailable")
	}
	return conn.ChangeSet
}

func TestGS308TVLANChangeSetComparesExportedDefaultVLAN(t *testing.T) {
	ctx := t.Context()
	conn, fixture := openVLANBatchFixture(t, ctx)
	service := requireVLANBatch(t, conn)
	vlans, err := conn.VLAN.VLANs(ctx)
	if err != nil || len(vlans) != 1 || vlans[0].ID != 1 || vlans[0].Name != "Default" {
		t.Fatalf("native VLAN inventory: %+v, %v", vlans, err)
	}
	// This is the resolved copy operation for the exported "vlan 1 / name Default" stanza.
	ops := []changeset.Operation[switches.Mutation]{{Step: 2, Mutation: switches.Mutation{
		Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 1, Name: &vlans[0].Name},
	}}}
	preview, err := service.PreviewChangeSet(ctx, ops)
	if err != nil || len(preview.Steps) != 1 {
		t.Fatalf("default VLAN preview: %+v, %v", preview, err)
	}
	if step := preview.Steps[0]; step.Step != 2 || step.Status != "unchanged" || step.Persistence != nil {
		t.Fatalf("default VLAN did not preview as unchanged: %+v", step)
	}
	result, err := service.CommitChangeSet(ctx, ops, &preview)
	if err != nil || result.Attempted || len(result.Steps) != 1 ||
		result.Steps[0].Status != "unchanged" || result.Steps[0].Persistence != nil {
		t.Fatalf("default VLAN commit: %+v, %v", result, err)
	}
	if _, err := conn.VLANWrite.Mutate(ctx, ops[0].Mutation, true); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("standalone default VLAN update: %v", err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.posts) != 0 {
		t.Fatalf("default VLAN comparison wrote %v", fixture.posts)
	}
}

func TestGS308TVLANChangeSetRejectsProtectedVLANMismatches(t *testing.T) {
	for _, test := range []struct {
		name, action string
		intent       switches.VLANIntent
		unknownKind  bool
	}{
		{name: "name", action: "update", intent: switches.VLANIntent{Name: new("Renamed")}},
		{name: "tagged", action: "update", intent: switches.VLANIntent{Tagged: new([]string{"g1"})}},
		{name: "explicit empty untagged", action: "update", intent: switches.VLANIntent{Untagged: new([]string{})}},
		{name: "no comparison fields", action: "update"},
		{name: "delete", action: "delete"},
		{name: "create", action: "create", intent: switches.VLANIntent{Name: new("Default")}},
		{name: "unknown kind", action: "update", intent: switches.VLANIntent{Name: new("Default")}, unknownKind: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			conn, fixture := openVLANBatchFixture(t, ctx)
			service := requireVLANBatch(t, conn)
			if test.unknownKind {
				fixture.mu.Lock()
				fixture.defaultVLANKind = 99
				fixture.mu.Unlock()
			}
			intent := test.intent
			intent.ID = 1
			ops := append(vlanBatchOperations()[:1:1], changeset.Operation[switches.Mutation]{Step: 2, Mutation: switches.Mutation{
				Resource: "vlan", Action: test.action, VLAN: &intent,
			}})
			if _, err := service.PreviewChangeSet(ctx, ops); !errors.Is(err, switches.ErrConflict) {
				t.Fatalf("protected VLAN preview: %v", err)
			}
			result, err := service.CommitChangeSet(ctx, ops, nil)
			if !errors.Is(err, switches.ErrConflict) || result.Attempted || len(result.Steps) != 2 ||
				result.Steps[0].Status != "not_attempted" || result.Steps[1].Status != "failed_before_write" {
				t.Fatalf("protected VLAN commit: %+v, %v", result, err)
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if len(fixture.posts) != 0 {
				t.Fatalf("rejected batch wrote %v", fixture.posts)
			}
		})
	}
}

func TestGS308TVLANChangeSetRechecksDefaultVLANInMixedApply(t *testing.T) {
	ctx := t.Context()
	conn, fixture := openVLANBatchFixture(t, ctx)
	service := requireVLANBatch(t, conn)
	vlans, err := conn.VLAN.VLANs(ctx)
	if err != nil || len(vlans) != 1 {
		t.Fatalf("native VLAN inventory: %+v, %v", vlans, err)
	}
	before := vlans[0]
	untagged := slices.Clone(before.Untagged)
	slices.Reverse(untagged)
	// A bare existing declaration carries Expected and unchanged tagged membership.
	// Also supply the known untagged membership in reverse order to test set equality.
	intent := switches.VLANIntent{ID: 1, Expected: &before, Tagged: new([]string{}), Untagged: &untagged}
	ops := []changeset.Operation[switches.Mutation]{vlanBatchOperations()[0], {Step: 2, Mutation: switches.Mutation{
		Resource: "vlan", Action: "update", VLAN: &intent,
	}}}
	preview, err := service.PreviewChangeSet(ctx, ops)
	if err != nil || len(preview.Steps) != 2 || preview.Steps[0].Status != "planned" || preview.Steps[1].Status != "unchanged" {
		t.Fatalf("mixed preview: %+v, %v", preview, err)
	}
	fixture.mu.Lock()
	fixture.defaultVLANName = "Changed"
	fixture.mu.Unlock()
	result, err := service.CommitChangeSet(ctx, ops, &preview)
	if !errors.Is(err, switches.ErrConflict) || result.Attempted {
		t.Fatalf("stale protected VLAN in mixed commit: %+v, %v", result, err)
	}
	fixture.mu.Lock()
	posts := slices.Clone(fixture.posts)
	fixture.defaultVLANName = "Default"
	fixture.mu.Unlock()
	if len(posts) != 0 {
		t.Fatalf("mixed preview or stale commit wrote %v", posts)
	}
	result, err = service.CommitChangeSet(ctx, ops, &preview)
	if err != nil || !result.Attempted || len(result.Steps) != 2 || result.Steps[0].Status != "verified" ||
		result.Steps[1].Status != "unchanged" || result.Steps[1].Persistence != nil {
		t.Fatalf("mixed commit: %+v, %v", result, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if !slices.Equal(fixture.posts, []string{"vlan_confAdd"}) {
		t.Fatalf("mixed commit wrote %v", fixture.posts)
	}
}

func TestGS308TVLANChangeSetUsesProjectedStateAndRotatesToken(t *testing.T) {
	ctx := context.Background()
	conn, fixture := openVLANBatchFixture(t, ctx)
	service := requireVLANBatch(t, conn)
	ops := vlanBatchOperations()

	preview, err := service.PreviewChangeSet(ctx, ops[:2])
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Steps) != 2 || preview.Steps[0].Status != "planned" || preview.Steps[1].Step != 3 ||
		preview.Steps[1].Status != "planned" || len(preview.Steps[1].Warnings) == 0 {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	before, ok := preview.Steps[1].Before.(switches.VLAN)
	if !ok || before.ID != 120 || before.Name != "Lab" || len(before.Tagged) != 0 {
		t.Fatalf("membership was not planned against the created VLAN: %+v", preview.Steps[1])
	}
	fixture.mu.Lock()
	homeReads, previewWrites := fixture.homeReads, len(fixture.posts)
	fixture.mu.Unlock()
	if previewWrites != 0 {
		t.Fatalf("preview attempted %d writes", previewWrites)
	}

	result, err := service.CommitChangeSet(ctx, ops[:2], &preview)
	if err != nil || !result.Attempted || len(result.Steps) != 2 {
		t.Fatalf("commit: %+v, %v", result, err)
	}
	for _, step := range result.Steps {
		want := changeset.Persistence{SaveMode: "automatic"}
		if step.Status != "verified" || step.Persistence == nil || *step.Persistence != want {
			t.Fatalf("unexpected verified disposition: %+v", step)
		}
	}
	after, ok := result.Steps[1].After.(switches.VLAN)
	if !ok || !slices.Equal(after.Tagged, []string{"g7"}) {
		t.Fatalf("membership was not verified: %+v", result.Steps[1])
	}
	fixture.mu.Lock()
	nativePosts, tokenFetches, tagged := slices.Clone(fixture.posts), fixture.homeReads-homeReads, fixture.tagged
	fixture.mu.Unlock()
	if !tagged || !slices.Equal(nativePosts, []string{"vlan_confAdd", "vlan_membership"}) || tokenFetches != 1 {
		t.Fatalf("native operations = %v, token fetches = %d, tagged = %t", nativePosts, tokenFetches, tagged)
	}

	rename := changeset.Operation[switches.Mutation]{Step: 5, Mutation: switches.Mutation{
		Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 120, Name: new("Bench")},
	}}
	remove := ops[2]
	remove.Step = 6
	result, err = service.CommitChangeSet(ctx, []changeset.Operation[switches.Mutation]{rename, remove}, nil)
	if err != nil || !result.Attempted || len(result.Steps) != 2 || result.Steps[0].Status != "verified" ||
		result.Steps[1].Status != "verified" || result.Steps[1].After != nil {
		t.Fatalf("rename and delete without preview: %+v, %v", result, err)
	}
	result, err = service.CommitChangeSet(ctx, []changeset.Operation[switches.Mutation]{remove}, nil)
	if err != nil || result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "unchanged" ||
		result.Steps[0].Persistence != nil {
		t.Fatalf("delete absent VLAN: %+v, %v", result, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if !slices.Equal(fixture.posts, []string{"vlan_confAdd", "vlan_membership", "vlan_conf", "vlan_confDel"}) || fixture.name != "" {
		t.Fatalf("expected only one native deletion; writes %v, VLAN %q", fixture.posts, fixture.name)
	}
}

func TestGS308TVLANChangeSetPreflightRejectsBeforeAnyWrite(t *testing.T) {
	for _, test := range []struct {
		name    string
		wantErr error
		edit    func([]changeset.Operation[switches.Mutation], *vlanBatchFixture)
	}{
		{"affected port is in a LAG", switches.ErrConflict, func(_ []changeset.Operation[switches.Mutation], f *vlanBatchFixture) {
			f.lagMember = true
		}},
		{"interface write unsupported", switches.ErrUnsupported, func(ops []changeset.Operation[switches.Mutation], _ *vlanBatchFixture) {
			ops[1].Mutation = switches.Mutation{Resource: "interface", Action: "update",
				Interface: &switches.InterfaceIntent{Port: "g7", PVID: new(120)}}
		}},
		{"force unsupported", switches.ErrUnsupported, func(ops []changeset.Operation[switches.Mutation], _ *vlanBatchFixture) {
			ops[1].Force = true
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			conn, fixture := openVLANBatchFixture(t, ctx)
			service := requireVLANBatch(t, conn)
			ops := vlanBatchOperations()[:2]
			fixture.mu.Lock()
			test.edit(ops, fixture)
			fixture.mu.Unlock()

			result, err := service.CommitChangeSet(ctx, ops, nil)
			if !errors.Is(err, test.wantErr) || result.Attempted || len(result.Steps) != 2 ||
				result.Steps[0].Status != "not_attempted" || result.Steps[1].Status != "failed_before_write" {
				t.Fatalf("preflight: %+v, %v", result, err)
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if len(fixture.posts) != 0 {
				t.Fatalf("preflight wrote %v", fixture.posts)
			}
		})
	}
}

func TestGS308TVLANChangeSetRejectsStalePreview(t *testing.T) {
	ctx := context.Background()
	conn, fixture := openVLANBatchFixture(t, ctx)
	service := requireVLANBatch(t, conn)
	ops := vlanBatchOperations()[:2]
	preview, err := service.PreviewChangeSet(ctx, ops)
	if err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	fixture.maxVLANs = 128
	fixture.mu.Unlock()

	result, err := service.CommitChangeSet(ctx, ops, &preview)
	if !errors.Is(err, switches.ErrConflict) || result.Attempted {
		t.Fatalf("stale commit: %+v, %v", result, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.posts) != 0 {
		t.Fatalf("stale preview wrote %v", fixture.posts)
	}
}

func TestGS308TVLANChangeSetReportsPartialReadback(t *testing.T) {
	for _, test := range []struct {
		name, status string
		posts        []string
		tagged       bool
		edit         func(*vlanBatchFixture)
	}{
		{"ack without membership readback", "uncertain", []string{"vlan_confAdd", "vlan_membership"}, false, func(f *vlanBatchFixture) {
			f.skipMembershipWrite = true
		}},
		{"unexpected PVID change", "uncertain", []string{"vlan_confAdd", "vlan_membership"}, true, func(f *vlanBatchFixture) {
			f.changePVIDAfterTag = true
		}},
		{"rotated token missing", "failed_before_write", []string{"vlan_confAdd"}, false, func(f *vlanBatchFixture) {
			f.loseTokenAfterCreate = true
		}},
		{"affected port joins a LAG", "failed_before_write", []string{"vlan_confAdd"}, false, func(f *vlanBatchFixture) {
			f.addLAGAfterCreate = true
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			conn, fixture := openVLANBatchFixture(t, ctx)
			service := requireVLANBatch(t, conn)
			fixture.mu.Lock()
			test.edit(fixture)
			fixture.mu.Unlock()

			result, err := service.CommitChangeSet(ctx, vlanBatchOperations(), nil)
			if !errors.Is(err, switches.ErrApplyUncertain) || !result.Attempted || len(result.Steps) != 3 {
				t.Fatalf("partial commit: %+v, %v", result, err)
			}
			first, second, third := result.Steps[0], result.Steps[1], result.Steps[2]
			want := changeset.Persistence{SaveMode: "automatic"}
			if first.Status != "verified" || first.Persistence == nil || *first.Persistence != want ||
				second.Status != test.status || second.After != nil || third.Status != "not_attempted" || third.Persistence != nil {
				t.Fatalf("unexpected partial dispositions: %+v", result.Steps)
			}
			if test.status == "uncertain" {
				if second.Persistence == nil || *second.Persistence != want ||
					!slices.ContainsFunc(second.Warnings, func(warning string) bool {
						return strings.Contains(warning, "VLAN 120") && strings.Contains(warning, "g7")
					}) {
					t.Fatalf("attempted membership lacks persistence or uncertain resource scope: %+v", second)
				}
			} else if second.Persistence != nil {
				t.Fatalf("unattempted membership got persistence: %+v", second)
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if !slices.Equal(fixture.posts, test.posts) || fixture.name != "Lab" || fixture.tagged != test.tagged {
				t.Fatalf("partial commit was not stopped: writes %v, VLAN %q, tagged %t", fixture.posts, fixture.name, fixture.tagged)
			}
		})
	}
}

func TestGS308TVLANChangeSetStopsWhenSerialReadbackDisappears(t *testing.T) {
	ctx := t.Context()
	conn, fixture := openVLANBatchFixture(t, ctx)
	service := requireVLANBatch(t, conn)
	fixture.mu.Lock()
	fixture.loseSerialAfterCreate = true
	fixture.mu.Unlock()

	result, err := service.CommitChangeSet(ctx, vlanBatchOperations()[:2], nil)
	if !errors.Is(err, switches.ErrApplyUncertain) || !result.Attempted || len(result.Steps) != 2 ||
		result.Steps[0].Status != "uncertain" || result.Steps[0].After != nil || result.Steps[1].Status != "not_attempted" {
		t.Fatalf("commit without readback identity: %+v, %v", result, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if !slices.Equal(fixture.posts, []string{"vlan_confAdd"}) || fixture.name != "Lab" || fixture.tagged {
		t.Fatalf("commit did not stop after identity became unverified: writes %v, VLAN %q, tagged %t", fixture.posts, fixture.name, fixture.tagged)
	}
}

func TestGS308TVLANChangeSetHonorsSerialLock(t *testing.T) {
	ctx := context.Background()
	conn, fixture := openVLANBatchFixture(t, ctx)
	service := requireVLANBatch(t, conn)
	lock, err := lockDeviceWrite(fixture.serial)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	result, err := service.CommitChangeSet(ctx, vlanBatchOperations()[:2], nil)
	if !errors.Is(err, switches.ErrConflict) || result.Attempted {
		t.Fatalf("commit while serial lock was held: %+v, %v", result, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.posts) != 0 {
		t.Fatalf("commit while locked wrote %v", fixture.posts)
	}
}

func TestGS308TVLANChangeSetExcludedByVerifiedOnly(t *testing.T) {
	conn, _ := openVLANBatchFixture(t, webmgmt.WithVerifiedOnly(context.Background()))
	if conn.ChangeSet != nil || conn.VLANWrite == nil {
		t.Fatal("verified-only connection must retain existing VLAN writes and exclude fixture-qualified change sets")
	}
}
