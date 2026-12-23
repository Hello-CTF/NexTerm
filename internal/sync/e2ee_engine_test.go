package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	gosync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/cron"
	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/memory"
	"github.com/Hello-CTF/NexTerm/internal/ai/skills"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

const e2eeTestPassword = "alice-pw-123"

// e2eeWorld is a server with one encrypted account, "alice".
type e2eeWorld struct {
	*testSyncServer
	account *e2eeAccount
	first   e2eeView
}

// e2eeClient is one native app.
type e2eeClient struct {
	*testDevice
	service *Service
}

func newE2EEWorld(t *testing.T) *e2eeWorld {
	t.Helper()
	server := newTestSyncServer(t)
	userID, _ := seedTestSyncUser(t, server.db, "alice", e2eeTestPassword)
	w := &e2eeWorld{testSyncServer: server}
	w.encrypt(t, userID)
	return w
}

func (w *e2eeWorld) encrypt(t *testing.T, userID string) {
	t.Helper()
	if err := w.db.GORM().Where("user_id = ?", userID).Delete(&store.UserDEK{}).Error; err != nil {
		t.Fatal(err)
	}
	w.account, w.first = encryptE2EEAccount(t, w.db.GORM(), userID)
}

func (w *e2eeWorld) config() RemoteConfig {
	return RemoteConfig{URL: w.URL, Username: "alice", Password: e2eeTestPassword}
}

func (w *e2eeWorld) link(t *testing.T, client *e2eeClient) LinkResult {
	t.Helper()
	result, err := client.service.LinkSet(context.Background(), LinkPatch{URL: testPtr(w.URL), Username: testPtr("alice"), Password: testPtr(e2eeTestPassword)})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// newcomer is signed in and has no keys.
func (w *e2eeWorld) newcomer(t *testing.T) *e2eeClient {
	t.Helper()
	instance := newTestInstance(t, true)
	client := &e2eeClient{testDevice: &testDevice{db: instance.db, vault: instance.vault, engine: instance.service.engine}, service: instance.service}
	if result := w.link(t, client); result.Connect != LinkConnectConnected {
		t.Fatalf("link = %+v", result)
	}
	return client
}

func (w *e2eeWorld) serverLog(t *testing.T) [][]byte {
	t.Helper()
	var rows []store.UserE2EELog
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).Order("idx").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	log := [][]byte{}
	for _, row := range rows {
		log = append(log, row.Entry)
	}
	return log
}

// firstDevice holds the keys the account was created with.
func (w *e2eeWorld) firstDevice(t *testing.T) *e2eeClient {
	t.Helper()
	client := w.newcomer(t)
	if err := client.service.E2EEInstallDevice(context.Background(), E2EEDevice{Keys: w.first.device, Pin: w.first.pin, Log: w.serverLog(t),
		ResetTokenHash: e2ee.ResetTokenHash(w.account.key.ResetToken())}); err != nil {
		t.Fatal(err)
	}
	return client
}

// approve adds a new device and lets it start from the approver's pin.
func (w *e2eeWorld) approve(t *testing.T, by *e2eeClient, label string) *e2eeClient {
	t.Helper()
	ctx := context.Background()
	client, keys := w.newcomer(t), must(e2ee.NewDevice())
	if err := by.service.E2EEChangeLog(ctx, func(state *e2ee.State, ring *e2ee.Keyring, device *e2ee.Device) (*e2ee.Change, string, error) {
		change, err := state.Add(device.Signer(), ring, keys.Member(label), 5)
		return change, "", err
	}); err != nil {
		t.Fatal(err)
	}
	_, _, pin, err := by.service.E2EESnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.service.E2EEInstallDevice(ctx, E2EEDevice{Keys: keys, Pin: pin, Log: w.serverLog(t), ResetTokenHash: e2ee.ResetTokenHash(w.account.key.ResetToken())}); err != nil {
		t.Fatal(err)
	}
	return client
}

func (c *e2eeClient) deviceID(t *testing.T) string {
	t.Helper()
	return c.saved(t).device.ID()
}

func (c *e2eeClient) saved(t *testing.T) *e2eeDevice {
	t.Helper()
	marks, err := c.db.SettingListPrefix(context.Background(), settingE2EEDevice)
	if err != nil || len(marks) != 1 {
		t.Fatalf("device rows = %d, %v", len(marks), err)
	}
	for key := range marks {
		device, err := c.engine.loadE2EEDevice(context.Background(), strings.TrimPrefix(key, settingE2EEDevice))
		if err != nil {
			t.Fatal(err)
		}
		return device
	}
	return nil
}

func (c *e2eeClient) round(t *testing.T) SyncReport {
	t.Helper()
	report, err := c.service.Sync(context.Background())
	if err != nil {
		t.Fatalf("sync: %v (warnings=%v)", err, report.Warnings)
	}
	return report
}

// stopped expects a round of the engine to stop in a state. It bypasses the service, which notes the failure at the link.
func (c *e2eeClient) stopped(t *testing.T, w *e2eeWorld, want E2EEState) {
	t.Helper()
	_, err := c.engine.Sync(context.Background(), w.config())
	if got := e2eeStateOf(err); got != want {
		t.Fatalf("round stopped with state %q (%v), want %q", got, err, want)
	}
	if status, err := c.service.Status(context.Background()); err != nil || status.Encryption != want {
		t.Fatalf("status shows %q (%v), want %q", status.Encryption, err, want)
	}
}

