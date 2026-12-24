package sync

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/memory"
	"github.com/Hello-CTF/NexTerm/internal/ai/skills"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"gorm.io/gorm/clause"
)

// Why an item cannot be transferred.
const (
	workspaceNoSecret    = "secret"      // the server cannot decrypt it
	workspaceLocked      = "locked"      // the credential vault of the server is locked; it works again after an unlock
	workspaceDamaged     = "damaged"     // the stored form cannot be read
	workspaceUnsupported = "unsupported" // no encrypted form exists for it
	workspaceGuarded     = "safeguard"   // it protects the user, who sets it again in the app
	workspaceRedacted    = "redacted"    // the copy would hide a secret in it
)

// E2EEWorkspaceObject is one sync object of an item, in the readable form.
type E2EEWorkspaceObject struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Payload []byte `json:"payload"`
}

type workspaceSource struct {
	objects     []E2EEWorkspaceObject
	unavailable string
}

// workspaceSyncKinds names the sync kinds that carry each kind with the fate transfer.
var workspaceSyncKinds = map[string][]string{
	"hosts": {KindAsset}, "groups": {KindGroup}, "credentials": {KindCredential}, "snippets": {KindSnippet, KindSnippetSteps},
	"forwards": {KindPreference}, "recognition_rules": {KindStateRule}, "known_hosts": {KindKnownHost}, "ai_profiles": {KindAIProfile},
	"voice_profiles": {KindVoiceProfile, KindVoicePreferences}, "ai_skills": {KindSkill}, "ai_memory": {KindMemory}, "scheduled_jobs": {KindCron},
	"preferences": {KindPreference, KindVoicePreferences},
}

// workspacePartial names what a transfer leaves out, so that the user can decide with that in mind.
func workspacePartial(kind string) []string {
	switch kind {
	case "known_hosts":
		return []string{msg.T("The full public keys. The fingerprints are transferred.")}
	case "snippets":
		return []string{msg.T("The description of a snippet without steps")}
	case "ai_profiles":
		return []string{msg.T("Which model profile is the active one")}
	case "scheduled_jobs":
		return []string{msg.T("The times and the last error of earlier runs")}
	case "voice_profiles":
		return []string{msg.T("Recording options that belong to a device"), workspacePartialVoice()}
	case "preferences":
		return []string{workspacePartialVoice()}
	case "recognition_rules":
		return []string{msg.T("The order of the rules")}
	}
	return nil
}

func workspacePartialVoice() string {
	return msg.T("Whether dictation presses Enter in the terminal, sends recent text to the provider, or has a model tidy the text: all three arrive turned off. The replacements for misheard words are left out.")
}

