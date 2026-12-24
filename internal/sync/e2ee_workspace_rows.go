package sync

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// workspaceWhole is the item id of a kind that is decided as a whole.
const workspaceWhole = "all"

// workspaceTable says how the rows of a table form items. The rows are read by name, without the models: a column that
// this version does not know is part of the content too, and a change of it must be noticed.
type workspaceTable struct {
	// by names the item of a row; for a kind that is one item it groups the rows for the deletion.
	by    string
	order string // together with by it identifies a row
	name  string // shown to the user
	time  string
	// columns replaces the complete row. It keeps large content out: its length is compared instead.
	columns string
	// derived rows are rebuilt from the others. They are deleted with them and are not part of the content.
	derived bool
	// held names columns of other tables with a foreign key to by. The database would delete or change those rows
	// together with a row of this one, so that row stays while there are any.
	held []workspaceRef
}

type workspaceRef struct{ table, column string }

var workspaceTables = map[string]workspaceTable{
	"asset":        {by: "id", name: "name", time: "updated_at"},
	"asset_group":  {by: "id", name: "name", time: "updated_at", held: []workspaceRef{{"asset_group", "parent_id"}, {"asset", "group_id"}}},
	"credential":   {by: "id", name: "name", time: "updated_at", held: []workspaceRef{{"asset", "cred_id"}}},
	"snippet":      {by: "id", name: "name", time: "updated_at"},
	"forward_rule": {by: "id", time: "updated_at"},
	"state_rule":   {by: "id", name: "name", time: "updated_at"},
	"known_host":   {by: "id", name: "host", time: "added_at"},
	"memory_entry": {by: "id", name: "topic", time: "updated_at"},
	"cron_job":     {by: "id", name: "name", time: "updated_at"},

	"agent_watch":        {by: "id", time: "updated_at"},
	"agent_watch_target": {by: "target_id", time: "updated_at"},
	"agent_watch_outbox": {by: "delivery_id", time: "updated_at"},
	"ai_run":             {by: "id", time: "updated_at", held: []workspaceRef{{"ai_run_event", "run_id"}}},
	"ai_run_event":       {by: "run_id", order: "seq"},

	// None of these has a foreign key to another table, or is the target of one.
	"ai_hitl_run":        {by: "id", time: "updated_at"},
	"ai_checkpoint":      {by: "id", time: "updated_at"},
	"ai_agent_outcome":   {by: "operation_id", time: "updated_at"},
	"outcome_record":     {by: "idempotence_key", time: "created_at"},
	"memory_settings":    {by: "subject", time: "updated_at"},
	"user_setting":       {by: "key", time: "updated_at"},
	"terminal_recording": {by: "id", time: "started_at"},

	"ai_conversation": {by: "id", name: "title", time: "updated_at", held: []workspaceRef{{"ai_message", "conversation_id"}, {"ai_run", "conversation_id"}}},
	"ai_message":      {by: "conversation_id", order: "seq"},
	"transcript": {by: "id", name: "asset_name", time: "started_at", held: []workspaceRef{{"transcript_chunk", "transcript_id"}, {"transcript_chunk_ts", "transcript_id"},
		{"transcript_ts_index", "transcript_id"}, {"transcript_keyframe", "transcript_id"}}},
	"transcript_chunk":     {by: "transcript_id", order: "seq", columns: "transcript_id, seq, tab_id, ts, kind, LENGTH(data) AS data"},
	"transcript_chunk_ts":  {by: "transcript_id", derived: true},
	"transcript_ts_index":  {by: "transcript_id", derived: true},
	"transcript_keyframe":  {by: "transcript_id", derived: true},
	"command_log":          {by: "id"},
	"exec_batch":           {by: "id", time: "started_at"},
	"exec_batch_result":    {by: "batch_id", order: "session_id"},
	"exec_target_set":      {by: "id", time: "updated_at"},
	"exec_target_set_item": {by: "target_set_id", order: "session_id"},
}

// deletable reports whether a confirmed deletion may reach the kind at all.
func (k *workspaceKind) deletable() bool {
	return k.fate == E2EEWorkspaceTransfer || k.fate == E2EEWorkspaceExport || k.fate == E2EEWorkspaceLost
}

func workspaceKindNamed(name string) *workspaceKind {
	for index := range workspaceKinds {
		if workspaceKinds[index].name == name {
			return &workspaceKinds[index]
		}
	}
	return nil
}