// dump returns every row of the local database except the settings with one of the prefixes.
func (c *e2eeClient) dump(t *testing.T, without ...string) string {
	t.Helper()
	database := c.db.DB()
	names, err := database.Query("SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	tables := []string{}
	for names.Next() {
		var name string
		if err := names.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	_ = names.Close()
	var out strings.Builder
	for _, table := range tables {
		rows, err := database.Query(`SELECT * FROM "` + table + `"`)
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		lines := []string{}
		for rows.Next() {
			values, targets := make([]any, len(columns)), make([]any, len(columns))
			for i := range values {
				targets[i] = &values[i]
			}
			if err := rows.Scan(targets...); err != nil {
				t.Fatal(err)
			}
			line := fmt.Sprintf("%s %q", table, values)
			if !slices.ContainsFunc(without, func(prefix string) bool { return strings.Contains(line, `"`+prefix) }) {
				lines = append(lines, line)
			}
		}
		_ = rows.Close()
		slices.Sort(lines)
		out.WriteString(strings.Join(lines, "\n") + "\n")
	}
	return out.String()
}

// accept confirms the restored server that the status shows.
func (c *e2eeClient) accept(t *testing.T, unknown E2EEUnknownChoice, unknownToken ...string) (E2EERestoreResult, error) {
	t.Helper()
	request := E2EERestoreRequest{Unknown: unknown, UnknownToken: strings.Join(unknownToken, "")}
	if shown := must(c.service.Status(context.Background())).EncryptionServer; shown != nil {
		request.Token = shown.Token
	}
	return c.service.E2EEAcceptRestored(context.Background(), request)
}

func (c *e2eeClient) snippet(t *testing.T, id string) string {
	t.Helper()
	row, err := c.db.SnippetGet(context.Background(), id)
	if err != nil {
		return ""
	}
	return row.Name
}

// requireNoOrdinaryRequests checks for requests that an encrypted account must never cause.
func requireNoOrdinaryRequests(t *testing.T, paths []string) {
	t.Helper()
	for _, path := range paths {
		if path == "/auth/dek" || path == "/auth/password" || strings.HasPrefix(path, "/sync/v2/") {
			t.Fatalf("request to %s for an encrypted account: %v", path, paths)
		}
	}
}

func rewrite[T any](t *testing.T, response *httptest.ResponseRecorder, change func(*T)) {
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Error(err)
		return
	}
	change(&value)
	response.Body.Reset()
	response.Body.Write(must(json.Marshal(value)))
}

// open returns the object the server stores under id.
func (w *e2eeWorld) open(t *testing.T, client *e2eeClient, id string) e2ee.Object {
	t.Helper()
	saved := client.saved(t)
	keys := must(saved.state.Unlock(saved.device))
	var row store.UserE2EEObject
	if err := w.db.GORM().Where("user_id = ? AND wire_id = ?", w.account.userID, keys.WireID(id)).First(&row).Error; err != nil {
		t.Fatalf("object %s: %v", id, err)
	}
	return must(keys.Open(row.WireID, row.Blob))
}

// store commits objects as another device of the account that runs a different build. Blobs are taken as they are.
func (w *e2eeWorld) store(t *testing.T, client *e2eeClient, change func(keys *e2ee.Keyring) []WireObject) {
	t.Helper()
	err := client.service.withEncrypted(context.Background(), func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		if err := session.verify(context.Background(), config, session); err != nil {
			return err
		}
		_, err := a.commit(context.Background(), e2eeStep{objects: change(a.keys)})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func sealed(keys *e2ee.Keyring, kind, id string, content []byte) WireObject {
	wire, blob, err := keys.Seal(e2ee.Object{Kind: kind, ID: id, Content: content})
	if err != nil {
		panic(err)
	}
	return WireObject{ID: wire, Blob: blob}
}

func enableAllKinds(t *testing.T, client *e2eeClient, userID string) {
	t.Helper()
	for _, spec := range optInSpecs {
		if err := spec.set(client.db, context.Background(), userID, true); err != nil {
			t.Fatal(err)
		}
	}
}

func putEveryKind(t *testing.T, client *e2eeClient, userID string) (deleted string, transcript []byte) {
	t.Helper()
	ctx := context.Background()
	device := client.testDevice
	group, credential, deleted := ids.New(), ids.New(), ids.New()
	putDeviceCredential(t, device, credential, "root", "hunter2", 100)
	putDeviceGroup(t, device, group, nil, "servers", 100)
	putDeviceAsset(t, device, store.AssetRow{ID: ids.New(), GroupID: &group, CredID: &credential, Kind: "ssh", Name: "web", CreatedAt: 100, UpdatedAt: 100})
	putDeviceSnippet(t, device, deleted, "to delete", "true", 100)
	if _, err := device.db.SnippetCreateContent(ctx, "multi", store.SnippetContent{Description: "d", Steps: []store.SnippetStep{
		{ID: "a", Name: "one", Command: "echo 1"}, {ID: "b", Name: "two", Command: "echo 2"}}}, nil, 0); err != nil {
		t.Fatal(err)
	}
	transcript = make([]byte, 5<<20)
	for i := range transcript {
		transcript[i] = byte('a' + (i*i/7)%23)
	}
	putDeviceTranscript(t, device, ids.New(), 100, testPtr(int64(200)), transcript, true)
	putDeviceKnownHost(t, device, ids.New(), "web.example.com", 22, "ssh-ed25519", "SHA256:abc", 100)
	putDeviceSealedAIProfile(t, device, ids.New(), "model", "sk-secret", 100)
	putPreferenceSetting(t, device, guard.PermissionSettingKey, `{"mode":"silent","dangerRules":["rm -rf /"]}`, 100)
	putPreferenceSetting(t, device, "prefs.user."+userID+".keybinding.newTerminal", `"Mod+Shift+t"`, 100)
	grants, err := guard.NewGrants(ctx, device.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := grants.AddRule(ctx, "dev-1", "write_file", "/var/log/**", guard.RuleScope{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := device.db.StateRuleSave(ctx, syncedStateRuleInput(`Continue\?`)); err != nil {
		t.Fatal(err)
	}
	description, body := "Check the disks", "Run df -h and report."
	if _, err := deviceSkills(t, device).SaveOverride(ctx, skills.OverrideInput{Name: "disk-check", Description: &description, Body: &body}); err != nil {
		t.Fatal(err)
	}
	if _, err := deviceMemory(t, device).Create(ctx, localMemoryScope, memory.CreateInput{Topic: "deploy", Content: "api runs on port 8080"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := deviceCron(t, device).Create(ctx, cron.Job{ID: "job-1", SessionID: "session-a", Name: "disk report", Prompt: "report", Schedule: "0 9 * * *",
		Timezone: "UTC", Enabled: true, Timeout: time.Minute, CreatedAt: now, UpdatedAt: now, ConfigUpdatedAt: now.Add(-time.Minute), NextRunAt: now.Add(time.Hour)}, 4); err != nil {
		t.Fatal(err)
	}
	configureVoice(t, device)
	return deleted, transcript
}

func (c *e2eeClient) objects(t *testing.T, userID string) map[string]string {
	t.Helper()
	report := &SyncReport{}
	collected, err := c.engine.collectLocalObjects(context.Background(), report, allKindOptIn(), userID)
	if err != nil || len(report.Warnings) != 0 {
		t.Fatalf("collect: %v %v", err, report.Warnings)
	}
	out := map[string]string{}
	for id, object := range collected {
		out[id] = object.kind + " " + string(object.plaintext)
	}
	return out
}

// One account with every kind of object, a deletion, a large recording, an object of a later version and one that
// nobody can read, synced between two devices.
func TestE2EEDevicesShareEveryKind(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "phone")
	enableAllKinds(t, a, w.account.userID)
	enableAllKinds(t, b, w.account.userID)
	deleted, _ := putEveryKind(t, a, w.account.userID)
	a.round(t)
	b.round(t)
	if b.snippet(t, deleted) != "to delete" {
		t.Fatal("the snippet did not arrive")
	}
	if err := a.engine.syncTombstonePut(ctx, deleted, KindSnippet, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := a.db.GORM().Where("id = ?", deleted).Delete(&store.SnippetRow{}).Error; err != nil {
		t.Fatal(err)
	}
	a.round(t)

	unknownID, unreadableID := ids.New(), ids.New()
	w.store(t, a, func(keys *e2ee.Keyring) []WireObject {
		unreadable := sealed(keys, KindSnippet, unreadableID, []byte("{}"))
		unreadable.Blob[len(unreadable.Blob)-1] ^= 1
		return []WireObject{sealed(keys, "hologram", unknownID, []byte(`{"from":"3.0"}`)), unreadable}
	})
	before := w.account.rows(t)

	report := b.round(t)
	if report.DecryptFailed != 1 || len(report.Warnings) != 2 {
		t.Fatalf("report = %+v, want one unreadable object and a warning about the newer one", report)
	}
	a.round(t)
	kinds := map[string]bool{}
	want, got := a.objects(t, w.account.userID), b.objects(t, w.account.userID)
	for id, object := range want {
		kinds[strings.SplitN(object, " ", 2)[0]] = true
		if got[id] != object {
			t.Errorf("object %s differs: %.80q and %.80q", id, object, got[id])
		}
	}
	if len(got) != len(want) {
		t.Errorf("devices hold %d and %d objects", len(want), len(got))
	}
	for _, kind := range objectKinds {
		if !kinds[kind] {
			t.Errorf("no object of kind %s was tested", kind)
		}
	}
	if w.account.rows(t) != before {
		t.Fatal("reading the new objects changed the server")
	}

	// A local object with the id of the unreadable or the unknown one must not replace it.
	putDeviceSnippet(t, b.testDevice, unreadableID, "mine", "true", time.Now().UnixMilli())
	putDeviceSnippet(t, b.testDevice, unknownID, "mine", "true", time.Now().UnixMilli())
	if report := b.round(t); report.Pushed != 0 || w.account.rows(t) != before {
		t.Fatalf("held objects were overwritten: %+v", report)
	}

	// A later build knows the kind and reads the object again without a new listing from the server's side.
	previous := objectKinds
	objectKinds = append(slices.Clone(previous), "hologram")
	t.Cleanup(func() { objectKinds = previous })
	if report := b.round(t); report.Pulled == 0 {
		t.Fatalf("the held objects were not read again: %+v", report)
	}
	requireNoOrdinaryRequests(t, w.takePaths())
}

func TestE2EEIdleRoundAsksOnce(t *testing.T) {
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	putDeviceSnippet(t, a.testDevice, ids.New(), "one", "true", 100)
	a.round(t)
	a.round(t)
	w.takeRequests()
	before := a.dump(t, settingLink)
	a.round(t)
	if paths := w.takePaths(); !slices.Equal(paths, []string{"/sync/e2ee/state"}) {
		t.Fatalf("idle round sent %v", paths)
	}
	if a.dump(t, settingLink) != before {
		t.Fatal("an idle round changed local data")
	}
	// A restarted app keeps the shortcut and signs in with the saved session.
	restarted := New(a.db, a.vault, WithMetadata("test", true))
	if !restarted.probeSavedLinkLocked(context.Background()) {
		t.Fatal("no saved link")
	}
	if _, err := restarted.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if paths := w.takePaths(); !slices.Equal(paths, []string{"/auth/me", "/sync/e2ee/state"}) {
		t.Fatalf("restart sent %v", paths)
	}
}

// Nothing a hostile server answers may be applied, and nothing may be sent to it.
func TestE2EEHostileServer(t *testing.T) {
	type step struct {
		name string
		want E2EEState
		// pinned: the answer contains a genuine newer state, whose pin may be stored before the attack shows.
		pinned bool
		// prepare runs after both devices are in sync; it returns the change of the answers.
		prepare func(t *testing.T, w *e2eeWorld, a, b *e2eeClient) func(proxiedRequest, *httptest.ResponseRecorder)
	}
	write := func(t *testing.T, client *e2eeClient, names ...string) []string {
		out := []string{}
		for _, name := range names {
			id := ids.New()
			out = append(out, id)
			putDeviceSnippet(t, client.testDevice, id, name, "true", time.Now().UnixMilli())
		}
		client.round(t)
		return out
	}
	state := func(t *testing.T, w *e2eeWorld, log, manifest int64) (out E2EEStateResponse) {
		w.account.post(t, "state", E2EEStateRequest{Protocol: 1, KnownLogLength: log, KnownManifestVersion: manifest}, &out)
		return out
	}
	ordinary := func(paths ...string) func(proxiedRequest, *httptest.ResponseRecorder) {
		return func(request proxiedRequest, response *httptest.ResponseRecorder) {
			if slices.Contains(paths, request.path) {
				response.Body = bytes.NewBuffer(bytes.ReplaceAll(response.Body.Bytes(), []byte(`"e2ee_mode":"active"`), []byte(`"e2ee_mode":"ordinary"`)))
			}
		}
	}
	replay := func(old E2EEStateResponse) func(proxiedRequest, *httptest.ResponseRecorder) {
		return func(request proxiedRequest, response *httptest.ResponseRecorder) {
			if request.path == "/sync/e2ee/state" {
				var asked E2EEStateRequest
				_ = json.Unmarshal(request.body, &asked)
				answer := old
				answer.Log = answer.Log[min(asked.KnownLogLength, int64(len(answer.Log))):]
				response.Body = bytes.NewBuffer(must(json.Marshal(answer)))
			}
		}
	}
	for _, test := range []step{
		{name: "older log and manifest", want: E2EEStateRestored, prepare: func(t *testing.T, w *e2eeWorld, a, b *e2eeClient) func(proxiedRequest, *httptest.ResponseRecorder) {
			old := state(t, w, 0, math.MaxInt64)
			w.approve(t, b, "third")
			write(t, b, "new")
			a.round(t)
			return replay(old)
		}},
		{name: "two histories", want: E2EEStateRestored, prepare: func(t *testing.T, w *e2eeWorld, a, b *e2eeClient) func(proxiedRequest, *httptest.ResponseRecorder) {
			backup := w.backup(t)
			write(t, b, "seen by b only")
			write(t, b, "and more")
			other := state(t, w, 0, 0)
			w.restore(t, backup)
			write(t, a, "seen by a only")
			return replay(other)
		}},
		{name: "object left out of the list", want: E2EEStateRollback, pinned: true, prepare: func(t *testing.T, w *e2eeWorld, a, b *e2eeClient) func(proxiedRequest, *httptest.ResponseRecorder) {
			write(t, b, "one", "two")
			return func(request proxiedRequest, response *httptest.ResponseRecorder) {
				if request.path == "/sync/e2ee/ids" {
					rewrite(t, response, func(answer *E2EEIDsResponse) { answer.Entries = answer.Entries[1:] })
				}
			}
		}},
		{name: "blobs swapped", want: E2EEStateRollback, pinned: true, prepare: func(t *testing.T, w *e2eeWorld, a, b *e2eeClient) func(proxiedRequest, *httptest.ResponseRecorder) {
			write(t, b, "one", "two")
			return func(request proxiedRequest, response *httptest.ResponseRecorder) {
				if request.path == "/sync/e2ee/pull" {
					rewrite(t, response, func(answer *E2EEPullResponse) {
						answer.Objects[0].Blob, answer.Objects[1].Blob = answer.Objects[1].Blob, answer.Objects[0].Blob
					})
				}
			}
		}},
		{name: "old blob", want: E2EEStateRollback, pinned: true, prepare: func(t *testing.T, w *e2eeWorld, a, b *e2eeClient) func(proxiedRequest, *httptest.ResponseRecorder) {
			id := write(t, b, "old name")[0]
			var old store.UserE2EEObject
			saved := b.saved(t)
			wire := must(saved.state.Unlock(saved.device)).WireID(id)
			if err := w.db.GORM().Where("wire_id = ?", wire).First(&old).Error; err != nil {
				t.Fatal(err)
			}
			a.round(t)
			putDeviceSnippet(t, b.testDevice, id, "new name", "true", time.Now().UnixMilli()+1000)
			b.round(t)
			return func(request proxiedRequest, response *httptest.ResponseRecorder) {
				if request.path == "/sync/e2ee/pull" {
					rewrite(t, response, func(answer *E2EEPullResponse) { answer.Objects[0].Blob = old.Blob })
				}
			}
		}},
		{name: "requested object withheld", want: E2EEStateRollback, pinned: true, prepare: func(t *testing.T, w *e2eeWorld, a, b *e2eeClient) func(proxiedRequest, *httptest.ResponseRecorder) {
			write(t, b, "one")
			return func(request proxiedRequest, response *httptest.ResponseRecorder) {
				if request.path == "/sync/e2ee/pull" {
					rewrite(t, response, func(answer *E2EEPullResponse) { answer.Objects = nil })
				}
			}
		}},
		{name: "signature of a removed device", want: E2EEStateRollback, prepare: func(t *testing.T, w *e2eeWorld, a, b *e2eeClient) func(proxiedRequest, *httptest.ResponseRecorder) {
			removed := *b.saved(t)
			removedID := b.deviceID(t)
			if err := a.service.E2EEChangeLog(context.Background(), func(state *e2ee.State, keys *e2ee.Keyring, device *e2ee.Device) (*e2ee.Change, string, error) {
				change, err := state.Revoke(device.Signer(), keys, removedID, 9)
				return change, "", err
			}); err != nil {
				t.Fatal(err)
			}
			a.round(t)
			// The server and the removed device continue the history with the keys that device still has.
			pin := stolenPin(removed.pin, a.saved(t).pin)
			manifest, _, err := removed.state.SignManifest(removed.device, &pin, nil)
			if err != nil {
				t.Fatal(err)
			}
			return func(request proxiedRequest, response *httptest.ResponseRecorder) {
				if request.path == "/sync/e2ee/state" {
					rewrite(t, response, func(answer *E2EEStateResponse) {
						answer.ManifestVersion++
						answer.Manifests = []E2EEManifest{{Version: answer.ManifestVersion, Manifest: manifest}}
					})
				}
			}
		}},
		{name: "invented log entry", want: E2EEStateRollback, prepare: func(t *testing.T, w *e2eeWorld, a, b *e2eeClient) func(proxiedRequest, *httptest.ResponseRecorder) {
			return func(request proxiedRequest, response *httptest.ResponseRecorder) {
				if request.path == "/sync/e2ee/state" {
					rewrite(t, response, func(answer *E2EEStateResponse) {
						answer.Log, answer.LogLength = append(answer.Log, []byte("made up")), answer.LogLength+1
					})
				}
			}
		}},
		{name: "manifests cut off", want: E2EEStateRestored, prepare: func(t *testing.T, w *e2eeWorld, a, b *e2eeClient) func(proxiedRequest, *httptest.ResponseRecorder) {
			write(t, b, "one")
			write(t, b, "two")
			return func(request proxiedRequest, response *httptest.ResponseRecorder) {
				if request.path == "/sync/e2ee/state" {
					rewrite(t, response, func(answer *E2EEStateResponse) {
						if len(answer.Manifests) > 1 {
							answer.Manifests = answer.Manifests[1:]
						}
					})
				}
			}
		}},
		{name: "pages that never end", want: E2EEStateRollback, prepare: func(t *testing.T, w *e2eeWorld, a, b *e2eeClient) func(proxiedRequest, *httptest.ResponseRecorder) {
			write(t, b, "one")
			return func(request proxiedRequest, response *httptest.ResponseRecorder) {
				if request.path == "/sync/e2ee/state" {
					rewrite(t, response, func(answer *E2EEStateResponse) { answer.Manifests, answer.ManifestsMore = nil, true })
				}
			}
		}},
		{name: "state claims an ordinary account", want: E2EEStateDowngraded, prepare: func(t *testing.T, w *e2eeWorld, a, b *e2eeClient) func(proxiedRequest, *httptest.ResponseRecorder) {
			return func(request proxiedRequest, response *httptest.ResponseRecorder) {
				if request.path == "/sync/e2ee/state" {
					rewrite(t, response, func(answer *E2EEStateResponse) { answer.Mode = "ordinary" })
				}
			}
		}},
		{name: "ordinary server that refuses the encrypted protocol", want: E2EEStateDowngraded, prepare: func(t *testing.T, w *e2eeWorld, a, b *e2eeClient) func(proxiedRequest, *httptest.ResponseRecorder) {
			hide := ordinary("/auth/me")
			return func(request proxiedRequest, response *httptest.ResponseRecorder) {
				hide(request, response)
				if strings.HasPrefix(request.path, "/sync/e2ee/") {
					response.Code = http.StatusNotFound
				}
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newE2EEWorld(t)
			a := w.firstDevice(t)
			b := w.approve(t, a, "second")
			write(t, a, "shared")
			b.round(t)
			a.round(t)
			answer := test.prepare(t, w, a, b)
			putDeviceSnippet(t, a.testDevice, ids.New(), "secret that must stay here", "true", time.Now().UnixMilli())
			skip := []string{}
			if test.pinned {
				skip = append(skip, settingE2EEPin)
			}
			genuine := b.saved(t).pin
			local, remote, version := a.dump(t, skip...), w.account.rows(t), a.saved(t).pin.Version()
			w.setAnswer(answer)
			w.takeRequests()
			for range 2 {
				a.stopped(t, w, test.want)
			}
			paths := w.takePaths()
			requireNoOrdinaryRequests(t, paths)
			if slices.Contains(paths, "/sync/e2ee/commit") {
				t.Fatalf("the device wrote to the server: %v", paths)
			}
			if a.dump(t, skip...) != local || a.saved(t).pin.Version() < version {
				t.Fatal("the device changed local data")
			}
			if test.pinned && a.saved(t).pin != genuine {
				t.Fatal("the pin is not the one of the other device")
			}
			if w.account.rows(t) != remote {
				t.Fatal("the server data changed")
			}
		})
	}
}

// backup and restore copy the encrypted account the way an administrator would.
func (w *e2eeWorld) backup(t *testing.T) []any {
	t.Helper()
	rows := []any{&[]store.UserE2EE{}, &[]store.UserE2EELog{}, &[]store.UserE2EEManifest{}, &[]store.UserE2EEObject{}}
	for _, row := range rows {
		if err := w.db.GORM().Where("user_id = ?", w.account.userID).Find(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	return rows
}

func (w *e2eeWorld) restore(t *testing.T, backup []any) {
	t.Helper()
	for i, model := range []any{&store.UserE2EE{}, &store.UserE2EELog{}, &store.UserE2EEManifest{}, &store.UserE2EEObject{}} {
		if err := w.db.GORM().Where("user_id = ?", w.account.userID).Delete(model).Error; err != nil {
			t.Fatal(err)
		}
		if reflect.ValueOf(backup[i]).Elem().Len() > 0 {
			if err := w.db.GORM().Create(backup[i]).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A device that knows the account as encrypted does not become an ordinary one at sign-in, not even for a server that
// offers a data key under another user id.
func TestE2EEDowngradeAtSignIn(t *testing.T) {
	ctx := context.Background()
	for _, renamed := range []bool{false, true} {
		t.Run(fmt.Sprintf("renamed=%v", renamed), func(t *testing.T) {
			w := newE2EEWorld(t)
			a := w.firstDevice(t)
			putDeviceSnippet(t, a.testDevice, ids.New(), "secret", "true", 100)
			a.round(t)
			w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
				switch request.path {
				case "/auth/login", "/auth/me":
					rewrite(t, response, func(answer *map[string]any) {
						delete(*answer, "e2ee_mode")
						if renamed {
							(*answer)["user"] = map[string]string{"id": "somebody-new", "username": "alice"}
						}
					})
				case "/auth/dek":
					_, envelopes := newTestUserDEKEnvelopes(t, e2eeTestPassword)
					response.Code = http.StatusOK
					response.Body = bytes.NewBuffer(must(json.Marshal(map[string]any{"dek_envelope": envelopes.DEKEnvelope,
						"kdf_salt": envelopes.KDFSalt, "kdf_params": envelopes.KDFParams})))
				}
			})
			a.engine.resetSession()
			want, text := E2EEStateDowngraded, "server says that it is not"
			if renamed {
				want, text = E2EEStateOtherAccount, "presents a different account"
			}
			local, remote := a.dump(t), w.account.rows(t)
			w.takeRequests()
			for range 2 {
				a.stopped(t, w, want)
			}
			paths := w.takePaths()
			requireNoOrdinaryRequests(t, paths)
			if slices.Contains(paths, "/sync/e2ee/commit") || w.account.rows(t) != remote || a.dump(t) != local {
				t.Fatalf("the downgraded account was used: %v", paths)
			}
			if got := len(slices.DeleteFunc(slices.Clone(paths), func(path string) bool { return path != "/auth/login" })); got != 1 {
				t.Fatalf("%d sign-ins for two rounds", got)
			}
			// Neither other commands nor a password change reach the server.
			if _, err := a.service.Remote().ChangeMyPassword(ctx, e2eeTestPassword, "another-password"); e2eeStateOf(err) != want {
				t.Fatalf("password change: %v", err)
			}
			if _, err := a.service.Remote().ListDevices(ctx); e2eeStateOf(err) != want {
				t.Fatalf("remote call: %v", err)
			}
			if _, _, err := a.engine.testWait(ctx); e2eeStateOf(err) != want {
				t.Fatalf("wait: %v", err)
			}
			if result := w.link(t, a); !strings.Contains(result.LastError, text) {
				t.Fatalf("link result = %+v", result)
			}
			requireNoOrdinaryRequests(t, w.takePaths())
			w.setAnswer(nil)
			w.link(t, a)
			a.round(t)
		})
	}
}

func (e *Engine) testWait(ctx context.Context) (string, bool, error) {
	session, position, ok, err := e.remoteWaitTarget(ctx)
	if err != nil || !ok {
		return "", false, errors.Join(err, errors.New("no session"))
	}
	return session.wait(ctx, position)
}

// The account was encrypted on another device while this one had an ordinary session.
func TestE2EEOrdinaryDeviceFindsAccountEncrypted(t *testing.T) {
	ctx := context.Background()
	server := newTestSyncServer(t)
	userID, _ := seedTestSyncUser(t, server.db, "alice", e2eeTestPassword)
	w := &e2eeWorld{testSyncServer: server}
	client := w.newcomer(t)
	id := ids.New()
	putDeviceSnippet(t, client.testDevice, id, "kept", "true", 100)
	client.round(t)
	if saved, ok := client.engine.loadPersistedSession(ctx); !ok || len(saved.DEK) == 0 || saved.E2EE {
		t.Fatalf("saved ordinary session = %v, %v", saved != nil, ok)
	}
	w.encrypt(t, userID)
	w.takeRequests()
	logins := w.logins.Load()
	for range 2 {
		client.stopped(t, w, E2EEStateNeedsApproval)
	}
	if paths := w.takePaths(); !slices.Equal(paths, []string{"/auth/dek", "/auth/me"}) || w.logins.Load() != logins {
		t.Fatalf("requests = %v", paths)
	}
	if client.snippet(t, id) != "kept" {
		t.Fatal("local data was removed")
	}
	saved, ok := client.engine.loadPersistedSession(ctx)
	if !ok || len(saved.DEK) != 0 || !saved.E2EE {
		t.Fatal("the saved session still holds the data key")
	}
	// The state survives a restart, and an approval is enough to continue.
	restarted := New(client.db, client.vault, WithMetadata("test", true))
	if status, err := restarted.Status(ctx); err != nil || status.Encryption != E2EEStateNeedsApproval {
		t.Fatalf("status after a restart = %+v, %v", status, err)
	}
	client.service, client.engine = restarted, restarted.engine
	if err := restarted.E2EEInstallDevice(ctx, E2EEDevice{Keys: w.first.device, Pin: w.first.pin, Log: w.serverLog(t)}); err != nil {
		t.Fatal(err)
	}
	if report := client.round(t); report.Pushed != 1 {
		t.Fatalf("report = %+v", report)
	}
	if got := w.open(t, client, id); got.Kind != KindSnippet {
		t.Fatalf("stored object = %+v", got)
	}
}

func TestE2EEBrowserModeNeverOpensAnEncryptedAccount(t *testing.T) {
	w := newE2EEWorld(t)
	instance := newTestInstance(t, true, WithMetadata("test", false))
	_, err := instance.service.engine.Sync(context.Background(), w.config())
	if !errors.Is(err, account.ErrE2EEAccount) {
		t.Fatalf("sync = %v", err)
	}
	for _, request := range w.takeRequests() {
		if request.header.Get(e2eeSupportHeader) != "" || (request.path != "/auth/login" && request.path != "/auth/me") {
			t.Fatalf("request to %s", request.path)
		}
	}
	if instance.service.engine.hasSession() {
		t.Fatal("a session was kept")
	}
}

// The server may commit between the requests of a round. That is no attack; the round starts again.
func TestE2EERacesAreRetried(t *testing.T) {
	for _, path := range []string{"/sync/e2ee/state", "/sync/e2ee/ids", "/sync/e2ee/pull"} {
		t.Run(path, func(t *testing.T) {
			w := newE2EEWorld(t)
			a := w.firstDevice(t)
			b := w.approve(t, a, "second")
			putDeviceSnippet(t, b.testDevice, ids.New(), "first", "true", 100)
			b.round(t)
			late, mine := ids.New(), ids.New()
			putDeviceSnippet(t, a.testDevice, mine, "mine", "true", 100)
			putDeviceSnippet(t, b.testDevice, late, "late", "true", 100)
			// The answer to a is ready when b commits; the requests of b pass here too.
			var raced atomic.Bool
			w.setAnswer(func(request proxiedRequest, _ *httptest.ResponseRecorder) {
				if request.path == path && raced.CompareAndSwap(false, true) {
					if _, err := b.service.Sync(context.Background()); err != nil {
						t.Error(err)
					}
				}
			})
			report := a.round(t)
			if report.Conflicts != 1 || a.snippet(t, late) != "late" {
				t.Fatalf("report = %+v", report)
			}
			w.setAnswer(nil)
			b.round(t)
			if b.snippet(t, mine) != "mine" {
				t.Fatal("the push was lost")
			}
		})
	}
	t.Run("without end", func(t *testing.T) {
		w := newE2EEWorld(t)
		a := w.firstDevice(t)
		w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
			if request.path == "/sync/e2ee/ids" {
				rewrite(t, response, func(answer *E2EEIDsResponse) { answer.ManifestVersion++ })
			}
		})
		w.takeRequests()
		_, err := a.service.Sync(context.Background())
		var refused *ipc.Error
		if !errors.As(err, &refused) || e2eeStateOf(err) != "" {
			t.Fatalf("endless race = %v", err)
		}
		if paths := w.takePaths(); len(paths) != 2*maxSyncAttempts+1 { // and the one that links the session
			t.Fatalf("requests = %v", paths)
		}
	})
}

// The process ends, or an answer gets lost, at every point around a commit. The next round of a new process recognizes
// its own commit: nothing is lost, sent twice or taken for an attack.
func TestE2EECrashPoints(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		name string
		// stored are the rows of an earlier moment that the crash leaves in place.
		stored func(before, after map[string]string) map[string]string
		lost   bool
	}{
		{name: "answer to the commit lost", lost: true},
		{name: "after the commit, before the pin", stored: func(before, _ map[string]string) map[string]string { return before }},
		{name: "after the pin, before sync_state", stored: func(before, after map[string]string) map[string]string {
			out := map[string]string{}
			for key, value := range before {
				out[key] = value
				if strings.HasPrefix(key, settingE2EEPrefix) {
					out[key] = after[key]
				}
			}
			return out
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newE2EEWorld(t)
			a := w.firstDevice(t)
			b := w.approve(t, a, "second")
			putDeviceSnippet(t, a.testDevice, ids.New(), "old", "true", 100)
			a.round(t)
			a.round(t)
			settings := func() map[string]string { return must(a.db.SettingListPrefix(ctx, "sync.")) }
			var states []store.SyncState
			if err := a.db.GORM().Find(&states).Error; err != nil {
				t.Fatal(err)
			}
			before := settings()
			id := ids.New()
			putDeviceSnippet(t, a.testDevice, id, "new", "true", 100)
			if test.lost {
				w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
					if request.path == "/sync/e2ee/commit" {
						response.Code = http.StatusBadGateway
					}
				})
				if _, err := a.service.Sync(ctx); err == nil {
					t.Fatal("the lost answer went unnoticed")
				}
				w.setAnswer(nil)
			} else {
				a.round(t)
				if err := a.db.SettingSetMany(ctx, test.stored(before, settings())); err != nil {
					t.Fatal(err)
				}
				if err := a.db.GORM().Where("1 = 1").Delete(&store.SyncState{}).Error; err != nil {
					t.Fatal(err)
				}
				if err := a.db.GORM().Create(&states).Error; err != nil {
					t.Fatal(err)
				}
			}
			committed := w.account.rows(t)
			restarted := New(a.db, a.vault, WithMetadata("test", true))
			a.service, a.engine = restarted, restarted.engine
			report := a.round(t)
			if report.Pushed != 0 || report.Applied != 0 || report.Conflicts != 0 || w.account.rows(t) != committed {
				t.Fatalf("the device did not recognize its commit: %+v", report)
			}
			b.round(t)
			if b.snippet(t, id) != "new" {
				t.Fatal("the other device misses the object")
			}
			a.round(t)
			w.takeRequests()
			a.round(t)
			if paths := w.takePaths(); !slices.Equal(paths, []string{"/sync/e2ee/state"}) {
				t.Fatalf("the device does not settle: %v", paths)
			}
		})
	}
}

// A device that lost objects between storing the pin and applying them fetches them in the next round.
func TestE2EECrashBeforeApplying(t *testing.T) {
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "second")
	a.round(t)
	a.round(t)
	id := ids.New()
	putDeviceSnippet(t, b.testDevice, id, "late", "true", 100)
	b.round(t)
	w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
		if request.path == "/sync/e2ee/pull" {
			response.Code = http.StatusBadGateway
		}
	})
	if _, err := a.service.Sync(context.Background()); err == nil {
		t.Fatal("no error")
	}
	w.setAnswer(nil)
	if a.saved(t).pin.Version() != b.saved(t).pin.Version() {
		t.Fatal("the pin was not stored before the objects")
	}
	a.round(t)
	if a.snippet(t, id) != "late" {
		t.Fatal("the object was skipped")
	}
}

func TestE2EERemovedDeviceStops(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "second")
	id := ids.New()
	putDeviceSnippet(t, a.testDevice, id, "shared", "true", 100)
	a.round(t)
	b.round(t)
	removed := b.deviceID(t)
	if err := a.service.E2EEChangeLog(ctx, func(state *e2ee.State, keys *e2ee.Keyring, device *e2ee.Device) (*e2ee.Change, string, error) {
		change, err := state.Revoke(device.Signer(), keys, removed, 9)
		return change, "", err
	}); err != nil {
		t.Fatal(err)
	}
	after := ids.New()
	putDeviceSnippet(t, a.testDevice, after, "after", "true", 100)
	a.round(t)
	putDeviceSnippet(t, b.testDevice, ids.New(), "too late", "true", 100)
	// The removal ended its session, so it signs in again.
	local, remote := b.dump(t, settingLinkSession), w.account.rows(t)
	for range 2 {
		b.stopped(t, w, E2EEStateRemoved)
	}
	if b.dump(t, settingLinkSession) != local || w.account.rows(t) != remote || b.snippet(t, id) != "shared" {
		t.Fatal("the removed device changed something")
	}
	if a.round(t); a.saved(t).state.Epoch() != 2 {
		t.Fatalf("epoch = %d", a.saved(t).state.Epoch())
	}
	// The user approves the device again. It gets new keys and catches up.
	keys := must(e2ee.NewDevice())
	if err := a.service.E2EEChangeLog(ctx, func(state *e2ee.State, ring *e2ee.Keyring, device *e2ee.Device) (*e2ee.Change, string, error) {
		change, err := state.Add(device.Signer(), ring, keys.Member("again"), 10)
		return change, "", err
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.service.E2EEInstallDevice(ctx, E2EEDevice{Keys: keys, Pin: a.saved(t).pin, Log: w.serverLog(t)}); err != nil {
		t.Fatal(err)
	}
	b.round(t)
	if b.snippet(t, after) != "after" {
		t.Fatal("the device did not catch up")
	}
}

// Another device is faster than a change of the key log.
func TestE2EEChangeLogRetriesAfterARace(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "second")
	calls := 0
	member := must(e2ee.NewDevice()).Member("third")
	err := a.service.E2EEChangeLog(ctx, func(state *e2ee.State, keys *e2ee.Keyring, device *e2ee.Device) (*e2ee.Change, string, error) {
		if calls++; calls == 1 {
			w.approve(t, b, "faster")
		}
		change, err := state.Add(device.Signer(), keys, member, 6)
		return change, "", err
	})
	if err != nil || calls != 2 {
		t.Fatalf("change = %v after %d calls", err, calls)
	}
	if state, _, _, err := b.service.E2EESnapshot(ctx); err != nil || len(state.Members()) != 4 {
		t.Fatalf("snapshot: %v", err)
	}
}

func TestE2EEAcceptRestored(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "same state as a")
	c := w.approve(t, a, "behind")
	d := w.approve(t, a, "removed later")
	shared, edited := ids.New(), ids.New()
	putDeviceSnippet(t, a.testDevice, shared, "shared", "true", 100)
	putDeviceSnippet(t, a.testDevice, edited, "old", "true", 100)
	for _, client := range []*e2eeClient{a, b, c, d} {
		client.round(t)
	}
	backup := w.backup(t)

	// Lost with the backup: a removed device, a new account key, an edit and a new object.
	removed, key := d.deviceID(t), e2ee.NewAccountKey()
	for _, build := range []func(*e2ee.State, *e2ee.Keyring, *e2ee.Device) (*e2ee.Change, string, error){
		func(state *e2ee.State, keys *e2ee.Keyring, device *e2ee.Device) (*e2ee.Change, string, error) {
			change, err := state.Revoke(device.Signer(), keys, removed, 9)
			return change, "", err
		},
		func(state *e2ee.State, keys *e2ee.Keyring, device *e2ee.Device) (*e2ee.Change, string, error) {
			change, err := state.ReplaceAccountKey(device.Signer(), keys, key, 10)
			return change, e2ee.ResetTokenHash(key.ResetToken()), err
		},
	} {
		if err := a.service.E2EEChangeLog(ctx, build); err != nil {
			t.Fatal(err)
		}
	}
	c.round(t) // c knows the log but not the objects that follow
	lost := ids.New()
	putDeviceSnippet(t, a.testDevice, lost, "lost", "true", 100)
	putDeviceSnippet(t, a.testDevice, edited, "new", "true", 200)
	a.round(t)
	b.round(t)
	a.round(t)
	w.restore(t, backup)

	local, remote := a.dump(t), w.account.rows(t)
	a.stopped(t, w, E2EEStateRestored)
	b.stopped(t, w, E2EEStateRestored)
	if a.dump(t) != local || w.account.rows(t) != remote {
		t.Fatal("a restored server was used without confirmation")
	}
	version := a.saved(t).pin.Version()
	// The connection fails once in the middle; nothing is half done.
	w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
		if request.path == "/sync/e2ee/pull" || request.path == "/sync/e2ee/ids" {
			response.Code = http.StatusBadGateway
		}
	})
	if _, err := a.accept(t, ""); err == nil {
		t.Fatal("no error")
	}
	w.setAnswer(nil)
	if a.saved(t).pin.Version() != version || w.account.rows(t) != remote {
		t.Fatal("a failed acceptance changed the pin or the server")
	}
	a.stopped(t, w, E2EEStateRestored)
	if _, err := a.accept(t, ""); err != nil {
		t.Fatal(err)
	}
	if got := a.saved(t).pin.Version(); got <= version {
		t.Fatalf("pin went from %d to %d", version, got)
	}
	if got := w.open(t, a, lost); got.Kind != KindSnippet {
		t.Fatalf("lost object = %+v", got)
	}
	if got := w.open(t, a, edited); !strings.Contains(string(got.Content), `"new"`) {
		t.Fatalf("edited object = %s", got.Content)
	}
	var row store.UserE2EE
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.ResetTokenHash != e2ee.ResetTokenHash(key.ResetToken()) || row.LogLength != int64(len(a.saved(t).log)) {
		t.Fatalf("reset hash or log not restored: length %d", row.LogLength)
	}
	// A device with the same pin continues without a question; one with an older pin has to ask, and then converges.
	b.round(t)
	c.stopped(t, w, E2EEStateRestored)
	if _, err := c.accept(t, ""); err != nil {
		t.Fatal(err)
	}
	for _, client := range []*e2eeClient{b, c} {
		if client.snippet(t, lost) != "lost" || client.snippet(t, edited) != "new" || client.snippet(t, shared) != "shared" {
			t.Fatal("a device misses data")
		}
	}
	d.stopped(t, w, E2EEStateRemoved)
	for _, client := range []*e2eeClient{a, b, c} {
		client.round(t)
	}
}

// The restored server has everything this device would upload, but still has to continue its history.
func TestE2EEAcceptRestoredWithoutChanges(t *testing.T) {
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	backup := w.backup(t)
	w.approve(t, a, "added after the backup")
	a.round(t)
	version := a.saved(t).pin.Version()
	w.restore(t, backup)
	a.stopped(t, w, E2EEStateRestored)
	if _, err := a.accept(t, ""); err != nil {
		t.Fatal(err)
	}
	if saved := a.saved(t); saved.pin.Version() <= version || len(saved.state.Members()) != 2 || len(w.serverLog(t)) != 2 {
		t.Fatalf("members = %d", len(saved.state.Members()))
	}
	a.round(t)
}

// An accepted state must still belong to this account and be signed.
func TestE2EEAcceptRestoredRefusesAnotherAccount(t *testing.T) {
	w, other := newE2EEWorld(t), newE2EEWorld(t)
	a := w.firstDevice(t)
	a.round(t)
	var foreign E2EEStateResponse
	other.account.post(t, "state", E2EEStateRequest{Protocol: 1}, &foreign)
	w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
		if request.path == "/sync/e2ee/state" {
			response.Body = bytes.NewBuffer(must(json.Marshal(foreign)))
		}
	})
	before := a.dump(t, settingLink)
	if _, err := a.accept(t, ""); e2eeStateOf(err) != E2EEStateRollback {
		t.Fatalf("accept = %v", err)
	}
	if a.dump(t, settingLink) != before {
		t.Fatal("the refused acceptance changed local data")
	}
}