// workspaceSources returns the items of the kinds with the sync objects that carry them. The switches that leave a kind
// out of the ordinary sync do not matter here. The collectors may repair or migrate what they read, so they work on a
// view whose writes are undone; the items are read before, from the same state.
func (o *workspaceStore) sources(ctx context.Context, engine *Engine, userID string, kinds []*workspaceKind) (items []*workspaceItem, sources map[string]workspaceSource, err error) {
	if err := validWorkspaceUser(userID); err != nil {
		return nil, nil, err
	}
	sources = map[string]workspaceSource{}
	ctx = applyingRemote(ipc.WithUserID(ctx, userID))
	err = engine.store.Discarded(ctx, func(view *store.Store) error {
		for _, kind := range kinds {
			found, err := readWorkspaceItems(ctx, view.GORM(), userID, kind, "", false)
			if err != nil {
				return err
			}
			items = append(items, found...)
		}
		collector := NewEngine(view, engine.vault, engine.logger)
		collector.aiShared = false // never the AI data of the server itself
		collector.deviceInstall = engine.deviceInstall
		for _, kind := range kinds {
			collection := &localCollection{objects: map[string]localObject{}, report: &SyncReport{}, optIn: allKindOptIn(), userID: userID}
			_, migrated, err := view.SettingGet(ctx, "user.voice_device."+userID)
			if err != nil {
				return err
			}
			for _, name := range workspaceSyncKinds[kind.name] {
				spec, _ := lookupKind(name)
				if err := spec.collect(collector, ctx, collection); err != nil {
					// A list in a setting that cannot be read must not hide the rest: its items have no source then, so they
					// stay open. For everything else a failure says nothing about the data.
					if len(kind.tables) > 0 || len(kind.settings) == 0 {
						return err
					}
					engine.logger.Warn("server data cannot be read for a transfer", "user", userID, "kind", name, "error", err)
				}
			}
			for _, item := range items {
				if item.kind != kind {
					continue
				}
				for _, unit := range item.units() {
					source, err := workspaceSourceOf(ctx, view, unit, collection, userID, migrated)
					if err != nil {
						return err
					}
					if source.unavailable == workspaceNoSecret && collector.requireVault(ctx) != nil {
						source.unavailable = workspaceLocked
					}
					if source.unavailable == "" {
						if err := acceptWorkspaceObjects(userID, kind.name, unit.id, source.objects); err != nil {
							engine.logger.Warn("server data has no form that a device accepts", "user", userID, "kind", kind.name, "error", err)
							source.unavailable = workspaceUnsupported
						}
					}
					if source.unavailable != "" {
						source.objects = nil
					}
					sources[workspaceKey(kind.name, unit.id)] = source
				}
			}
		}
		return nil
	})
	return items, sources, syncDBError(err)
}

