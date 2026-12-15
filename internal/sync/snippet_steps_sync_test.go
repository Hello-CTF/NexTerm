package sync

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// pushLegacyObject writes one object to the sync server the way an older
// client would, bypassing this build's collection.
func pushLegacyObject(t *testing.T, device *testDevice, server *testSyncServer, kind, id string, payload any) {
	t.Helper()
	ctx := context.Background()
	session, err := device.engine.ensureSession(ctx, device.config(server, "alice", "alice-pw-123"))
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := marshalObject(payload)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := sealObject(mustDEK(t, server, "alice", "alice-pw-123"), plaintext, id, kind)
	if err != nil {
		t.Fatal(err)
	}
	head, err := session.client.ids(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.client.push(ctx, head.Head, []WireObject{{ID: id, Blob: blob}}); err != nil {
		t.Fatal(err)
	}
}

func TestMultiStepSnippetSyncsBetweenDevices(t *testing.T) {
	ctx := context.Background()
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	deviceA := newTestDevice(t)
	deviceB := newTestDevice(t)
	steps := []store.SnippetStep{
		{ID: "a", Name: "one", Command: "echo 1", Confirm: true},
		{ID: "b", Name: "two", Description: "second", Command: "echo 2", Interactive: true, WaitFor: `[$#] $`, WaitForRegex: true, TimeoutMs: 30000},
	}
	created, err := deviceA.db.SnippetCreateContent(ctx, "multi", store.SnippetContent{Description: "d", Steps: steps}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	syncDevice(t, deviceA, server, "alice", "alice-pw-123")
	syncDevice(t, deviceB, server, "alice", "alice-pw-123")
	got, err := deviceB.db.SnippetGet(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := store.DecodeSnippetSteps(got.Steps)
	if err != nil || len(decoded) != 2 || decoded[0] != steps[0] || decoded[1] != steps[1] || got.Description != "d" || got.Body != "echo 1\necho 2" {
		t.Fatalf("received = %+v steps = %+v, %v", got, decoded, err)
	}
	if report := syncDevice(t, deviceB, server, "alice", "alice-pw-123"); report.Pushed != 0 {
		t.Fatalf("identical copy pushed %d objects", report.Pushed)
	}
}

func TestOldClientSnippetPayloadWithoutStepsDegradesMultiStepSnippetToSingleStep(t *testing.T) {
	ctx := context.Background()
	instance := newTestInstance(t, false)
	created, err := instance.db.SnippetCreateContent(ctx, "multi", store.SnippetContent{Description: "d", Steps: []store.SnippetStep{
		{ID: "a", Command: "echo 1", Confirm: true}, {ID: "b", Command: "echo 2"},
	}}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	// An older client edits the snippet and pushes it back without steps.
	payload := snippetObject{ID: created.ID, Name: "renamed", Body: "echo 1\necho 2\necho 3", Sort: 0, CreatedAt: created.CreatedAt, UpdatedAt: created.UpdatedAt + 1000}
	result := mustApplyObjects(t, instance, ApplyObject{ID: created.ID, Kind: KindSnippet, Payload: applyPayload(t, payload)})
	requireApplyResult(t, result.Objects[0], ApplyResultApplied)
	got, err := instance.db.SnippetGet(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Steps != "" || got.Body != "echo 1\necho 2\necho 3" || got.Name != "renamed" || got.Description != "" {
		t.Fatalf("degraded snippet = %+v", got)
	}
}

func TestSnippetStepsPayloadWithInvalidStepsIsSkippedWithWarning(t *testing.T) {
	ctx := context.Background()
	instance := newTestInstance(t, false)
	created, err := instance.db.SnippetCreate(ctx, "plain", "echo", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	payload := snippetStepsObject{
		ID: store.SnippetStepsObjectID(created.ID), SnippetID: created.ID, BodyHash: snippetBodyHash("echo\ndup"), UpdatedAt: created.UpdatedAt,
		Steps: []snippetStepObject{{ID: "a", Command: "echo"}, {ID: "a", Command: "dup"}},
	}
	result := mustApplyObjects(t, instance, ApplyObject{ID: payload.ID, Kind: KindSnippetSteps, Payload: applyPayload(t, payload)})
	requireApplyResult(t, result.Objects[0], ApplyResultSkipped)
	if result.Objects[0].Warning == "" {
		t.Fatal("skipped companion must carry a warning")
	}
	got, err := instance.db.SnippetGet(ctx, created.ID)
	if err != nil || got.Steps != "" {
		t.Fatalf("invalid steps were written: %+v %v", got, err)
	}
}

// Plain snippets keep the exact payload bytes older clients and the browser hash, so no push storm follows an upgrade.
func TestSingleStepSnippetPayloadBytesAreUnchanged(t *testing.T) {
	group := "G1"
	encoded, err := marshalObject(snippetObject{ID: "S1", GroupID: &group, Name: "n", Body: "b", Sort: 4, CreatedAt: 5, UpdatedAt: 6})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"id":"S1","groupId":"G1","name":"n","body":"b","sort":4,"createdAt":5,"updatedAt":6}`
	if string(encoded) != want {
		t.Fatalf("payload = %s, want %s", encoded, want)
	}
}

func TestBundleCarriesSnippetDescriptionAndSteps(t *testing.T) {
	ctx := context.Background()
	source := newTestInstance(t, true)
	steps := []store.SnippetStep{
		{ID: "a", Name: "one", Command: "echo 1", Confirm: true},
		{ID: "b", Name: "two", Command: "echo 2"},
	}
	multi, err := source.db.SnippetCreateContent(ctx, "multi", store.SnippetContent{Description: "d", Steps: steps}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := source.db.SnippetCreate(ctx, "plain", "uptime", nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := source.service.ExportBundle(ctx, ExportBundleRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var exportedPlain SyncBundleSnippet
	for _, snippet := range bundle.Snippets {
		if snippet.ID == plain.ID {
			exportedPlain = snippet
		}
	}
	if exportedPlain.Description != "" || len(exportedPlain.Steps) != 0 {
		t.Fatalf("plain snippet exported content: %+v", exportedPlain)
	}

	target := newTestInstance(t, true)
	if _, err := target.service.ImportBundle(ctx, ImportBundleRequest{Bundle: bundle}); err != nil {
		t.Fatal(err)
	}
	got, err := target.db.SnippetGet(ctx, multi.ID)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := store.DecodeSnippetSteps(got.Steps)
	if err != nil || got.Description != "d" || len(decoded) != 2 || decoded[0] != steps[0] || decoded[1] != steps[1] {
		t.Fatalf("imported = %+v steps = %+v, %v", got, decoded, err)
	}

	// A bundle step list that breaks the bounds is refused visibly.
	badID := ids.New()
	badBundle := SyncBundle{Protocol: BundleProtocolVersion, Snippets: []SyncBundleSnippet{{
		ID: badID, Name: "bad", Steps: []snippetStepObject{{ID: "a", Command: ""}}, UpdatedAt: 5,
	}}}
	report, err := target.service.ImportBundle(ctx, ImportBundleRequest{Bundle: badBundle})
	if err != nil {
		t.Fatal(err)
	}
	if report.Refused != 1 {
		t.Fatalf("refused = %d, warnings = %v", report.Refused, report.Warnings)
	}
	if _, err := target.db.SnippetGet(ctx, badID); !isNotFound(err) {
		t.Fatalf("invalid snippet imported: %v", err)
	}
}

// runbook_template objects that releases before 2.0.0 left on a server are skipped silently: no decrypt failure,
// no quarantine, no warning, no compare row and no push, and the server keeps them.
func TestRetiredRunbookTemplateObjectsAreSkippedSilently(t *testing.T) {
	ctx := context.Background()
	server := newTestSyncServer(t)
	server.createUser(t, "alice", "alice-pw-123")
	instance := newTestInstance(t, true)
	device := &testDevice{db: instance.db, vault: instance.vault, engine: instance.service.engine}
	templateID := ids.New()
	pushLegacyObject(t, device, server, "runbook_template", templateID, map[string]any{"id": templateID, "name": "restart api", "steps": []any{}})
	if err := device.engine.syncTombstonePut(ctx, ids.New(), "runbook_template", 1000); err != nil {
		t.Fatal(err)
	}

	for round := 1; round <= 2; round++ {
		report := syncDevice(t, device, server, "alice", "alice-pw-123")
		if report.DecryptFailed != 0 || len(report.Warnings) != 0 {
			t.Fatalf("round %d decryptFailed = %d warnings=%v", round, report.DecryptFailed, report.Warnings)
		}
	}
	states, err := device.engine.syncStateMap(ctx, serverUserID(t, server, "alice", "alice-pw-123"))
	if err != nil {
		t.Fatal(err)
	}
	if state, found := states[templateID]; !found || isQuarantined(state.payloadHash) {
		t.Fatalf("retired object state = %+v found=%v, want recorded and not quarantined", state, found)
	}
	if _, err := device.db.SnippetCreate(ctx, "after retire", "echo ok", nil, 0); err != nil {
		t.Fatal(err)
	}
	third := syncDevice(t, device, server, "alice", "alice-pw-123")
	if third.Pushed != 1 || len(third.Warnings) != 0 {
		t.Fatalf("pushed = %d after a local change, want 1 (warnings=%v)", third.Pushed, third.Warnings)
	}
	objects, err := device.engine.collectLocalObjects(ctx, &SyncReport{}, allKindOptIn(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	for id, object := range objects {
		if object.kind == KindTombstone && strings.Contains(string(object.plaintext), `"targetKind":"runbook_template"`) {
			t.Fatalf("tombstone %s of the retired kind is collected for push", id)
		}
	}

	if _, err := instance.service.LinkSet(ctx, LinkPatch{URL: testPtr(server.URL), Username: testPtr("alice"), Password: testPtr("alice-pw-123")}); err != nil {
		t.Fatal(err)
	}
	result, err := instance.service.Compare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range result.Rows {
		if row.ID == templateID {
			t.Fatalf("retired object shown in compare: %+v", row)
		}
	}
	if len(result.Warnings) != 0 {
		t.Fatalf("compare warnings = %v", result.Warnings)
	}
	session, err := device.engine.ensureSession(ctx, device.config(server, "alice", "alice-pw-123"))
	if err != nil {
		t.Fatal(err)
	}
	head, err := session.client.ids(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(head.Entries, func(entry IDEntry) bool { return entry.ID == templateID }) {
		t.Fatal("retired object removed from the server")
	}
}