func TestE2EEDisabledNeedsConfirmation(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "second")
	id := ids.New()
	putDeviceSnippet(t, a.testDevice, id, "mine", "true", 100)
	a.round(t)
	b.round(t)
	if err := a.service.E2EEConfirmDisabled(ctx); err == nil {
		t.Fatal("confirmed without a disable entry")
	}
	saved := b.saved(t)
	entry := must(saved.state.Disable(saved.device.Signer(), must(saved.state.Unlock(saved.device)), 20))
	head := entry.State.Point()
	if err := w.db.GORM().Create(&store.UserE2EELog{UserID: w.account.userID, Idx: int64(head.Length) - 1, Entry: entry.Entry, EntryHash: head.Head[:], CreatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := w.db.GORM().Model(&store.UserE2EE{}).Where("user_id = ?", w.account.userID).
		Updates(map[string]any{"log_length": int64(head.Length), "log_head": head.Head[:], "mode": "disabling"}).Error; err != nil {
		t.Fatal(err)
	}
	a.stopped(t, w, E2EEStateDisabled)
	if err := a.service.E2EEConfirmDisabled(ctx); err == nil {
		t.Fatal("confirmed while the server still encrypts")
	}
	// The server finishes. It no longer serves the log, but the device kept the proof.
	if err := w.db.GORM().Where("user_id = ?", w.account.userID).Delete(&store.UserE2EE{}).Error; err != nil {
		t.Fatal(err)
	}
	_, envelopes := newTestUserDEKEnvelopes(t, e2eeTestPassword)
	if err := w.db.GORM().Create(&store.UserDEK{UserID: w.account.userID, DEKEnvelope: envelopes.DEKEnvelope, KDFSalt: envelopes.KDFSalt,
		KDFParams: envelopes.KDFParams, RecoveryEnvelope: envelopes.RecoveryEnvelope, RecoveryHash: envelopes.RecoveryHash, CreatedAt: 1, UpdatedAt: 1}).Error; err != nil {
		t.Fatal(err)
	}
	restarted := New(a.db, a.vault, WithMetadata("test", true))
	if !restarted.probeSavedLinkLocked(ctx) {
		t.Fatal("no link")
	}
	a.service, a.engine = restarted, restarted.engine
	w.takeRequests()
	a.stopped(t, w, E2EEStateDisabled)
	requireNoOrdinaryRequests(t, w.takePaths())
	if err := a.service.E2EEConfirmDisabled(ctx); err != nil {
		t.Fatal(err)
	}
	if rows := must(a.db.SettingListPrefix(ctx, settingE2EEPrefix)); len(rows) != 1 || rows[settingE2EEOrdinary] == "" {
		t.Fatalf("%d rows left", len(rows))
	}
	if report := a.round(t); report.Pushed != 1 {
		t.Fatalf("first ordinary round = %+v", report)
	}
	if status := must(a.service.Status(ctx)); status.Encryption != "" {
		t.Fatalf("status = %q", status.Encryption)
	}
	// A device that never saw the entry has no proof. The user can still give up the protection explicitly.
	b.stopped(t, w, E2EEStateDowngraded)
	if err := b.service.E2EEForget(ctx); err != nil {
		t.Fatal(err)
	}
	b.round(t)
	if b.snippet(t, id) != "mine" {
		t.Fatal("the data is gone")
	}
}

func TestE2EEStoredKeysAreProtected(t *testing.T) {
	ctx := context.Background()
	prepare := func(t *testing.T) (*e2eeWorld, *e2eeClient) {
		w := newE2EEWorld(t)
		a := w.firstDevice(t)
		putDeviceSnippet(t, a.testDevice, ids.New(), "one", "true", 100)
		a.round(t)
		return w, a
	}
	restart := func(a *e2eeClient) {
		a.service = New(a.db, a.vault, WithMetadata("test", true))
		a.engine = a.service.engine
	}
	rowKey := func(a *e2eeClient, prefix string) string {
		for key := range must(a.db.SettingListPrefix(ctx, prefix)) {
			return key
		}
		return ""
	}
	t.Run("encrypted at rest", func(t *testing.T) {
		_, a := prepare(t)
		for key, value := range must(a.db.SettingListPrefix(ctx, settingE2EEPrefix)) {
			if !strings.HasPrefix(key, settingE2EEAccount) && !strings.HasPrefix(value, store.SecretEnvelopePrefix) {
				t.Errorf("%s is stored in the clear", key)
			}
		}
	})
	for _, prefix := range []string{settingE2EEPin, settingE2EEDevice} {
		for name, change := range map[string]func(*e2eeClient, string) error{
			"missing": func(a *e2eeClient, key string) error { return a.db.SettingDelete(ctx, key) },
			"damaged": func(a *e2eeClient, key string) error {
				value, _, _ := a.db.SettingGet(ctx, key)
				return a.db.SettingSet(ctx, key, value[:len(value)-8]+"AAAAAAA=")
			},
			"not a pin": func(a *e2eeClient, key string) error {
				return a.db.SettingSet(ctx, key, must(a.vault.EncryptSecret(ctx, `{"pin":"AAAA"}`)))
			},
		} {
			t.Run(prefix+name, func(t *testing.T) {
				w, a := prepare(t)
				if err := change(a, rowKey(a, prefix)); err != nil {
					t.Fatal(err)
				}
				restart(a)
				if !a.service.probeSavedLinkLocked(ctx) {
					t.Fatal("no link")
				}
				w.takeRequests()
				local, remote := a.dump(t), w.account.rows(t)
				a.stopped(t, w, E2EEStateUnreadable)
				if a.dump(t) != local || w.account.rows(t) != remote {
					t.Fatal("something was written")
				}
				if paths := w.takePaths(); len(paths) != 0 {
					t.Fatalf("requests = %v", paths)
				}
			})
		}
	}
	t.Run("log missing", func(t *testing.T) {
		w, a := prepare(t)
		length := len(a.saved(t).log)
		if err := a.db.SettingDelete(ctx, rowKey(a, settingE2EELog)); err != nil {
			t.Fatal(err)
		}
		restart(a)
		if !a.service.probeSavedLinkLocked(ctx) {
			t.Fatal("no link")
		}
		// Without the log the pin still tells another account's log from this one.
		var foreign E2EEStateResponse
		newE2EEWorld(t).account.post(t, "state", E2EEStateRequest{Protocol: 1}, &foreign)
		w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
			if request.path == "/sync/e2ee/state" {
				response.Body = bytes.NewBuffer(must(json.Marshal(foreign)))
			}
		})
		a.stopped(t, w, E2EEStateRollback)
		w.setAnswer(nil)
		a.round(t)
		if len(a.saved(t).log) != length {
			t.Fatal("the log was not fetched again")
		}
	})
	t.Run("sign-out keeps the keys", func(t *testing.T) {
		w, a := prepare(t)
		if _, err := a.service.LinkSet(ctx, LinkPatch{Username: testPtr(""), Password: testPtr("")}); err != nil {
			t.Fatal(err)
		}
		w.link(t, a)
		if report := a.round(t); report.Conflicts != 0 {
			t.Fatalf("report = %+v", report)
		}
	})
	for _, signedOut := range []bool{false, true} {
		t.Run(fmt.Sprintf("erase removes everything, signed out before: %v", signedOut), func(t *testing.T) {
			_, a := prepare(t)
			if signedOut {
				if _, err := a.service.LinkSet(ctx, LinkPatch{Username: testPtr(""), Password: testPtr("")}); err != nil {
					t.Fatal(err)
				}
				if rows := must(a.db.SettingListPrefix(ctx, settingE2EEPrefix)); len(rows) != 4 {
					t.Fatalf("%d rows after the sign-out", len(rows))
				}
			}
			if _, err := a.service.SignOutForErase(ctx); err != nil {
				t.Fatal(err)
			}
			if rows := must(a.db.SettingListPrefix(ctx, settingE2EEPrefix)); len(rows) != 0 {
				t.Fatalf("%d rows left", len(rows))
			}
		})
	}
	t.Run("locked vault is a pause", func(t *testing.T) {
		w := newE2EEWorld(t)
		instance := newMasterTestInstance(t)
		a := &e2eeClient{testDevice: &testDevice{db: instance.db, vault: instance.vault, engine: instance.service.engine}, service: instance.service}
		w.link(t, a)
		if err := a.service.E2EEInstallDevice(ctx, E2EEDevice{Keys: w.first.device, Pin: w.first.pin, Log: w.serverLog(t)}); err != nil {
			t.Fatal(err)
		}
		a.vault.Lock()
		_, err := a.engine.Sync(ctx, w.config())
		if paused, _ := vaultPauseState(err); !paused {
			t.Fatalf("sync with a locked vault = %v", err)
		}
	})
}