func workspaceSourceOf(ctx context.Context, view *store.Store, item *workspaceItem, collected *localCollection, userID string, migrated bool) (source workspaceSource, err error) {
	add := func(kind, id, missing string) {
		if object, ok := collected.objects[id]; ok && object.kind == kind {
			source.objects = append(source.objects, E2EEWorkspaceObject{ID: id, Kind: kind, Payload: object.plaintext})
		} else if source.unavailable == "" {
			source.unavailable = missing
		}
	}
	// all takes a list that is stored as one value. A warning means that a part of it was left out.
	all := func(kind string) {
		if len(collected.report.Warnings) > 0 {
			source.unavailable = workspaceNoSecret
			return
		}
		for id, object := range collected.objects {
			if object.kind == kind {
				source.objects = append(source.objects, E2EEWorkspaceObject{ID: id, Kind: kind, Payload: object.plaintext})
			}
		}
		slices.SortFunc(source.objects, func(a, b E2EEWorkspaceObject) int { return strings.Compare(a.ID, b.ID) })
	}
	entry := func(key, id string) {
		if object, ok := workspaceEntryObject(collected, key, id); ok {
			source.objects = append(source.objects, object)
		} else {
			source.unavailable = workspaceDamaged
		}
	}
	missing := workspaceDamaged
	if item.secret {
		missing = workspaceNoSecret
	}
	if item.unreadable {
		source.unavailable = workspaceDamaged
		return source, nil
	}
	if workspaceSafeguard(userID, item) {
		source.unavailable = workspaceGuarded
		return source, nil
	}
	voicePreferences := func() error {
		object, ok := collected.objects[voicePreferencesObjectID]
		if !ok || object.kind != KindVoicePreferences {
			return nil
		}
		payload, err := unguardedVoice(object.plaintext)
		source.objects = append(source.objects, E2EEWorkspaceObject{ID: voicePreferencesObjectID, Kind: object.kind, Payload: payload})
		return err
	}
	switch item.kind.name {
	case "hosts":
		add(KindAsset, item.id, workspaceUnsupported)
	case "groups":
		add(KindGroup, item.id, workspaceUnsupported)
	case "credentials":
		add(KindCredential, item.id, workspaceNoSecret)
	case "snippets":
		add(KindSnippet, item.id, workspaceUnsupported)
		snippets := view.Query().SnippetRow
		row, err := snippets.WithContext(ctx).Where(snippets.ID.Eq(item.id)).First()
		if err != nil {
			return source, err
		}
		if row.Steps != "" || row.Description != "" {
			// Steps that cannot be read are reported. A snippet without steps of its own has no second object, and so no place
			// for its description, see workspacePartial.
			if _, exists, err := snippetStepsObjectFromRow(*row); err != nil {
				source.unavailable = workspaceDamaged
			} else if exists {
				add(KindSnippetSteps, store.SnippetStepsObjectID(item.id), workspaceDamaged)
			}
		}
	case "forwards":
		entry(account.ForwardRulesKey, item.id)
	case "recognition_rules":
		add(KindStateRule, item.id, workspaceUnsupported)
	case "known_hosts":
		add(KindKnownHost, item.id, workspaceUnsupported)
	case "ai_memory":
		add(KindMemory, item.id, workspaceUnsupported)
		entries := view.Query().MemoryEntry
		row, err := entries.WithContext(ctx).Where(entries.ID.Eq(item.id)).First()
		if err != nil {
			return source, err
		}
		if content, _ := memory.RedactText(row.Content); source.unavailable == "" && content != row.Content {
			source.unavailable = workspaceRedacted
		}
	case "scheduled_jobs":
		add(KindCron, item.id, workspaceUnsupported)
	case "ai_profiles":
		add(KindAIProfile, item.id, missing)
	case "ai_skills":
		add(KindSkill, skills.SyncObjectID(item.id), missing)
	case "voice_profiles":
		if item.setting != "user.voice."+userID {
			add(KindVoiceProfile, item.id, missing)
		} else {
			if migrated { // it was converted before, and nothing says whether the result is still there
				source.unavailable = workspaceUnsupported
				return source, nil
			}
			if err := voicePreferences(); err != nil {
				return source, err
			}
			all(KindVoiceProfile)
		}
	case "preferences":
		if item.entry != "" {
			key, found := strings.CutPrefix(item.setting, account.PreferenceUserKeyPrefix(userID))
			if !found {
				key = account.ProductionEnvironmentsKey
			}
			entry(key, item.entry)
			return source, nil
		}
		switch item.id {
		case "user.voice_prefs." + userID:
			if err := voicePreferences(); err != nil {
				return source, err
			}
			if len(source.objects) == 0 {
				source.unavailable = workspaceDamaged
			}
		default:
			add(KindPreference, preferenceObjectPrefix+strings.TrimPrefix(item.id, account.PreferenceUserKeyPrefix(userID)), workspaceUnsupported)
			if len(source.objects) == 1 && bareShortcut(source.objects[0].Payload) {
				source.unavailable = workspaceGuarded
			}
		}
	default:
		source.unavailable = workspaceUnsupported
	}
	return source, nil
}

// E2EEWorkspacePart is a piece of a file of an export. Pieces of one name follow each other.
type E2EEWorkspacePart struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

const (
	workspacePageBytes = 2 << 20
	workspacePageRows  = 500
)