// workspaceItem is one unit of decision with everything that belongs to it.
type workspaceItem struct {
	kind    *workspaceKind
	id      string
	hash    []byte
	name    string
	records int64
	bytes   int64
	updated int64

	rows     map[string][]string // the by values of the rows, per table
	counts   map[string]int64    // the rows per table
	settings []string            // complete keys
	content  hash.Hash

	// entries are set for an item that is a list (see units).
	entries []*workspaceItem
	// unreadable marks a list with entries that cannot be told apart.
	unreadable bool
	// setting and entry say where an entry of a list is stored, secret that it holds one.
	setting, entry string
	secret         bool
	// file is set for an entry outside the database.
	file *E2EEWorkspaceFile
}

func (i *workspaceItem) ref() E2EEWorkspaceItemRef {
	return E2EEWorkspaceItemRef{Kind: i.kind.name, ID: i.id, Hash: fmt.Sprintf("%x", i.hash)}
}

func workspaceColumn(name string) clause.Column { return clause.Column{Name: name} }

// workspaceOwned limits a statement to the rows of the account. Rows without an owner belong to the server.
func workspaceOwned(tx *gorm.DB, table, userID string) *gorm.DB {
	eq := func(column string) clause.Expression {
		return clause.Eq{Column: workspaceColumn(column), Value: userID}
	}
	query := tx.Table(table)
	devices := tx.Table("user_device").Select("id").Where("user_id = ?", userID)
	switch table {
	case "app_user":
		return query.Where(eq("id"))
	case "memory_entry", "memory_settings":
		return query.Where("tenant = ?", "user").Where(eq("subject"))
	case "device_agent", "device_p2p_key", "device_metrics", "device_metrics_hourly":
		return query.Where("device_id IN (?)", devices)
	case "host_share":
		return query.Where("owner_id = ? OR recipient_id = ?", userID, userID)
	}
	return query.Where(eq(workspaceOwnerColumns()[table]))
}

// workspaceOwnerColumns names the column with the account per table of this version.
var workspaceOwnerColumns = sync.OnceValue(func() map[string]string {
	owners, cache := map[string]string{}, &sync.Map{}
	for _, value := range model.AllModels {
		parsed, err := schema.Parse(value, cache, schema.NamingStrategy{})
		if err != nil {
			panic(err)
		}
		for _, column := range []string{"owner_id", "user_id"} {
			if owners[parsed.Table] == "" && parsed.FieldsByDBName[column] != nil {
				owners[parsed.Table] = column
			}
		}
	}
	return owners
})

// workspaceText is a database value in one form for all drivers.
func workspaceText(value any) (text string, null bool) {
	switch value := value.(type) {
	case nil:
		return "", true
	case []byte:
		return string(value), false
	case bool:
		if value {
			return "1", false
		}
		return "0", false
	case time.Time:
		return value.UTC().Format(time.RFC3339Nano), false
	default:
		return fmt.Sprint(value), false
	}
}

func hashWorkspaceField(w io.Writer, name string, value any) int64 {
	text, null := workspaceText(value)
	head := binary.BigEndian.AppendUint64(nil, uint64(len(name)))
	head = append(head, name...)
	if null {
		_, _ = w.Write(append(head, 0))
		return 0
	}
	head = binary.BigEndian.AppendUint64(append(head, 1), uint64(len(text)))
	_, _ = w.Write(head)
	_, _ = io.WriteString(w, text)
	return int64(len(text))
}

// readWorkspaceRows calls visit for every row, as a map that is valid until visit returns.
func readWorkspaceRows(query *gorm.DB, visit func(row map[string]any) error) error {
	rows, err := query.Rows()
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	names, err := rows.Columns()
	if err != nil {
		return err
	}
	values, targets := make([]any, len(names)), make([]any, len(names))
	for index := range values {
		targets[index] = &values[index]
	}
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return err
		}
		row := make(map[string]any, len(names))
		for index, name := range names {
			row[name] = values[index]
		}
		if err := visit(row); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (t workspaceTable) ordered(query *gorm.DB) *gorm.DB {
	query = query.Order(clause.OrderByColumn{Column: workspaceColumn(t.by)})
	if t.order != "" {
		query = query.Order(clause.OrderByColumn{Column: workspaceColumn(t.order)})
	}
	return query
}