// Both devices push at the same moment, again and again; nothing is lost.
func TestE2EETwoDevicesPushAtOnce(t *testing.T) {
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	clients := []*e2eeClient{a, w.approve(t, a, "second")}
	const rounds = 4
	var group gosync.WaitGroup
	failures := make(chan error, len(clients)*rounds)
	for n, client := range clients {
		group.Go(func() {
			for i := range rounds {
				if err := client.db.GORM().Create(&store.SnippetRow{ID: fmt.Sprintf("s-%d-%d", n, i), Name: "x", Body: "true", CreatedAt: 1, UpdatedAt: 100}).Error; err != nil {
					failures <- err
					return
				}
				// Losing every retry of one round to the other device is allowed; the next round goes on.
				if _, err := client.service.Sync(context.Background()); e2eeStateOf(err) != "" {
					failures <- err
				}
			}
		})
	}
	group.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	for range 2 {
		for _, client := range clients {
			client.round(t)
		}
	}
	for _, client := range clients {
		if got := len(must(client.db.SnippetList(context.Background()))); got != len(clients)*rounds {
			t.Fatalf("a device has %d snippets", got)
		}
	}
}

// Lists that merge by content keep the changes both devices made at the same time.
func TestE2EEMergedPreferences(t *testing.T) {
	const key = "explorer.hiddenAssets"
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "second")
	enableAllKinds(t, a, w.account.userID)
	enableAllKinds(t, b, w.account.userID)
	setProductionNames(t, a.testDevice, "live", "staging")
	setProductionNames(t, b.testDevice, "eu")
	putMergedOverride(t, a.testDevice, w.account.userID, key, mergeset.Item{ID: "one", At: 10}, mergeset.Item{ID: "two", At: 10})
	putMergedOverride(t, b.testDevice, w.account.userID, key, mergeset.Item{ID: "three", At: 5})
	for _, client := range []*e2eeClient{a, b, a} {
		client.round(t)
	}
	for _, client := range []*e2eeClient{a, b} {
		requireNames(t, client.testDevice, "eu", "live", "staging")
		if got := liveIDs(t, client.testDevice, w.account.userID, key); !slices.Equal(got, []string{"one", "three", "two"}) {
			t.Fatalf("hidden assets = %q", got)
		}
		if report := client.round(t); report.Pushed != 0 || report.Applied != 0 {
			t.Fatalf("not settled: %+v", report)
		}
	}
}