// export returns the next pieces of an item. The cursor starts empty and is empty again after the last piece. The
// caller compares the content of the item before and after, so pages of different states are never taken for a copy.
func (o *workspaceStore) export(ctx context.Context, database *store.Store, userID string, kind *workspaceKind, id, cursor string) (parts []E2EEWorkspacePart, next string, err error) {
	if err := validWorkspaceUser(userID); err != nil {
		return nil, "", err
	}
	step, offset := 0, int64(0)
	if cursor != "" {
		first, second, _ := strings.Cut(cursor, ":")
		step, err = strconv.Atoi(first)
		if err == nil {
			offset, err = strconv.ParseInt(second, 10, 64)
		}
		if err != nil || step < 0 || offset < 0 {
			return nil, "", e2eeInvalid("export cursor")
		}
	}
	at := func(step int, offset int64) string { return strconv.Itoa(step) + ":" + strconv.FormatInt(offset, 10) }
	if kind.name == workspaceKeptFiles {
		return o.exportFile(userID, id, offset, at)
	}
	if step >= len(kind.tables) {
		return nil, "", nil
	}
	name := kind.tables[step]
	if name == "transcript_chunk" {
		return exportTranscript(ctx, database, userID, id, offset, step, at)
	}
	table := workspaceTables[name]
	if table.derived {
		return nil, at(step+1, 0), nil
	}
	query := table.ordered(workspaceOwned(o.db.WithContext(ctx), name, userID)).Offset(int(offset)).Limit(workspacePageRows)
	if !kind.whole {
		query = query.Where(clause.Eq{Column: workspaceColumn(table.by), Value: id})
	}
	var lines []byte
	count, full := int64(0), false
	errFull := errors.New("page is full")
	err = readWorkspaceRows(query, func(row map[string]any) error {
		line, err := json.Marshal(readableRow(row))
		if err != nil {
			return err
		}
		lines = append(append(lines, line...), '\n')
		count++
		if len(lines) >= workspacePageBytes {
			full = true
			return errFull
		}
		return nil
	})
	if err != nil && !errors.Is(err, errFull) {
		return nil, "", syncDBError(err)
	}
	if len(lines) > 0 {
		parts = []E2EEWorkspacePart{{Name: name + ".jsonl", Data: lines}}
	}
	if full || count == workspacePageRows {
		return parts, at(step, offset+count), nil
	}
	if step+1 < len(kind.tables) {
		next = at(step+1, 0)
	}
	return parts, next, nil
}

// readableRow keeps text as text. Other bytes become an object with the key base64.
func readableRow(row map[string]any) map[string]any {
	for name, value := range row {
		if data, ok := value.([]byte); ok {
			row[name] = readableBytes(data)
		}
	}
	return row
}

func readableBytes(data []byte) any {
	if utf8.Valid(data) {
		return string(data)
	}
	return map[string]string{"base64": base64.StdEncoding.EncodeToString(data)}
}

func (o *workspaceStore) exportFile(userID, id string, offset int64, at func(int, int64) string) ([]E2EEWorkspacePart, string, error) {
	name, file, err := o.files.OpenKept(userID, id)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = file.Close() }()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, "", err
	}
	data, err := io.ReadAll(io.LimitReader(file, workspacePageBytes))
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(data) == workspacePageBytes {
		next = at(0, offset+int64(len(data)))
	}
	return []E2EEWorkspacePart{{Name: name, Data: data}}, next, nil
}

// exportTranscript writes the recording as the terminal output alone and as events with their times.
func exportTranscript(ctx context.Context, database *store.Store, userID, id string, offset int64, step int, at func(int, int64) string) ([]E2EEWorkspacePart, string, error) {
	chunks, err := database.TranscriptChunks(ipc.WithUserID(ctx, userID), id, offset, workspacePageBytes/2)
	if err != nil {
		return nil, "", err
	}
	if len(chunks) == 0 {
		return nil, at(step+1, 0), nil
	}
	var events, output []byte
	for _, chunk := range chunks {
		line, err := json.Marshal(map[string]any{"seq": chunk.Seq, "ts": chunk.TS, "kind": chunk.Kind, "tab": chunk.TabID, "data": readableBytes(chunk.Data)})
		if err != nil {
			return nil, "", err
		}
		events = append(append(events, line...), '\n')
		if chunk.Kind == 0 {
			output = append(output, chunk.Data...)
		}
	}
	parts := []E2EEWorkspacePart{{Name: "events.jsonl", Data: events}}
	if len(output) > 0 {
		parts = append(parts, E2EEWorkspacePart{Name: "output.txt", Data: output})
	}
	return parts, at(step, chunks[len(chunks)-1].Seq+1), nil
}
