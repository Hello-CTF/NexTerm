package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	stdsync "sync"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ai/restricted"
	"github.com/Hello-CTF/NexTerm/internal/dbtest"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// fakeWorkspaceFiles holds one content per account and entry.
type fakeWorkspaceFiles struct {
	mu     stdsync.Mutex
	kept   map[string]map[string]string
	others map[string]map[string][2]int64
	keys   map[string]string
	drafts map[string]bool // interrupted writes of keys

	left       map[string]map[string]string // account and entry of the data directory to its content
	unreadable map[string]bool              // entries that cannot be read
	busy       map[string]bool              // entries that are being used
}

func newFakeWorkspaceFiles() *fakeWorkspaceFiles {
	return &fakeWorkspaceFiles{kept: map[string]map[string]string{}, others: map[string]map[string][2]int64{}, keys: map[string]string{},
		left: map[string]map[string]string{}, unreadable: map[string]bool{}, busy: map[string]bool{}}
}

func (f *fakeWorkspaceFiles) Leftovers(userID, name string) ([]E2EEWorkspaceFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	content, ok := f.left[userID][name]
	if f.unreadable[name] {
		return nil, ErrE2EEWorkspaceFileUnreadable
	}
	if !ok {
		return nil, nil
	}
	return []E2EEWorkspaceFile{{ID: name, Content: content, Bytes: int64(len(content))}}, nil
}

func (f *fakeWorkspaceFiles) RemoveLeftover(userID, name string, file E2EEWorkspaceFile) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.busy[name] || f.left[userID][name] != file.Content || file.ID != name {
		return ErrE2EEWorkspaceFileChanged
	}
	delete(f.left[userID], name)
	return nil
}

func (f *fakeWorkspaceFiles) RemoveEmpty(string, string, string) error { return nil }

func (f *fakeWorkspaceFiles) HostKeys(userID string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if content, ok := f.keys[userID]; ok {
		return []byte(content), nil
	}
	return nil, nil
}

func (f *fakeWorkspaceFiles) RemoveHostKeyLeftovers(userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.drafts, userID)
	return nil
}

func (f *fakeWorkspaceFiles) RemoveHostKeys(userID string, content []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.keys[userID] == string(content) {
		delete(f.keys, userID)
	}
	return nil
}

type nopSeekCloser struct{ io.ReadSeeker }

func (nopSeekCloser) Close() error { return nil }

func (f *fakeWorkspaceFiles) Kept(userID string) (files []E2EEWorkspaceFile, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, content := range f.kept[userID] {
		files = append(files, E2EEWorkspaceFile{ID: id, Name: id + ".txt", Bytes: int64(len(content)), Content: content, Modified: 1})
	}
	return files, nil
}

func (f *fakeWorkspaceFiles) OpenKept(userID, id string) (string, io.ReadSeekCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	content, ok := f.kept[userID][id]
	if !ok {
		return "", nil, errors.New("no such file")
	}
	return id + ".txt", nopSeekCloser{strings.NewReader(content)}, nil
}

func (f *fakeWorkspaceFiles) RemoveKept(userID, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.kept[userID], id)
	return nil
}

func (f *fakeWorkspaceFiles) Others(userID string) (map[string][2]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.others[userID]), nil
}

type workspaceSeeder struct {
	db     *gorm.DB
	cache  stdsync.Map
	count  int
	parent map[string]map[string]string // table and owner to the text columns of its last row
}

// seed adds one row for the owner, with every reference to another table of the same owner filled in. It reports false
// while a referenced row is missing.
func (s *workspaceSeeder) seed(t *testing.T, value any, owner, device string, set map[string]string) bool {
	t.Helper()
	parsed := must(schema.Parse(value, &s.cache, s.db.NamingStrategy))
	set = maps.Clone(set)
	if set == nil {
		set = map[string]string{}
	}
	for _, relation := range parsed.Relationships.Relations {
		constraint := relation.ParseConstraint()
		if constraint == nil || constraint.ReferenceSchema.Table == parsed.Table || constraint.ReferenceSchema.Table == "app_user" {
			continue
		}
		parent, ok := s.parent[constraint.ReferenceSchema.Table+"|"+owner]
		if !ok {
			return false
		}
		for index, field := range constraint.ForeignKeys {
			if set[field.DBName] == "" {
				set[field.DBName] = parent[constraint.References[index].DBName]
			}
		}
	}
	row := reflect.New(parsed.ModelType)
	columns := map[string]string{}
	for _, field := range parsed.Fields {
		if field.DBName == "" || field.AutoIncrement {
			continue
		}
		s.count++
		text, given := set[field.DBName]
		switch {
		case given:
		case field.DBName == "device_id":
			text = device
		case slices.Contains([]string{"owner_id", "user_id", "recipient_id"}, field.DBName):
			text = owner
		default:
			text = fmt.Sprintf("v%d", s.count)
		}
		target := field.ReflectValueOf(context.Background(), row.Elem())
		if target.Kind() == reflect.Pointer {
			if !given && field.DBName != "user_id" {
				continue
			}
			target.Set(reflect.New(target.Type().Elem()))
			target = target.Elem()
		}
		switch target.Kind() {
		case reflect.String:
			target.SetString(text)
			columns[field.DBName] = text
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			target.SetInt(int64(s.count))
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			target.SetUint(uint64(s.count))
		case reflect.Float32, reflect.Float64:
			target.SetFloat(1)
		case reflect.Slice:
			if target.Type().Elem().Kind() == reflect.Uint8 {
				target.SetBytes([]byte(text))
			}
		case reflect.Bool:
		default:
			t.Fatalf("%s.%s: %s", parsed.Table, field.DBName, target.Kind())
		}
	}
	if err := s.db.Omit(clause.Associations).Create(row.Interface()).Error; err != nil {
		t.Fatalf("seed %s: %v", parsed.Table, err)
	}
	s.parent[parsed.Table+"|"+owner] = columns
	return true
}