// A push of more objects than one commit takes is several commits, each with its own manifest.
func TestE2EEManyBatches(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "second")
	before := a.saved(t).pin.Version()
	const count = maxPushObjects + 10
	err := a.service.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, _ *encryptedAccount) error {
		if err := session.verify(ctx, config, session); err != nil {
			return err
		}
		listed, err := session.list(ctx, "")
		if err != nil {
			return err
		}
		objects := []WireObject{}
		for i := range count {
			id := fmt.Sprintf("s-%d", i)
			plaintext := must(marshalObject(snippetObject{ID: id, Name: id, Body: "true", CreatedAt: 1, UpdatedAt: 100}))
			objects = append(objects, WireObject{ID: id, Blob: must(session.seal(id, localObject{kind: KindSnippet, plaintext: plaintext}, true))})
		}
		response, err := session.push(ctx, listed.Head, objects)
		if err == nil && response.Applied != count {
			err = fmt.Errorf("applied %d", response.Applied)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := a.saved(t).pin.Version(); got != before+2 {
		t.Fatalf("%d manifests", got-before)
	}
	previous := maxPullBytes
	maxPullBytes = 256 << 10
	t.Cleanup(func() { maxPullBytes = previous })
	w.takeRequests()
	if report := b.round(t); report.Applied != count {
		t.Fatalf("report = %+v", report)
	}
	if pulls := len(slices.DeleteFunc(w.takePaths(), func(path string) bool { return path != "/sync/e2ee/pull" })); pulls < 3 {
		t.Fatalf("%d pages", pulls)
	}
}

func TestE2EECompareAndRepair(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "second")
	broken, orphan, unknown := ids.New(), ids.New(), ids.New()
	putDeviceSnippet(t, a.testDevice, broken, "good copy", "true", 100)
	w.store(t, b, func(keys *e2ee.Keyring) []WireObject {
		objects := []WireObject{sealed(keys, KindSnippet, broken, nil), sealed(keys, KindSnippet, orphan, nil), sealed(keys, "hologram", unknown, nil)}
		objects[0].Blob[100] ^= 1
		objects[1].Blob[100] ^= 1
		return objects
	})
	find := func() (local, cloud RepairUndecryptableRequest) {
		t.Helper()
		result, err := a.service.Compare(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Warnings) != 1 {
			t.Fatalf("warnings = %v", result.Warnings)
		}
		for _, row := range result.Rows {
			if row.State != CompareStateRemoteUndecryptable {
				continue
			}
			request := RepairUndecryptableRequest{ID: row.ID, Action: "clear-cloud", UserID: result.UserID, CompareToken: result.CompareToken,
				RemoteSeq: row.RemoteSeq, RemoteBlobHash: row.RemoteBlobHash}
			if row.ID == broken {
				request.Action, request.LocalKind, request.LocalPayloadHash = "restore-local", row.Kind, row.LocalPayloadHash
				local = request
			} else {
				cloud = request
			}
		}
		return local, cloud
	}
	local, cloud := find()
	if local.ID == "" || cloud.ID == "" {
		t.Fatalf("rows = %+v %+v", local, cloud)
	}
	// Any change of the account after the comparison makes the confirmation stale.
	w.approve(t, b, "third")
	before := w.account.rows(t)
	if _, err := a.service.RepairUndecryptable(ctx, local); err == nil || w.account.rows(t) != before {
		t.Fatalf("a stale repair was accepted: %v", err)
	}
	local, _ = find()
	if result, err := a.service.RepairUndecryptable(ctx, local); err != nil || !result.Repaired {
		t.Fatalf("restore = %v", err)
	}
	if got := w.open(t, a, broken); !strings.Contains(string(got.Content), "good copy") {
		t.Fatalf("restored = %s", got.Content)
	}
	// A copy hidden from the comparison still protects the cloud object.
	_, cloud = find()
	putDeviceTranscript(t, a.testDevice, orphan, 1, testPtr(int64(2)), []byte("x"), false)
	before = w.account.rows(t)
	if _, err := a.service.RepairUndecryptable(ctx, cloud); err == nil || w.account.rows(t) != before {
		t.Fatalf("cleared an object with a local copy: %v", err)
	}
	if err := a.db.TranscriptDelete(ctx, orphan); err != nil {
		t.Fatal(err)
	}
	if result, err := a.service.RepairUndecryptable(ctx, cloud); err != nil || !result.Repaired {
		t.Fatalf("clear = %v", err)
	}
	a.round(t)
	b.round(t)
	if b.snippet(t, broken) != "good copy" {
		t.Fatal("the repaired object did not arrive")
	}
	w.open(t, a, unknown)
	requireNoOrdinaryRequests(t, w.takePaths())
}