// readWorkspaceItems returns the items of a kind, or only the one with the id, sorted by id. With lock the rows stay as
// they are until the transaction ends. Files are read by the caller. Without an id lists get their entries.
func readWorkspaceItems(ctx context.Context, tx *gorm.DB, userID string, kind *workspaceKind, only string, lock bool) ([]*workspaceItem, error) {
	tx = tx.WithContext(ctx)
	if lock {
		tx = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Session(&gorm.Session{})
	}
	items := map[string]*workspaceItem{}
	at := func(id string) *workspaceItem {
		if kind.whole {
			id = workspaceWhole
		}
		item := items[id]
		if item == nil {
			item = &workspaceItem{kind: kind, id: id, rows: map[string][]string{}, counts: map[string]int64{}, content: sha256.New()}
			items[id] = item
		}
		return item
	}
	var rules []*workspaceItem
	for index, name := range kind.tables {
		table := workspaceTables[name]
		if table.derived {
			continue
		}
		query := table.ordered(workspaceOwned(tx, name, userID))
		if table.columns != "" {
			query = query.Select(table.columns)
		}
		if only != "" && !kind.whole {
			query = query.Where(clause.Eq{Column: workspaceColumn(table.by), Value: only})
		}
		if name == "asset" {
			// The terminal of the server itself, which every account has. It holds nothing of the user.
			query = query.Where("builtin = ? AND id <> ?", false, store.BuiltinLocalAssetID)
		}
		if err := readWorkspaceRows(query, func(row map[string]any) error {
			by, _ := workspaceText(row[table.by])
			item := at(by)
			item.counts[name]++
			if keys := item.rows[name]; len(keys) == 0 || keys[len(keys)-1] != by {
				item.rows[name] = append(keys, by)
			}
			if name == "forward_rule" {
				rules = append(rules, workspaceRowEntry(kind, by, row))
			}
			_, _ = io.WriteString(item.content, "row\x00"+name+"\x00")
			for _, column := range slices.Sorted(maps.Keys(row)) {
				size := hashWorkspaceField(item.content, column, row[column])
				if column == "data" && table.columns != "" {
					size, _ = asInt64(row[column])
				}
				item.bytes += size
			}
			if index == 0 {
				item.records++
				if table.name != "" && !kind.whole {
					item.name, _ = workspaceText(row[table.name])
				}
			}
			if changed, ok := asInt64(row[table.time]); ok && table.time != "" {
				item.updated = max(item.updated, changed)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	values := map[string]string{}
	if len(kind.settings) > 0 {
		settings, err := readWorkspaceSettings(tx, userID)
		if err != nil {
			return nil, err
		}
		for _, setting := range settings {
			if matchWorkspaceSetting(setting.Key, userID) != kind || only != "" && !kind.whole && setting.Key != only {
				continue
			}
			values[setting.Key] = setting.Value
			item := at(setting.Key)
			item.settings = append(item.settings, setting.Key)
			if kind.fate == E2EEWorkspaceLost {
				item.records++
			}
			_, _ = io.WriteString(item.content, "setting\x00")
			hashWorkspaceField(item.content, "key", setting.Key)
			item.bytes += hashWorkspaceField(item.content, "value", setting.Value)
			hashWorkspaceField(item.content, "updated_at", setting.UpdatedAt)
			item.updated = max(item.updated, setting.UpdatedAt)
			if !kind.whole {
				item.name = strings.TrimRight(strings.ReplaceAll(strings.ReplaceAll(setting.Key, userID, ""), "..", "."), ".")
			}
		}
	}
	result := slices.SortedFunc(maps.Values(items), func(a, b *workspaceItem) int { return strings.Compare(a.id, b.id) })
	for _, item := range result {
		item.hash, item.content = item.content.Sum(nil), nil
		item.records = max(item.records, 1)
		if only == "" && len(kind.settings) > 0 && kind.fate == E2EEWorkspaceTransfer {
			splitWorkspaceList(item, userID, rules, values)
		}
	}
	return result, nil
}

// workspaceRowEntry is the entry of a list that is a row of its own.
func workspaceRowEntry(kind *workspaceKind, id string, row map[string]any) *workspaceItem {
	entry, content := &workspaceItem{kind: kind, id: id, records: 1}, sha256.New()
	for _, column := range slices.Sorted(maps.Keys(row)) {
		entry.bytes += hashWorkspaceField(content, column, row[column])
	}
	entry.hash = content.Sum(nil)
	entry.name, _ = workspaceText(row["name"])
	entry.updated, _ = asInt64(row["updated_at"])
	return entry
}

func asInt64(value any) (int64, bool) {
	text, null := workspaceText(value)
	var number int64
	if null {
		return 0, false
	}
	_, err := fmt.Sscan(text, &number)
	return number, err == nil
}

// readWorkspaceSettings returns every setting that names the account.
func readWorkspaceSettings(tx *gorm.DB, userID string) ([]store.Setting, error) {
	var rows []store.Setting
	key := workspaceColumn("key")
	if err := tx.Where(clause.Like{Column: key, Value: "%" + userID + "%"}).Order(clause.OrderByColumn{Column: key}).Find(&rows).Error; err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, func(row store.Setting) bool { return !workspaceOwns(row.Key, userID) }), nil
}

// workspaceUnknown counts what names the account and has no line in workspaceKinds.
func workspaceUnknown(ctx context.Context, tx *gorm.DB, userID string) (map[string]int64, error) {
	tx = tx.WithContext(ctx)
	unknown := map[string]int64{}
	settings, err := readWorkspaceSettings(tx, userID)
	if err != nil {
		return nil, err
	}
	for _, setting := range settings {
		if matchWorkspaceSetting(setting.Key, userID) == nil {
			unknown["setting "+strings.ReplaceAll(setting.Key, userID, "<id>")]++
		}
	}
	known := map[string]bool{"setting": true}
	for _, table := range workspaceServerTables {
		known[table] = true
	}
	for _, kind := range workspaceKinds {
		for _, table := range kind.tables {
			known[table] = true
		}
	}
	tables, err := tx.Migrator().GetTables()
	if err != nil {
		return nil, err
	}
	for _, table := range tables {
		if known[table] {
			continue
		}
		for _, column := range []string{"owner_id", "user_id", "subject"} {
			if !tx.Migrator().HasColumn(table, column) {
				continue
			}
			var count int64
			if err := tx.Table(table).Where(clause.Eq{Column: workspaceColumn(column), Value: userID}).Count(&count).Error; err != nil {
				return nil, err
			}
			if count > 0 {
				unknown["table "+table] = max(unknown["table "+table], count)
			}
		}
	}
	return unknown, nil
}

// deleteWorkspaceRows deletes exactly the rows an item was read with, under the lock of that read. It names every table
// itself and leaves nothing to a cascade; errWorkspaceHeld says that other rows still depend on the item, or that a row
// was added since the read. The caller rolls back then.
func deleteWorkspaceRows(ctx context.Context, tx *gorm.DB, userID string, item *workspaceItem) error {
	tx = tx.WithContext(ctx)
	if err := keepRestriction(ctx, tx, userID, item); err != nil {
		return err
	}
	for _, name := range slices.Backward(item.kind.tables) {
		table := workspaceTables[name]
		keys, deleted := item.rows[name], int64(0)
		if table.derived {
			keys = []string{item.id}
		}
		for chunk := range slices.Chunk(keys, 500) {
			in := make([]any, len(chunk))
			for index, key := range chunk {
				in[index] = key
			}
			for _, held := range table.held {
				var count int64
				if err := tx.Table(held.table).Where(clause.IN{Column: workspaceColumn(held.column), Values: in}).Limit(1).Count(&count).Error; err != nil {
					return err
				}
				if count > 0 {
					return errWorkspaceHeld
				}
			}
			result := workspaceOwned(tx, name, userID).Where(clause.IN{Column: workspaceColumn(table.by), Values: in}).Delete(nil)
			if result.Error != nil {
				return result.Error
			}
			deleted += result.RowsAffected
		}
		if !table.derived && deleted != item.counts[name] {
			return errWorkspaceHeld
		}
	}
	for _, key := range item.settings {
		if matchWorkspaceSetting(key, userID) != item.kind {
			return errWorkspaceHeld
		}
		if err := tx.Where(clause.Eq{Column: workspaceColumn("key"), Value: key}).Delete(&store.Setting{}).Error; err != nil {
			return err
		}
	}
	return nil
}