func workspaceSettingKeys(userID string) (keys []string) {
	for _, kind := range workspaceKinds {
		for _, pattern := range kind.settings {
			if pattern == "upgrade.*" {
				pattern = "upgrade.layout.<id>"
			} else if pattern == "sync.optin.*" {
				pattern = "sync.optin.memory.<id>"
			}
			keys = append(keys, strings.ReplaceAll(strings.ReplaceAll(pattern, "<id>", userID), "*", "x"))
		}
	}
	return keys
}

// workspaceFixture has two accounts with a row in every table and every setting, and rows without an owner. The first
// account is encrypted.
type workspaceFixture struct {
	db      *store.Store
	store   *workspaceStore
	files   *fakeWorkspaceFiles
	seeder  *workspaceSeeder
	userID  string
	other   string
	session string
	hash    string
}

func newWorkspaceFixture(t *testing.T) *workspaceFixture {
	t.Helper()
	ctx := context.Background()
	db := dbtest.NewFixture(t).OpenStore(t)
	accounts := account.New(db.GORM())
	f := &workspaceFixture{db: db, seeder: &workspaceSeeder{db: db.GORM(), parent: map[string]map[string]string{}},
		files: newFakeWorkspaceFiles()}
	f.userID = must(accounts.CreateUser(ctx, "alice", "", e2eeTestPassword)).ID
	f.other = must(accounts.CreateUser(ctx, "bob", "", e2eeTestPassword)).ID
	if err := db.GORM().Exec("UPDATE app_user SET must_change_password = ?", false).Error; err != nil {
		t.Fatal(err)
	}
	_, first := encryptE2EEAccount(t, db.GORM(), f.userID)
	f.store = &workspaceStore{e2eeStore: newE2EEStore(db.GORM()), files: f.files}
	hash, ok, err := accounts.VerifyPassword(ctx, f.userID, e2eeTestPassword)
	if err != nil || !ok {
		t.Fatal(err)
	}
	f.hash = hash
	for _, owner := range []string{f.userID, f.other, ""} {
		f.seed(t, owner)
	}
	f.session = f.seeder.parent["user_session|"+f.userID]["id"]
	if err := db.GORM().Exec("UPDATE user_session SET e2ee_member = ?, revoked_at = NULL WHERE id = ?", first.device.ID(), f.session).Error; err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *workspaceFixture) seed(t *testing.T, owner string) {
	t.Helper()
	device := ids.New()
	pending := map[string]any{}
	for _, value := range model.AllModels {
		table := value.(schema.Tabler).TableName()
		if table == "app_user" || table == "setting" || strings.HasPrefix(table, "user_e2ee") || slices.Contains(workspaceServerTables, table) {
			continue
		}
		// Without an account there is no row that has to name one.
		if owner == "" && slices.ContainsFunc(must(schema.Parse(value, &f.seeder.cache, f.db.GORM().NamingStrategy)).PrimaryFieldDBNames, func(name string) bool { return name == "user_id" }) {
			continue
		}
		if kind := workspaceKindOfTable(table); owner == "" && !kind.deletable() {
			continue
		}
		pending[table] = value
	}
	for len(pending) > 0 {
		progress := false
		for _, table := range slices.Sorted(maps.Keys(pending)) {
			set := map[string]string{}
			switch table {
			case "user_device":
				set["id"] = device
			case "memory_entry", "memory_settings":
				set["tenant"], set["subject"] = "user", owner
				if owner == "" {
					set["tenant"], set["subject"] = "local", "default"
				}
			case "cron_job":
				set["owner_kind"] = "account"
			case "asset_group":
				if parent := f.seeder.parent["asset_group|"+owner]; parent != nil {
					set["parent_id"] = parent["id"]
				}
			}
			// The rows that name a device wait for it.
			if table != "user_device" && pending["user_device"] != nil && (strings.HasPrefix(table, "device_") || table == "host_share") {
				continue
			}
			if !f.seeder.seed(t, pending[table], owner, device, set) {
				continue
			}
			if table == "asset_group" && set["parent_id"] == "" {
				progress = true
				continue // once more, as a group in the first one
			}
			delete(pending, table)
			progress = true
		}
		if !progress {
			t.Fatalf("cannot seed %v", slices.Sorted(maps.Keys(pending)))
		}
	}
	keys := workspaceSettingKeys(owner)
	if owner == "" {
		keys = []string{"user.layout", "ai.permission", "prefs.default.x", "forward.rules_shared"}
	}
	for index, key := range keys {
		row := store.Setting{Key: key, Value: fmt.Sprintf(`"%d"`, index), UpdatedAt: int64(index + 1)}
		if strings.HasPrefix(key, "ai.restricted.") || strings.HasPrefix(key, knownHostSilentPrefix) {
			row.Value, row.UpdatedAt = restricted.Mark, 1 // as the deletion writes them again
		}
		if key == restricted.Key(restricted.Permission, owner) {
			row.Value = restricted.RulesAndHostLost // for the seeded permissions, which nobody can read
		}
		if err := f.db.GORM().Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	f.files.kept[owner] = map[string]string{ids.New(): "content of " + owner}
	f.files.left[owner] = map[string]string{E2EEWorkspaceStagedFiles: "upload of " + owner, E2EEWorkspaceInventoryWatches: "watch of " + owner,
		E2EEWorkspaceStagingTargets: "targets of " + owner}
	f.files.others[owner] = map[string][2]int64{E2EEWorkspaceUnassigned: {1, 0}}
}

func workspaceKindOfTable(table string) *workspaceKind {
	for index := range workspaceKinds {
		if slices.Contains(workspaceKinds[index].tables, table) {
			return &workspaceKinds[index]
		}
	}
	return nil
}

// dump returns every row of the database as text, per table.
func (f *workspaceFixture) dump(t *testing.T) map[string][]string {
	t.Helper()
	tables := map[string][]string{}
	for _, value := range model.AllModels {
		table := value.(schema.Tabler).TableName()
		if strings.HasPrefix(table, "user_e2ee") {
			continue
		}
		if err := readWorkspaceRows(f.db.GORM().Table(table), func(row map[string]any) error {
			var line strings.Builder
			for _, column := range slices.Sorted(maps.Keys(row)) {
				text, null := workspaceText(row[column])
				fmt.Fprintf(&line, "%s=%q,%v ", column, text, null)
			}
			tables[table] = append(tables[table], line.String())
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		slices.Sort(tables[table])
	}
	return tables
}

func (f *workspaceFixture) view(t *testing.T) *workspaceView {
	t.Helper()
	return must(f.store.view(context.Background(), f.userID))
}

// decide settles every open item in the way its kind is meant to go.
func (f *workspaceFixture) decide(t *testing.T) {
	t.Helper()
	view, refs := f.view(t), map[E2EEWorkspaceItemState][]E2EEWorkspaceItemRef{}
	for _, item := range view.units {
		if view.stateOf(item) != E2EEWorkspaceOpen {
			continue
		}
		status := E2EEWorkspaceTransferred
		if item.kind.fate == E2EEWorkspaceExport {
			status = E2EEWorkspaceExported
		}
		if item.kind.name == "snippets" {
			status = E2EEWorkspaceGivenUp
		}
		refs[status] = append(refs[status], item.ref())
	}
	for status, items := range refs {
		if _, changed, err := f.store.settle(context.Background(), f.userID, f.session, status, items); err != nil || changed != 0 {
			t.Fatalf("settle %s: %d changed, %v", status, changed, err)
		}
	}
}

func (f *workspaceFixture) request(view *workspaceView) workspaceConfirm {
	return workspaceConfirm{Digest: view.digest, Deletable: view.deletable, Lost: view.lost, AccountKept: view.accountKept, SessionID: f.session, PasswordHash: f.hash}
}

func requireWorkspaceRefusal(t *testing.T, err error, reason E2EEReason) {
	t.Helper()
	var refused *ipc.Error
	if !errors.As(err, &refused) || refused.Detail != (e2eeSwitchRefusal{Reason: reason}) {
		t.Fatalf("err = %v, want %s", err, reason)
	}
}

// deletableRow reports whether a dumped row of the table belongs to the account and may be deleted.
func (f *workspaceFixture) deletableRow(table, line string) bool {
	if table == "setting" {
		_, key, _ := strings.Cut(line, `key="`)
		key, _, _ = strings.Cut(key, `"`)
		kind := matchWorkspaceSetting(key, f.userID)
		return workspaceOwns(key, f.userID) && kind != nil && kind.deletable()
	}
	kind := workspaceKindOfTable(table)
	if kind == nil || !kind.deletable() {
		return false
	}
	return strings.Contains(line, `owner_id="`+f.userID+`"`) || strings.Contains(line, `user_id="`+f.userID+`"`) || strings.Contains(line, `subject="`+f.userID+`"`)
}

// Everything the user confirmed goes, and nothing else: not another account's rows, not rows without an owner, not a
// kind that stays, and not what was written after the confirmation.
func TestDatabaseE2EEWorkspaceDeletion(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	before := f.dump(t)

	view := f.view(t)
	if again := f.view(t); again.digest != view.digest {
		t.Fatal("two inventories of the same data differ")
	}
	if !reflect.DeepEqual(f.dump(t), before) {
		t.Fatal("the inventory changed the database")
	}
	entries := map[string]E2EEWorkspaceEntry{}
	for _, entry := range view.entries {
		entries[entry.Kind] = entry
	}
	for _, kind := range workspaceKinds {
		if entries[kind.name].Items == 0 && kind.name != "known_hosts_copy" {
			t.Errorf("the inventory does not name %s", kind.name)
		}
	}
	requireWorkspaceRefusal(t, f.store.confirm(ctx, f.userID, f.request(view)), E2EEReasonWorkspaceOpen)

	f.decide(t)
	view = f.view(t)
	if view.open != 0 || view.deletable == 0 || view.lost == 0 {
		t.Fatalf("view = %d open, %d deletable, %d lost", view.open, view.deletable, view.lost)
	}
	for _, change := range []func(*workspaceConfirm){
		func(r *workspaceConfirm) { r.Digest = "other" }, func(r *workspaceConfirm) { r.Deletable++ }, func(r *workspaceConfirm) { r.Lost-- },
	} {
		request := f.request(view)
		change(&request)
		requireWorkspaceRefusal(t, f.store.confirm(ctx, f.userID, request), E2EEReasonWorkspaceChanged)
	}
	request := f.request(view)
	request.PasswordHash = "old"
	requireWorkspaceRefusal(t, f.store.confirm(ctx, f.userID, request), E2EEReasonWrongPassword)
	request = f.request(view)
	request.SessionID = f.seeder.parent["user_session|"+f.other]["id"]
	requireWorkspaceRefusal(t, f.store.confirm(ctx, f.userID, request), E2EEReasonNotMember)
	if _, err := f.store.remove(ctx, f.userID); !errors.Is(err, errWorkspaceHalted) || !reflect.DeepEqual(f.dump(t), before) {
		t.Fatalf("deleted without a confirmation: %v", err)
	}
	if err := f.store.confirm(ctx, f.userID, f.request(view)); err != nil {
		t.Fatal(err)
	}
	requireWorkspaceRefusal(t, f.store.confirm(ctx, f.userID, f.request(view)), E2EEReasonWorkspaceDeleting)

	// An older server version may still write. What it wrote is not what the user saw.
	if err := f.db.GORM().Exec("UPDATE state_rule SET pattern = ? WHERE owner_id = ?", "changed later", f.userID).Error; err != nil {
		t.Fatal(err)
	}
	f.seeder.seed(t, model.SnippetRow{}, f.userID, "", map[string]string{"name": "written later"})
	f.seeder.seed(t, model.MessageRow{}, f.userID, "", map[string]string{"content_json": "written later"})
	middle := f.dump(t)
	done, err := f.store.remove(ctx, f.userID)
	if err != nil {
		t.Fatal(err)
	}
	after, want := f.dump(t), map[string][]string{}
	for table, rows := range middle {
		for _, row := range rows {
			late := strings.Contains(row, "changed later") || strings.Contains(row, "written later")
			// The message arrived in a conversation, so the conversation stays with all of its messages.
			late = late || table == "ai_conversation" || table == "ai_message"
			if late || !f.deletableRow(table, row) {
				want[table] = append(want[table], row)
			}
		}
	}
	for table := range middle {
		if !slices.Equal(after[table], want[table]) {
			t.Errorf("%s after the deletion:\n%s\nwant\n%s", table, strings.Join(after[table], "\n"), strings.Join(want[table], "\n"))
		}
	}
	if len(f.files.kept[f.userID]) != 0 || len(f.files.kept[f.other]) != 1 || len(f.files.kept[""]) != 1 ||
		len(f.files.left[f.userID]) != 0 || len(f.files.left[f.other]) != 3 || len(f.files.left[""]) != 3 {
		t.Fatalf("files = %v, %v", f.files.kept, f.files.left)
	}
	if done.State != store.E2EEWorkspaceDone || done.Deleted != view.deletable-2 || done.Remaining != 3 {
		t.Fatalf("done = %+v of %d", done, view.deletable)
	}
	if view = f.view(t); view.open != 3 {
		t.Fatalf("%d open after the deletion, want what was written later", view.open)
	}
}

// begin decides everything and confirms the deletion.
func (f *workspaceFixture) begin(t *testing.T) *workspaceView {
	t.Helper()
	f.decide(t)
	view := f.view(t)
	if err := f.store.confirm(context.Background(), f.userID, f.request(view)); err != nil {
		t.Fatal(err)
	}
	return view
}

func (f *workspaceFixture) ledger(t *testing.T) (count int64) {
	t.Helper()
	if err := f.db.GORM().Model(&store.UserE2EEWorkspaceItem{}).Where("user_id = ?", f.userID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

// Every foreign key into a table that a deletion reaches is checked before the row goes. Otherwise the database would
// delete or change rows that nobody confirmed.
func TestE2EEWorkspaceKnowsEveryReference(t *testing.T) {
	cache := &stdsync.Map{}
	for _, value := range model.AllModels {
		parsed := must(schema.Parse(value, cache, schema.NamingStrategy{}))
		for _, relation := range parsed.Relationships.Relations {
			constraint := relation.ParseConstraint()
			if constraint == nil || constraint.Schema.Table != parsed.Table {
				continue
			}
			target := constraint.ReferenceSchema.Table
			kind := workspaceKindOfTable(target)
			if kind == nil || !kind.deletable() {
				continue
			}
			// The rows of an item in its other tables go first, by name. A key of several columns has the owner in it.
			inside := slices.Index(kind.tables, parsed.Table) > slices.Index(kind.tables, target) &&
				slices.ContainsFunc(constraint.ForeignKeys, func(field *schema.Field) bool { return field.DBName == workspaceTables[parsed.Table].by })
			held := slices.ContainsFunc(constraint.ForeignKeys, func(field *schema.Field) bool {
				return slices.Contains(workspaceTables[target].held, workspaceRef{parsed.Table, field.DBName})
			})
			if !inside && !held {
				t.Errorf("%s refers to %s and is not checked", parsed.Table, target)
			}
		}
	}
	for _, kind := range workspaceKinds {
		for _, table := range kind.tables {
			if _, ok := workspaceTables[table]; ok != kind.deletable() {
				t.Errorf("%s of %s: described for a deletion is %v", table, kind.name, ok)
			}
		}
	}
}

// What may be deleted is one line per kind: a kind that stays is never deleted, also when a decision about it is in the
// database, and the same data goes once its line says so.
func TestDatabaseE2EEWorkspaceFatesDecide(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	f.begin(t)
	for _, kind := range workspaceKinds {
		if kind.deletable() {
			continue
		}
		for _, id := range append(slices.Clone(kind.settings), workspaceWhole) {
			for _, status := range []string{store.E2EEWorkspaceItemLost, string(E2EEWorkspaceGivenUp), string(E2EEWorkspaceTransferred)} {
				if err := f.db.GORM().Clauses(clause.OnConflict{UpdateAll: true}).Create(&store.UserE2EEWorkspaceItem{UserID: f.userID, Kind: kind.name,
					ItemID: strings.ReplaceAll(id, "<id>", f.userID), Hash: []byte("x"), Status: status, Records: 1}).Error; err != nil {
					t.Fatal(err)
				}
				before := f.dump(t)
				if err := f.store.removeItem(ctx, f.userID, kind.name, strings.ReplaceAll(id, "<id>", f.userID), false); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(f.dump(t), before) {
					t.Fatalf("%s was deleted", kind.name)
				}
			}
		}
	}
	// A decision that does not fit the kind counts for nothing either.
	if err := f.db.GORM().Model(&store.UserE2EEWorkspaceItem{}).Where("user_id = ? AND kind = ?", f.userID, "hosts").Update("status", store.E2EEWorkspaceItemLost).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.remove(ctx, f.userID); err != nil {
		t.Fatal(err)
	}
	if count := len(must(readWorkspaceItems(ctx, f.db.GORM(), f.userID, workspaceKindNamed("hosts"), "", false))); count != 1 {
		t.Fatalf("%d hosts are left, want the one without a valid decision", count)
	}
}

// Each undecided kind that is made of settings needs only its line changed.
func TestE2EEWorkspaceUndecidedKindsNeedOneLine(t *testing.T) {
	ctx := context.Background()
	for index := range workspaceKinds {
		if !workspaceKinds[index].undecided || len(workspaceKinds[index].settings) == 0 || len(workspaceKinds[index].tables) != 0 {
			continue
		}
		t.Run(workspaceKinds[index].name, func(t *testing.T) {
			f := newWorkspaceFixture(t)
			before := len(must(readWorkspaceSettings(f.db.GORM(), f.other)))
			previous := workspaceKinds[index]
			t.Cleanup(func() { workspaceKinds[index] = previous })
			workspaceKinds[index].fate, workspaceKinds[index].undecided = E2EEWorkspaceLost, false
			f.begin(t)
			if _, err := f.store.remove(ctx, f.userID); err != nil {
				t.Fatal(err)
			}
			for _, setting := range must(readWorkspaceSettings(f.db.GORM(), f.userID)) {
				if matchWorkspaceSetting(setting.Key, f.userID) == &workspaceKinds[index] {
					t.Errorf("%s is left", setting.Key)
				}
			}
			if after := len(must(readWorkspaceSettings(f.db.GORM(), f.other))); after != before {
				t.Errorf("the other account has %d settings, had %d", after, before)
			}
		})
	}
}

// Data this version does not know blocks the deletion.
func TestDatabaseE2EEWorkspaceUnknownDataBlocks(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	f.decide(t)
	refused := func(name string) {
		t.Helper()
		view := f.view(t)
		if view.open != 1 || view.entries[len(view.entries)-1].Kind != name || view.entries[len(view.entries)-1].Fate != E2EEWorkspaceUnknown {
			t.Fatalf("open = %d, last entry = %+v, want %s", view.open, view.entries[len(view.entries)-1], name)
		}
		requireWorkspaceRefusal(t, f.store.confirm(ctx, f.userID, f.request(view)), E2EEReasonWorkspaceOpen)
	}
	if f.view(t).open != 0 {
		t.Fatal("something is open already")
	}
	key := "of.a.later.version." + f.userID
	if err := f.db.GORM().Create(&store.Setting{Key: key, Value: "1"}).Error; err != nil {
		t.Fatal(err)
	}
	refused("setting of.a.later.version.<id>")
	f.db.GORM().Where(clause.Eq{Column: workspaceColumn("key"), Value: key}).Delete(&store.Setting{})

	if err := f.db.GORM().Exec("CREATE TABLE runbook_template (id VARCHAR(64) PRIMARY KEY, owner_id VARCHAR(64))").Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.db.GORM().Exec("DROP TABLE runbook_template") })
	insert := "INSERT INTO runbook_template (id, owner_id) VALUES (?, ?)"
	if err := errors.Join(f.db.GORM().Exec(insert, "1", f.other).Error, f.db.GORM().Exec(insert, "2", "").Error); err != nil {
		t.Fatal(err)
	}
	if f.view(t).open != 0 {
		t.Fatal("data of another account blocks this one")
	}
	if err := f.db.GORM().Exec(insert, "3", f.userID).Error; err != nil {
		t.Fatal(err)
	}
	refused("table runbook_template")
	f.db.GORM().Exec("DELETE FROM runbook_template")

	f.files.others[f.userID]["later-version"] = [2]int64{1, 0}
	refused("file later-version")
	delete(f.files.others[f.userID], "later-version")

	// A file that cannot be read can hold something of the account.
	f.files.unreadable[E2EEWorkspaceInventoryWatches] = true
	refused("file " + E2EEWorkspaceInventoryWatches)
}

// A deletion goes on after an interruption at any item, and ends at once when it is not confirmed any more.
func TestDatabaseE2EEWorkspaceResumeAndHalt(t *testing.T) {
	ctx := context.Background()
	halts := map[string]func(t *testing.T, f *workspaceFixture){
		"encryption off begins": func(t *testing.T, f *workspaceFixture) {
			if err := f.db.GORM().Model(&store.UserE2EE{}).Where("user_id = ?", f.userID).Update("mode", string(account.E2EEDisabling)).Error; err != nil {
				t.Fatal(err)
			}
		},
		"administrator reset": func(t *testing.T, f *workspaceFixture) {
			if _, err := account.New(f.db.GORM()).AdminResetUserKeeping(ctx, f.userID); err != nil {
				t.Fatal(err)
			}
		},
		"disabled by an administrator": func(t *testing.T, f *workspaceFixture) {
			if err := account.New(f.db.GORM()).SetUserDisabled(ctx, f.userID, true); err != nil {
				t.Fatal(err)
			}
		},
		"disabled and enabled again": func(t *testing.T, f *workspaceFixture) {
			for _, disabled := range []bool{true, false} {
				if err := account.New(f.db.GORM()).SetUserDisabled(ctx, f.userID, disabled); err != nil {
					t.Fatal(err)
				}
			}
		},
		"account deletion begins": func(t *testing.T, f *workspaceFixture) {
			if _, err := account.New(f.db.GORM()).BeginDeleteUser(ctx, f.userID, ""); err != nil {
				t.Fatal(err)
			}
		},
		"account disabled": func(t *testing.T, f *workspaceFixture) {
			if err := f.db.GORM().Exec("UPDATE app_user SET state = 'disabled' WHERE id = ?", f.userID).Error; err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, halt := range halts {
		t.Run(name, func(t *testing.T) {
			f := newWorkspaceFixture(t)
			f.begin(t)
			for _, kind := range []string{"snippets", "ai_watches"} {
				for _, item := range must(readWorkspaceItems(ctx, f.db.GORM(), f.userID, workspaceKindNamed(kind), "", false)) {
					if err := f.store.removeItem(ctx, f.userID, kind, item.id, false); err != nil {
						t.Fatal(err)
					}
				}
			}
			halt(t, f)
			before := f.dump(t)
			if _, err := f.store.remove(ctx, f.userID); !errors.Is(err, errWorkspaceHalted) {
				t.Fatalf("remove = %v", err)
			}
			// Whatever stopped it, it does not go on by itself once the account can be used again.
			if ids := must(f.store.unfinished(ctx)); len(ids) != 0 {
				t.Fatalf("unfinished = %v", ids)
			}
			if err := f.db.GORM().Exec("UPDATE app_user SET state = 'active', must_change_password = ?, deleting_at = NULL WHERE id = ?", false, f.userID).Error; err != nil {
				t.Fatal(err)
			}
			if err := f.db.GORM().Model(&store.UserE2EE{}).Where("user_id = ?", f.userID).Update("mode", string(account.E2EEActive)).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.remove(ctx, f.userID); !errors.Is(err, errWorkspaceHalted) {
				t.Fatalf("remove after the account was usable again = %v", err)
			}
			after := f.dump(t)
			for _, table := range []string{"app_user", "user_e2ee", "user_e2ee_workspace", "user_e2ee_workspace_item"} {
				delete(before, table)
				delete(after, table)
			}
			if !reflect.DeepEqual(after, before) || len(f.files.kept[f.userID]) != 1 {
				t.Fatal("a halted deletion deleted something")
			}
		})
	}
	t.Run("resume", func(t *testing.T) {
		f := newWorkspaceFixture(t)
		view := f.begin(t)
		if err := f.store.removeItem(ctx, f.userID, workspaceKeptFiles, slices.Collect(maps.Keys(f.files.kept[f.userID]))[0], false); err != nil {
			t.Fatal(err)
		}
		// The process ended after a file was deleted and before its decision was.
		if ids := must(f.store.unfinished(ctx)); !slices.Equal(ids, []string{f.userID}) {
			t.Fatalf("unfinished = %v", ids)
		}
		again := &workspaceStore{e2eeStore: newE2EEStore(f.db.GORM()), files: f.files}
		done, err := again.remove(ctx, f.userID)
		if err != nil || done.Deleted != view.deletable || done.Remaining != 0 || f.ledger(t) != 0 {
			t.Fatalf("done = %+v of %d, %v", done, view.deletable, err)
		}
		if ids := must(f.store.unfinished(ctx)); len(ids) != 0 {
			t.Fatalf("unfinished = %v", ids)
		}
	})
}

// Two servers can share the database and not the data directory. A file that is not found is not reported as deleted.
func TestDatabaseE2EEWorkspaceCountsAFileThatIsNotThere(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	view := f.begin(t)
	second := &workspaceStore{e2eeStore: newE2EEStore(f.db.GORM()), files: newFakeWorkspaceFiles()}
	done, err := second.remove(ctx, f.userID)
	if err != nil || done.Missing != 4 || done.Deleted != view.deletable-4 || done.Total != view.deletable {
		t.Fatalf("done = %+v of %d, %v", done, view.deletable, err)
	}
	if len(f.files.kept[f.userID]) != 1 || f.view(t).open != 1 {
		t.Fatal("the file of the first server is not open again")
	}
}

// A deletion and an administrator who disables the account do not block each other, and nothing goes on afterwards.
func TestDatabaseE2EEWorkspaceDisabledWhileDeleting(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	f.begin(t)
	removed := make(chan error, 1)
	go func() {
		_, err := f.store.remove(ctx, f.userID)
		removed <- err
	}()
	accounts := account.New(f.db.GORM())
	for _, disabled := range []bool{true, false} {
		if err := accounts.SetUserDisabled(ctx, f.userID, disabled); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-removed; err != nil && !errors.Is(err, errWorkspaceHalted) {
		t.Fatal(err)
	}
	if ids := must(f.store.unfinished(ctx)); len(ids) != 0 {
		t.Fatalf("unfinished = %v", ids)
	}
}

// A row that arrives between the read and the deletion of its item keeps the item.
func TestDatabaseE2EEWorkspaceLateRow(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	kind := workspaceKindNamed("batch_history")
	items := must(readWorkspaceItems(ctx, f.db.GORM(), f.userID, kind, "", false))
	f.seeder.seed(t, model.ExecBatchResultRow{}, f.userID, "", nil)
	before := f.dump(t)
	err := f.db.GORM().Transaction(func(tx *gorm.DB) error { return deleteWorkspaceRows(ctx, tx, f.userID, items[0]) })
	if !errors.Is(err, errWorkspaceHeld) || !reflect.DeepEqual(f.dump(t), before) {
		t.Fatalf("err = %v", err)
	}
}

// Two devices confirm at once, and the server starts the work twice: one confirmation counts and every item goes once.
func TestDatabaseE2EEWorkspaceConcurrentConfirmations(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	f.decide(t)
	view := f.view(t)
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- f.store.confirm(ctx, f.userID, f.request(view)) }()
	}
	first, second := <-errs, <-errs
	if (first == nil) == (second == nil) {
		t.Fatalf("confirmations = %v, %v", first, second)
	}
	for range 2 {
		go func() { _, err := f.store.remove(ctx, f.userID); errs <- err }()
	}
	for range 2 {
		if err := <-errs; err != nil && !errors.Is(err, errWorkspaceHalted) {
			t.Fatal(err)
		}
	}
	status := must(f.store.status(ctx, f.userID))
	if status.State != store.E2EEWorkspaceDone || status.Deleted != view.deletable || status.Remaining != 0 {
		t.Fatalf("status = %+v of %d", status, view.deletable)
	}
}

// Between the inventory and the lock another device may decide something.
func TestDatabaseE2EEWorkspaceConfirmSeesAnotherDecision(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	f.decide(t)
	view, reads := f.view(t), 0
	const name = "test:another-decision"
	if err := f.db.GORM().Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		// The first read of the state belongs to the inventory of the confirmation, the second to its lock. The
		// inventory also counts the rows of the table.
		if _, counts := tx.Statement.Dest.(*int64); !counts && tx.Statement.Table == "user_e2ee_workspace" {
			if reads++; reads == 2 {
				tx.AddError(tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE user_e2ee_workspace SET revision = revision + 1 WHERE user_id = ?", f.userID).Error)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	err := f.store.confirm(ctx, f.userID, f.request(view))
	if removed := f.db.GORM().Callback().Query().Remove(name); removed != nil {
		t.Fatal(removed)
	}
	requireWorkspaceRefusal(t, err, E2EEReasonWorkspaceChanged)
	if reads < 2 {
		t.Fatal("the test did not reach the lock")
	}
}

// While a deletion runs its list is complete: no decision changes it. Taking a decision back counts as one.
func TestDatabaseE2EEWorkspaceDecisionsAndTheirRevision(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	f.decide(t)
	view := f.view(t)
	snippet := view.units[slices.IndexFunc(view.units, func(item *workspaceItem) bool { return item.kind.name == "snippets" })].ref()
	if _, _, err := f.store.settle(ctx, f.userID, f.session, E2EEWorkspaceOpen, []E2EEWorkspaceItemRef{snippet}); err != nil {
		t.Fatal(err)
	}
	if again := f.view(t); again.revision != view.revision+1 || again.open != 1 {
		t.Fatalf("revision %d after %d, %d open", again.revision, view.revision, again.open)
	}
	f.begin(t)
	count := f.ledger(t)
	for _, status := range []E2EEWorkspaceItemState{E2EEWorkspaceOpen, E2EEWorkspaceTransferred, E2EEWorkspaceAccountKept, E2EEWorkspaceGivenUp} {
		_, _, err := f.store.settle(ctx, f.userID, f.session, status, []E2EEWorkspaceItemRef{snippet})
		requireWorkspaceRefusal(t, err, E2EEReasonWorkspaceDeleting)
	}
	if f.ledger(t) != count {
		t.Fatal("a decision changed the list of a running deletion")
	}
}

// A device cannot call data saved that the server holds the only copy of, nor copied what goes into a file.
func TestDatabaseE2EEWorkspaceStatusFitsTheKind(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	seen := map[E2EEWorkspaceFate]bool{}
	for _, item := range f.view(t).units {
		wrong := map[E2EEWorkspaceFate][]E2EEWorkspaceItemState{
			E2EEWorkspaceTransfer: {E2EEWorkspaceExported},
			E2EEWorkspaceExport:   {E2EEWorkspaceTransferred, E2EEWorkspaceAccountKept},
		}[item.kind.fate]
		for _, status := range wrong {
			seen[item.kind.fate] = true
			if _, _, err := f.store.settle(ctx, f.userID, f.session, status, []E2EEWorkspaceItemRef{item.ref()}); err == nil {
				t.Errorf("%s was marked as %s", item.kind.name, status)
			}
		}
	}
	if len(seen) != 2 || f.ledger(t) != 0 {
		t.Fatalf("seen %v, %d decisions", seen, f.ledger(t))
	}
}

// A row of another account that depends on an item keeps it, and a row of another account is never deleted, whatever the
// item names.
func TestDatabaseE2EEWorkspaceLeavesOtherAccounts(t *testing.T) {
	ctx := context.Background()
	f := newWorkspaceFixture(t)
	credential := f.seeder.parent["credential|"+f.userID]["id"]
	if err := f.db.GORM().Exec("UPDATE asset SET cred_id = ? WHERE owner_id = ?", credential, f.other).Error; err != nil {
		t.Fatal(err)
	}
	f.begin(t)
	if _, err := f.store.remove(ctx, f.userID); err != nil {
		t.Fatal(err)
	}
	var left, bound int64
	f.db.GORM().Table("credential").Where("id = ?", credential).Count(&left)
	f.db.GORM().Table("asset").Where("owner_id = ? AND cred_id = ?", f.other, credential).Count(&bound)
	if left != 1 || bound != 1 {
		t.Fatalf("%d credentials and %d hosts of the other account that use it are left", left, bound)
	}

	foreign := f.seeder.parent["snippet|"+f.other]["id"]
	item := &workspaceItem{kind: workspaceKindNamed("snippets"), id: foreign, rows: map[string][]string{"snippet": {foreign}}, counts: map[string]int64{"snippet": 1}}
	err := f.db.GORM().Transaction(func(tx *gorm.DB) error { return deleteWorkspaceRows(ctx, tx, f.userID, item) })
	f.db.GORM().Table("snippet").Where("id = ?", foreign).Count(&left)
	if !errors.Is(err, errWorkspaceHeld) || left != 1 {
		t.Fatalf("err = %v, %d left", err, left)
	}
}

// The server keeps the known hosts a second time in a file. It goes with the rows, and only when they explain all of it.
func TestDatabaseE2EEWorkspaceHostKeyCopy(t *testing.T) {
	ctx := context.Background()
	entry := func(row store.KnownHostRow) string {
		return fmt.Sprintf(`{"host":%q,"port":%d,"keyType":%q,"fingerprint":%q,"key":"eA=="}`, row.Host, row.Port, row.KeyType, row.Fingerprint)
	}
	file := func(entries ...string) string { return `{"version":1,"keys":[` + strings.Join(entries, ",") + `]}` }
	strange := entry(store.KnownHostRow{Host: "elsewhere", Port: 22, KeyType: "ssh-ed25519", Fingerprint: "SHA256:x"})
	for name, test := range map[string]struct {
		content func(own string) string
		// before is run after the confirmation.
		before func(f *workspaceFixture)
		listed int64 // before the deletion
		gone   bool
	}{
		"only known hosts":   {content: func(own string) string { return file(own) }, gone: true},
		"another entry":      {content: func(own string) string { return file(own, strange) }, listed: 1},
		"not readable":       {content: func(string) string { return `{"version":2}` }, listed: 1},
		"more than is known": {content: func(own string) string { return strings.Replace(file(own), `"version"`, `"note":"x","version"`, 1) }, listed: 1},
		"a changed row": {content: func(own string) string { return file(own) }, before: func(f *workspaceFixture) {
			f.db.GORM().Table("known_host").Where("owner_id = ?", f.userID).Update("added_at", 12345)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorkspaceFixture(t)
			var rows []store.KnownHostRow
			if err := f.db.GORM().Where("owner_id = ?", f.userID).Find(&rows).Error; err != nil || len(rows) != 1 {
				t.Fatalf("rows = %v, %v", rows, err)
			}
			f.files.keys[f.userID], f.files.keys[f.other] = test.content(entry(rows[0])), "of the other account"
			listed := func() (count int64) {
				for _, item := range f.view(t).entries {
					if item.Kind == "known_hosts_copy" {
						count = item.Items
					}
				}
				return count
			}
			if got := listed(); got != test.listed {
				t.Fatalf("%d entries are listed, want %d", got, test.listed)
			}
			f.begin(t)
			if test.before != nil {
				test.before(f)
			}
			if _, err := f.store.remove(ctx, f.userID); err != nil {
				t.Fatal(err)
			}
			if _, there := f.files.keys[f.userID]; there == test.gone {
				t.Fatalf("the copy is there: %v", there)
			}
			if test.listed > 0 && listed() == 0 {
				t.Fatal("the copy that stays is not listed")
			}
			if f.files.keys[f.other] == "" {
				t.Fatal("the copy of the other account is gone")
			}
		})
	}
	// A deletion that is not confirmed any more takes nothing.
	f := newWorkspaceFixture(t)
	f.files.keys[f.userID], f.files.drafts = file(), map[string]bool{f.userID: true, f.other: true}
	f.begin(t)
	if err := f.db.GORM().Model(&store.UserE2EE{}).Where("user_id = ?", f.userID).Update("mode", string(account.E2EEDisabling)).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.remove(ctx, f.userID); !errors.Is(err, errWorkspaceHalted) || f.files.keys[f.userID] == "" || len(f.files.drafts) != 2 {
		t.Fatalf("remove = %v, copy = %q, drafts = %v", err, f.files.keys[f.userID], f.files.drafts)
	}
	f = newWorkspaceFixture(t)
	f.files.drafts = map[string]bool{f.userID: true, f.other: true}
	f.begin(t)
	if _, err := f.store.remove(ctx, f.userID); err != nil || f.files.drafts[f.userID] || !f.files.drafts[f.other] {
		t.Fatalf("remove = %v, drafts = %v", err, f.files.drafts)
	}
}