// A confirmed repair must not reach the server once its answers no longer verify, although the row and the token of the
// comparison are still right.
func TestE2EERepairNeedsAVerifiedServer(t *testing.T) {
	ctx := context.Background()
	for name, answer := range map[string]func(*testing.T, *e2eeWorld) func(proxiedRequest, *httptest.ResponseRecorder){
		"invented log entry": func(t *testing.T, w *e2eeWorld) func(proxiedRequest, *httptest.ResponseRecorder) {
			return func(request proxiedRequest, response *httptest.ResponseRecorder) {
				if request.path == "/sync/e2ee/state" {
					rewrite(t, response, func(answer *E2EEStateResponse) {
						answer.LogLength, answer.Log = answer.LogLength+1, append(answer.Log, []byte("made up"))
					})
				}
			}
		},
		"incomplete list": func(t *testing.T, w *e2eeWorld) func(proxiedRequest, *httptest.ResponseRecorder) {
			return func(request proxiedRequest, response *httptest.ResponseRecorder) {
				if request.path == "/sync/e2ee/ids" {
					rewrite(t, response, func(answer *E2EEIDsResponse) {
						answer.Entries = append(answer.Entries, IDEntry{ID: strings.Repeat("0", 64), Seq: 1, BlobHash: strings.Repeat("0", 64)})
					})
				}
			}
		},
		"ordinary account": func(t *testing.T, w *e2eeWorld) func(proxiedRequest, *httptest.ResponseRecorder) {
			return func(request proxiedRequest, response *httptest.ResponseRecorder) {
				if request.path == "/sync/e2ee/state" {
					rewrite(t, response, func(answer *E2EEStateResponse) { answer.Mode = "ordinary" })
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newE2EEWorld(t)
			a := w.firstDevice(t)
			broken, orphan := ids.New(), ids.New()
			putDeviceSnippet(t, a.testDevice, broken, "good copy", "true", 100)
			w.store(t, a, func(keys *e2ee.Keyring) []WireObject {
				objects := []WireObject{sealed(keys, KindSnippet, broken, nil), sealed(keys, KindSnippet, orphan, nil)}
				objects[0].Blob[100] ^= 1
				objects[1].Blob[100] ^= 1
				return objects
			})
			result, err := a.service.Compare(ctx)
			if err != nil {
				t.Fatal(err)
			}
			requests := []RepairUndecryptableRequest{}
			for _, row := range result.Rows {
				if row.State != CompareStateRemoteUndecryptable {
					continue
				}
				request := RepairUndecryptableRequest{ID: row.ID, Action: "clear-cloud", UserID: result.UserID, CompareToken: result.CompareToken,
					RemoteSeq: row.RemoteSeq, RemoteBlobHash: row.RemoteBlobHash}
				if row.ID == broken {
					request.Action, request.LocalKind, request.LocalPayloadHash = "restore-local", row.Kind, row.LocalPayloadHash
				}
				requests = append(requests, request)
			}
			if len(requests) != 2 {
				t.Fatalf("rows = %+v", result.Rows)
			}
			before := w.account.rows(t)
			w.setAnswer(answer(t, w))
			w.takeRequests()
			for _, request := range requests {
				if _, err := a.service.RepairUndecryptable(ctx, request); e2eeStateOf(err) == "" {
					t.Errorf("%s = %v", request.Action, err)
				}
			}
			if paths := w.takePaths(); w.account.rows(t) != before || slices.Contains(paths, "/sync/e2ee/commit") {
				t.Fatalf("the repair wrote to the server: %v", paths)
			}
			// The same confirmations are accepted when the server is honest again.
			w.setAnswer(nil)
			if result, err := a.service.RepairUndecryptable(ctx, requests[0]); err != nil || !result.Repaired {
				t.Fatalf("repair = %v", err)
			}
		})
	}
}

func TestE2EEWait(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	b := w.approve(t, a, "second")
	waiting := w.newcomer(t)
	waiting.stopped(t, w, E2EEStateNeedsApproval)
	a.round(t)
	a.round(t)
	session, position, ok, err := a.engine.remoteWaitTarget(ctx)
	if err != nil || !ok {
		t.Fatal(err)
	}
	type answer struct {
		changed bool
		current string
		err     error
	}
	done := make(chan answer, 1)
	go func() {
		current, changed, err := session.wait(ctx, position)
		done <- answer{changed, current, err}
	}()
	putDeviceSnippet(t, b.testDevice, ids.New(), "new", "true", 100)
	b.round(t)
	got := <-done
	if got.err != nil || !got.changed || got.current == position {
		t.Fatalf("wait = %+v", got)
	}
	a.round(t)
	if _, position, _, _ := a.engine.remoteWaitTarget(ctx); position != got.current {
		t.Fatalf("position after the round = %s, want %s", position, got.current)
	}
	// A device that waits for its approval notices a change of the log.
	if _, changed, err := waiting.engine.testWait(ctx); err != nil || !changed {
		t.Fatalf("wait without keys = %v, %v", changed, err)
	}
}

func TestE2EEPasswordChangesSendNoKeys(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	var sent []byte
	w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
		if request.path == "/auth/password" {
			sent = request.body
			response.Code = http.StatusOK
			response.Body = bytes.NewBufferString("{}")
		}
	})
	w.takeRequests()
	if result, err := a.service.Remote().ChangeMyPassword(ctx, e2eeTestPassword, "new-password-1"); err != nil || result.RecoveryKey != "" {
		t.Fatalf("change = %+v, %v", result, err)
	}
	want := `{"new_password":"new-password-1","old_password":"` + e2eeTestPassword + `"}`
	if string(sent) != want {
		t.Fatalf("sent %s", sent)
	}
	if paths := w.takePaths(); !slices.Equal(paths, []string{"/auth/password"}) {
		t.Fatalf("requests = %v", paths)
	}

	// The forced change after a reset by an administrator.
	reset := func(mode string) (*e2eeClient, error) {
		instance := newTestInstance(t, true)
		client := &e2eeClient{testDevice: &testDevice{db: instance.db, vault: instance.vault, engine: instance.service.engine}, service: instance.service}
		if mode == "" {
			if _, _, err := client.engine.rememberEncrypted(ctx, must(client.engine.loadE2EERecords(ctx)), w.config(), w.account.userID); err != nil {
				t.Fatal(err)
			}
		}
		w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
			switch request.path {
			case "/auth/login":
				rewrite(t, response, func(answer *map[string]any) {
					(*answer)["user"] = map[string]any{"id": w.account.userID, "username": "alice", "state": accountStateResetRequired}
					(*answer)["e2ee_mode"] = mode
				})
			case "/auth/password":
				sent = request.body
				response.Code = http.StatusOK
				response.Body = bytes.NewBufferString("{}")
			}
		})
		sent = nil
		if result := w.link(t, client); result.Connect != LinkConnectResetRequired {
			t.Fatalf("link = %+v", result)
		}
		result, err := client.service.LinkResetPassword(ctx, "new-password-1")
		if result.RecoveryKey != "" {
			t.Fatal("a recovery key for an encrypted account")
		}
		return client, err
	}
	if _, err := reset("active"); err != nil || string(sent) != want {
		t.Fatalf("reset: %v, sent %s", err, sent)
	}
	if _, err := reset(""); e2eeStateOf(err) != E2EEStateDowngraded || sent != nil {
		t.Fatalf("reset on a downgraded server: %v, sent %d bytes", err, len(sent))
	}
}

// An ordinary account sends what it sent before encrypted accounts existed, apart from the header at sign-in, and its
// saved session has the same fields.
func TestOrdinaryAccountRequestsAreUnchanged(t *testing.T) {
	ctx := context.Background()
	server := newTestSyncServer(t)
	server.createUser(t, "alice", e2eeTestPassword)
	device := newTestDevice(t)
	putDeviceSnippet(t, device, ids.New(), "one", "true", 100)
	syncDevice(t, device, server, "alice", e2eeTestPassword)
	syncDevice(t, device, server, "alice", e2eeTestPassword)
	fields := func(body []byte) string {
		if len(body) == 0 {
			return ""
		}
		var value map[string]any
		if err := json.Unmarshal(body, &value); err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for name := range value {
			names = append(names, name)
		}
		slices.Sort(names)
		return " " + strings.Join(names, ",")
	}
	got := []string{}
	for _, request := range server.takeRequests() {
		if header := request.header.Get(e2eeSupportHeader); (header == "1") != (request.path == "/auth/login") {
			t.Errorf("%s has the header %q", request.path, header)
		}
		got = append(got, request.path+fields(request.body))
	}
	want := []string{
		"/auth/login password,username", "/auth/me", "/auth/dek",
		"/auth/dek", "/sync/v2/ids protocol", "/sync/v2/pull max_bytes,protocol,since_seq", "/sync/v2/push known_head,objects,protocol", "/sync/v2/pull max_bytes,protocol,since_seq",
		"/auth/dek", "/sync/v2/ids known_head,protocol", "/sync/v2/pull max_bytes,protocol,since_seq", "/sync/v2/pull max_bytes,protocol,since_seq",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	raw, _, err := device.db.SettingGet(ctx, settingLinkSession)
	if err != nil {
		t.Fatal(err)
	}
	if got := fields([]byte(must(device.vault.DecryptSecret(ctx, raw)))); got != " cookieToken,credentialHash,csrfToken,dek,envelopeHash,url,userId,username" {
		t.Fatalf("saved session has%s", got)
	}
	if rows := must(device.db.SettingListPrefix(ctx, settingE2EEPrefix)); len(rows) != 0 {
		t.Fatalf("%d encrypted account rows", len(rows))
	}
}

// A server up to 2.0 on the database of an encrypted account sends what closes the data key. An app without keys names
// the reason instead of the malformed parameters.
func TestE2EENewcomerOnAnOlderServer(t *testing.T) {
	w := newE2EEWorld(t)
	w.setAnswer(func(request proxiedRequest, response *httptest.ResponseRecorder) {
		switch request.path {
		case "/auth/login", "/auth/me":
			rewrite(t, response, func(answer *map[string]any) { delete(*answer, "e2ee_mode") })
		case "/auth/dek":
			response.Code = http.StatusOK
			response.Body = bytes.NewBuffer(must(json.Marshal(map[string]any{"dek_envelope": []byte("closed"), "kdf_salt": []byte("closed"),
				"kdf_params": vault.ClosedKDFParams})))
		}
	})
	instance := newTestInstance(t, true)
	client := &e2eeClient{testDevice: &testDevice{db: instance.db, vault: instance.vault, engine: instance.service.engine}, service: instance.service}
	if result := w.link(t, client); result.Connect != "" || !strings.Contains(result.LastError, "end-to-end encrypted, but the server is too old") {
		t.Fatalf("link = %+v", result)
	}
}

func TestE2EERenewingNeedsAPassword(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.newcomer(t)
	session := a.engine.cachedSession(w.config())
	w.takeRequests()
	config := w.config()
	config.Password = ""
	refusal := &sessionNotNative{account.ErrE2EEServerClosed}
	if err := a.engine.renewSession(ctx, config, session, refusal); !hasReason(err, E2EEReasonSignInAgain) {
		t.Fatalf("renew = %v", err)
	}
	if paths := w.takePaths(); len(paths) != 0 || a.engine.cachedSession(w.config()) != session {
		t.Fatalf("requests = %v, or the session is gone", paths)
	}
}
