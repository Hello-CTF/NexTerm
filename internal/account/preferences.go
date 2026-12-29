package account

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/mergeset"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/terminal/highlight"
)

// PreferenceStore is the minimal read/write subset of the setting table, injected by the wiring layer as *store.Store.
type PreferenceStore interface {
	SettingSetManyDelete(ctx context.Context, values map[string]string, deleteKeys ...string) error
	SettingListPrefix(ctx context.Context, prefix string) (map[string]string, error)
}

type preferenceTombstoneRecorder interface {
	SyncTombstoneRecord(ctx context.Context, id, kind string, deletedAt int64) error
	PreferencesSyncOptIn(ctx context.Context, userID string) (bool, error)
	SettingUpdatedAt(ctx context.Context, key string) (int64, bool, error)
}

// Preferences are stored in the setting table as namespaced keys: global defaults are writable only by the super admin, user overrides only by their owner.
const (
	preferenceDefaultPrefix = "prefs.default."
	preferenceUserPrefix    = "prefs.user."
)

func preferenceUserKeyPrefix(userID string) string {
	return preferenceUserPrefix + userID + "."
}

func PreferenceUserKeyPrefix(userID string) string {
	return preferenceUserKeyPrefix(userID)
}

func PreferenceObjectID(key string) string {
	return "preference:" + key
}

func NormalizePreferenceValue(key string, raw json.RawMessage) (string, error) {
	return validatePreferenceValue(key, raw)
}

// PreferenceKeySynced reports whether a value of the key travels between the devices of its account.
func PreferenceKeySynced(key string) bool {
	spec, ok := preferenceSpecs[key]
	return ok && !spec.deviceOnly
}

type preferenceKind int

const (
	preferenceKindHalfRange preferenceKind = iota
	preferenceKindIntRange
	preferenceKindEnumString
	preferenceKindBool
	preferenceKindBinding
	preferenceKindKeyBar
	preferenceKindQuickCommands
	preferenceKindKeywordHighlights
	preferenceKindSchemeID
	preferenceKindCustomSchemes
	preferenceKindLayoutTemplates
	preferenceKindSessionIDs
	// preferenceKindMerged is a list that devices merge entry by entry (internal/mergeset) instead of replacing it.
	preferenceKindMerged
)

type preferenceSpec struct {
	kind    preferenceKind
	min     int64
	max     int64
	strings []string
	// deviceOnly keeps a key that once synced readable, so each device can take over its last value, and out of sync.
	deviceOnly bool
	// item checks one entry of a merged list.
	item func(id string, value json.RawMessage) (json.RawMessage, bool)
	// maxBytes raises the size limit of a merged list; zero is mergeset.MaxBytes.
	maxBytes int
	// elsewhere marks a merged list kept outside the setting rows; only sync reads and writes it under this key.
	elsewhere bool
}

// preferenceSpecs is the whitelist of all readable/writable preference keys; DEK, password, credential, and arbitrary keys are never included.
// Values stored under keys that are no longer declared are ignored on read and never synced.
var preferenceSpecs = map[string]preferenceSpec{
	// The AI step limit bounds how many model calls one answer may make; it keeps the range the run settings accept.
	"ai.maxTurns":       {kind: preferenceKindIntRange, min: 1, max: 999},
	"ai.recordEvidence": {kind: preferenceKindBool},
	// Which attention states pop a system notification. Whether this device shows system notifications at all stays
	// on the device (src/features/inbox/notificationPrefs.ts).
	"notifications.needsMe":             {kind: preferenceKindBool},
	"notifications.finished":            {kind: preferenceKindBool},
	"notifications.ai":                  {kind: preferenceKindBool},
	"notifications.deviceAlerts":        {kind: preferenceKindBool},
	"appearance.uiFontPreset":           {kind: preferenceKindHalfRange, min: 8, max: 32},
	"appearance.terminalFontSize":       {kind: preferenceKindIntRange, min: 8, max: 32},
	"appearance.mobileTerminalFontSize": {kind: preferenceKindIntRange, min: 8, max: 32},
	"appearance.terminalFontFamily":     {kind: preferenceKindEnumString, strings: []string{"cascadia", "system", "jetbrains-mono", "fira-code", "source-code-pro", "menlo", "consolas"}},
	"appearance.terminalTheme":          {kind: preferenceKindEnumString, strings: []string{"dark", "light", "interface"}},
	"appearance.terminalContrast":       {kind: preferenceKindEnumString, strings: []string{"standard", "high", "maximum"}},
	"appearance.themeMode":              {kind: preferenceKindEnumString, strings: []string{"system", "light", "dark"}},
	"appearance.terminalSchemeDark":     {kind: preferenceKindSchemeID},
	"appearance.terminalSchemeLight":    {kind: preferenceKindSchemeID},
	"appearance.terminalCustomSchemes":  {kind: preferenceKindCustomSchemes},
	"appearance.accent":                 {kind: preferenceKindEnumString, strings: []string{"indigo", "blue", "teal", "green", "violet"}},
	"input.selectionAutoCopy":           {kind: preferenceKindBool},
	"terminal.closeAction":              {kind: preferenceKindEnumString, strings: []string{"ask", "kill", "detach", "detach-disconnect"}},
	"terminal.defaultMode":              {kind: preferenceKindEnumString, strings: []string{"durable", "regular"}},
	// GPU acceleration depends on the hardware, so each device keeps its own choice.
	"terminal.gpuAcceleration":        {kind: preferenceKindEnumString, strings: []string{"auto", "on", "off"}, deviceOnly: true},
	"terminal.linkActivation":         {kind: preferenceKindEnumString, strings: []string{"modifier", "click"}},
	"terminal.linkOpenMode":           {kind: preferenceKindEnumString, strings: []string{"system", "app", "ask"}},
	"terminal.portDiscovery":          {kind: preferenceKindEnumString, strings: []string{"off", "on"}},
	"terminal.hostMonitor":            {kind: preferenceKindEnumString, strings: []string{"off", "on"}},
	"terminal.confirmMultilinePaste":  {kind: preferenceKindEnumString, strings: []string{"unbracketed", "always", "never"}},
	"terminal.durableHistoryMiB":      {kind: preferenceKindIntRange, min: 1, max: 1024},
	"terminal.keyBar":                 {kind: preferenceKindKeyBar},
	"terminal.quickCommands":          {kind: preferenceKindQuickCommands},
	"terminal.keywordHighlights":      {kind: preferenceKindKeywordHighlights},
	"terminal.mutedSessions":          {kind: preferenceKindSessionIDs},
	"terminal.mutedSessionSet":        {kind: preferenceKindMerged, item: normalizeMutedSessionItem},
	ProductionEnvironmentsKey:         {kind: preferenceKindMerged, item: guard.NormalizeProductionItem, elsewhere: true},
	ForwardRulesKey:                   {kind: preferenceKindMerged, item: normalizeForwardRuleItem, maxBytes: ForwardRulesMaxBytes, elsewhere: true},
	"explorer.connectTemplates":       {kind: preferenceKindMerged, item: normalizeConnectTemplateItem},
	"explorer.hiddenAssets":           {kind: preferenceKindMerged, item: normalizeHiddenAssetItem},
	"workspace.layoutTemplates":       {kind: preferenceKindLayoutTemplates},
	"keybinding.commandPalette":       {kind: preferenceKindBinding},
	"keybinding.quickConnect":         {kind: preferenceKindBinding},
	"keybinding.newTerminal":          {kind: preferenceKindBinding},
	"keybinding.nextWorkspace":        {kind: preferenceKindBinding},
	"keybinding.previousWorkspace":    {kind: preferenceKindBinding},
	"keybinding.nextTab":              {kind: preferenceKindBinding},
	"keybinding.previousTab":          {kind: preferenceKindBinding},
	"keybinding.focusPaneLeft":        {kind: preferenceKindBinding},
	"keybinding.focusPaneRight":       {kind: preferenceKindBinding},
	"keybinding.focusPaneUp":          {kind: preferenceKindBinding},
	"keybinding.focusPaneDown":        {kind: preferenceKindBinding},
	"keybinding.toggleSidebar":        {kind: preferenceKindBinding},
	"keybinding.toggleAiSidebar":      {kind: preferenceKindBinding},
	"keybinding.closeTab":             {kind: preferenceKindBinding},
	"keybinding.splitRight":           {kind: preferenceKindBinding},
	"keybinding.splitDown":            {kind: preferenceKindBinding},
	"keybinding.closePane":            {kind: preferenceKindBinding},
	"keybinding.switchTab":            {kind: preferenceKindBinding},
	"keybinding.restoreClosedTab":     {kind: preferenceKindBinding},
	"keybinding.terminalSearch":       {kind: preferenceKindBinding},
	"keybinding.terminalQuickSelect":  {kind: preferenceKindBinding},
	"keybinding.terminalLinks":        {kind: preferenceKindBinding},
	"keybinding.sessionSidebar":       {kind: preferenceKindBinding},
	"keybinding.reclaimTakeover":      {kind: preferenceKindBinding},
	"keybinding.lockVault":            {kind: preferenceKindBinding},
	"keybinding.lockApp":              {kind: preferenceKindBinding},
	"keybinding.openSettings":         {kind: preferenceKindBinding},
	"keybinding.focusAiInput":         {kind: preferenceKindBinding},
	"keybinding.voiceInput":           {kind: preferenceKindBinding},
	"keybinding.terminalFontIncrease": {kind: preferenceKindBinding},
	"keybinding.terminalFontDecrease": {kind: preferenceKindBinding},
	"keybinding.terminalFontReset":    {kind: preferenceKindBinding},
	"keybinding.toggleZoomPane":       {kind: preferenceKindBinding},
	"keybinding.equalizeSplits":       {kind: preferenceKindBinding},
	"keybinding.showShortcuts":        {kind: preferenceKindBinding},
	"keybinding.terminalCopyMode":     {kind: preferenceKindBinding},
	"keybinding.previousPrompt":       {kind: preferenceKindBinding},
	"keybinding.nextPrompt":           {kind: preferenceKindBinding},
	"keybinding.copyLastOutput":       {kind: preferenceKindBinding},
	"keybinding.generateCommand":      {kind: preferenceKindBinding},
	"keybinding.askAiSelection":       {kind: preferenceKindBinding},
}

// PreferenceKeys returns a copy of the whitelist keys, for the HTTP layer and tests to enumerate declared preferences.
func PreferenceKeys() []string {
	keys := make([]string, 0, len(preferenceSpecs))
	for key := range preferenceSpecs {
		keys = append(keys, key)
	}
	return keys
}

// MergedPreferenceKeys returns the sorted keys whose values merge entry by entry.
func MergedPreferenceKeys() []string {
	keys := slices.DeleteFunc(PreferenceKeys(), func(key string) bool { return !PreferenceKeyMerged(key) })
	slices.Sort(keys)
	return keys
}

// SyncedPreferenceKeys returns the sorted keys that travel between the devices of an account.
func SyncedPreferenceKeys() []string {
	keys := slices.DeleteFunc(PreferenceKeys(), func(key string) bool { return !PreferenceKeySynced(key) })
	slices.Sort(keys)
	return keys
}

var preferenceNamedKeys = map[string]bool{
	"Enter": true, "Escape": true, "Tab": true, "Space": true, "Backspace": true,
	"Delete": true, "Home": true, "End": true, "PageUp": true, "PageDown": true,
	"ArrowUp": true, "ArrowDown": true, "ArrowLeft": true, "ArrowRight": true,
}

var preferenceBindingModifiers = map[string]bool{
	"Mod": true, "Primary": true, "Ctrl": true, "Meta": true, "Shift": true, "Alt": true,
}

// normalizePreferenceBinding validates a key binding string: modifiers are deduplicated, at most one of Mod/Primary/Ctrl/Meta,
// the bare key is limited to named keys and F keys, and the output uses the canonical order (Mod,Primary,Ctrl,Meta,Shift,Alt+key).
func normalizePreferenceBinding(input string) (string, bool) {
	if input == "" {
		return "", false
	}
	parts := strings.Split(input, "+")
	key, ok := normalizePreferenceKey(parts[len(parts)-1])
	if !ok {
		return "", false
	}
	seen := map[string]bool{}
	var order []string
	for _, part := range parts[:len(parts)-1] {
		if !preferenceBindingModifiers[part] || seen[part] {
			return "", false
		}
		seen[part] = true
		order = append(order, part)
	}
	modLikes := 0
	for _, part := range []string{"Mod", "Primary", "Ctrl", "Meta"} {
		if seen[part] {
			modLikes++
		}
	}
	if modLikes > 1 {
		return "", false
	}
	if modLikes == 0 && !seen["Shift"] && !seen["Alt"] && !preferenceNamedKeys[key] && !isPreferenceFKey(key) {
		return "", false
	}
	canonical := make([]string, 0, len(order)+1)
	for _, part := range []string{"Mod", "Primary", "Ctrl", "Meta", "Shift", "Alt"} {
		if seen[part] {
			canonical = append(canonical, part)
		}
	}
	return strings.Join(append(canonical, key), "+"), true
}

func normalizePreferenceKey(raw string) (string, bool) {
	if raw == "1-9" || preferenceNamedKeys[raw] || isPreferenceFKey(raw) {
		return raw, true
	}
	if len(raw) == 1 && raw[0] >= 0x21 && raw[0] <= 0x7e && raw != "+" {
		return strings.ToLower(raw), true
	}
	return "", false
}

func isPreferenceFKey(raw string) bool {
	if len(raw) < 2 || len(raw) > 3 || raw[0] != 'F' {
		return false
	}
	number, err := strconv.Atoi(raw[1:])
	if err != nil || number < 1 || number > 24 {
		return false
	}
	return len(raw) == 2 || raw[1] != '0'
}

// validatePreferenceValue validates and normalizes a single value, returning JSON text ready for storage.
func validatePreferenceValue(key string, raw json.RawMessage) (string, error) {
	spec, ok := preferenceSpecs[key]
	if !ok {
		return "", ipc.BadParam(msg.Errorf("Undeclared preference key %q", key))
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if spec.kind == preferenceKindBinding {
			return "null", nil
		}
		return "", invalidPreferenceValue(key)
	}
	switch spec.kind {
	case preferenceKindHalfRange:
		var value float64
		if err := json.Unmarshal(raw, &value); err != nil || value < float64(spec.min) || value > float64(spec.max) || value*2 != float64(int64(value*2)) {
			return "", invalidPreferenceValue(key)
		}
		return strconv.FormatFloat(value, 'f', -1, 64), nil
	case preferenceKindIntRange:
		var value int64
		if err := json.Unmarshal(raw, &value); err != nil || value < spec.min || value > spec.max {
			return "", invalidPreferenceValue(key)
		}
		return strconv.FormatInt(value, 10), nil
	case preferenceKindEnumString:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", invalidPreferenceValue(key)
		}
		for _, allowed := range spec.strings {
			if value == allowed {
				return strconv.Quote(value), nil
			}
		}
	case preferenceKindBool:
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", invalidPreferenceValue(key)
		}
		return strconv.FormatBool(value), nil
	case preferenceKindBinding:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", invalidPreferenceValue(key)
		}
		normalized, ok := normalizePreferenceBinding(value)
		if !ok {
			return "", invalidPreferenceValue(key)
		}
		return strconv.Quote(normalized), nil
	case preferenceKindKeyBar:
		if canonical, ok := normalizeKeyBar(raw); ok {
			return canonical, nil
		}
	case preferenceKindQuickCommands:
		if canonical, ok := normalizeQuickCommands(raw); ok {
			return canonical, nil
		}
	case preferenceKindKeywordHighlights:
		canonical, err := highlight.Normalize(raw)
		if err != nil {
			return "", ipc.BadParam(msg.Errorf("Invalid value for preference %q: %w", key, err))
		}
		return canonical, nil
	case preferenceKindSchemeID:
		var value string
		if err := json.Unmarshal(raw, &value); err == nil && terminalSchemeIDPattern.MatchString(value) {
			return strconv.Quote(value), nil
		}
	case preferenceKindCustomSchemes:
		if canonical, ok := normalizeTerminalCustomSchemes(raw); ok {
			return canonical, nil
		}
	case preferenceKindLayoutTemplates:
		if canonical, ok := normalizeLayoutTemplates(raw); ok {
			return canonical, nil
		}
	case preferenceKindMerged:
		if set, ok := mergeset.Parse(raw, spec.maxBytes, spec.item); ok && set.Fits() {
			return set.JSON(), nil
		}
	case preferenceKindSessionIDs:
		if canonical, ok := normalizeSessionIDs(raw); ok {
			return canonical, nil
		}
	}
	return "", invalidPreferenceValue(key)
}

// Limits of the terminal key bar and quick command preferences. The quick command list as a whole stays well
// below the 64 KiB account request body, so a full list can always be saved in one request.
const (
	maxKeyBarKeys            = 64
	maxQuickCommands         = 50
	maxQuickCommandLabel     = 32
	maxQuickCommandTextBytes = 4 << 10
	maxQuickCommandsBytes    = 48 << 10
)

var keyBarIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// normalizeKeyBar validates the ordered key ids of the terminal key bar. Ids are not checked against the client
// catalog, so a layout saved by a newer client survives on an older one, which skips ids it does not know.
func normalizeKeyBar(raw json.RawMessage) (string, bool) {
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil || ids == nil || len(ids) > maxKeyBarKeys {
		return "", false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !keyBarIDPattern.MatchString(id) || seen[id] {
			return "", false
		}
		seen[id] = true
	}
	out, err := json.Marshal(ids)
	if err != nil {
		return "", false
	}
	return string(out), true
}

type quickCommand struct {
	Label       string `json:"label"`
	Text        string `json:"text"`
	AppendEnter bool   `json:"appendEnter"`
}

// normalizeQuickCommands validates user-defined terminal quick commands: a label of at most 32 characters without
// control characters, a non-empty text of at most 4 KiB without NUL (newlines and escape sequences are allowed),
// and whether Enter follows the text.
func normalizeQuickCommands(raw json.RawMessage) (string, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var commands []quickCommand
	if err := decoder.Decode(&commands); err != nil || decoder.More() || commands == nil || len(commands) > maxQuickCommands {
		return "", false
	}
	for _, command := range commands {
		if !validQuickCommandLabel(command.Label) || !validQuickCommandText(command.Text) {
			return "", false
		}
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(commands); err != nil {
		return "", false
	}
	canonical := strings.TrimSuffix(out.String(), "\n")
	if len(canonical) > maxQuickCommandsBytes {
		return "", false
	}
	return canonical, true
}

// maxMutedSessions bounds terminal.mutedSessions; the client drops the oldest entries to stay within it.
const maxMutedSessions = 200

// normalizeSessionIDs accepts a list of terminal tab ids and drops repeats, keeping the first occurrence so the client's
// oldest-first order survives. A temporary terminal's id is 32 lowercase hex characters; a durable terminal's id is the
// 26-character form of ids.New, the id that names it on every device.
func normalizeSessionIDs(raw json.RawMessage) (string, bool) {
	var sessionIDs []string
	if err := json.Unmarshal(raw, &sessionIDs); err != nil || sessionIDs == nil || len(sessionIDs) > maxMutedSessions {
		return "", false
	}
	seen := make(map[string]bool, len(sessionIDs))
	out := make([]string, 0, len(sessionIDs))
	for _, id := range sessionIDs {
		if !ids.ValidTerminal(id) {
			return "", false
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return "", false
	}
	return string(encoded), true
}

func validQuickCommandLabel(label string) bool {
	if strings.TrimSpace(label) == "" || !utf8.ValidString(label) || utf8.RuneCountInString(label) > maxQuickCommandLabel {
		return false
	}
	for _, r := range label {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validQuickCommandText(text string) bool {
	return text != "" && len(text) <= maxQuickCommandTextBytes && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

// Limits of the imported terminal color schemes, mirrored by src/features/terminal/terminalSchemes.ts. A full
// list stays far below the 64 KiB account request body.
const (
	maxTerminalCustomSchemes      = 20
	maxTerminalSchemeName         = 48
	maxTerminalCustomSchemesBytes = 16 << 10
)

// Scheme ids are not checked against the client catalog, so a scheme bundled by a newer client survives on an
// older one, which shows its default scheme until the id is known.
var (
	terminalSchemeIDPattern       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	terminalCustomSchemeIDPattern = regexp.MustCompile(`^custom-[a-z0-9]{1,24}$`)
	terminalSchemeColorPattern    = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
)

type terminalCustomScheme struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Background string   `json:"background"`
	Foreground string   `json:"foreground"`
	Cursor     string   `json:"cursor,omitempty"`
	Selection  string   `json:"selection,omitempty"`
	ANSI       []string `json:"ansi"`
}

// normalizeTerminalCustomSchemes validates imported terminal color schemes: at most 20 schemes with unique
// custom-* ids, a name of at most 48 characters without control characters, #rrggbb background, foreground and
// 16 ANSI colors, and optional cursor and selection colors. Colors are stored in lower case. Fields this server
// does not know are dropped instead of rejected, so a list saved by a newer client still syncs.
func normalizeTerminalCustomSchemes(raw json.RawMessage) (string, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var schemes []terminalCustomScheme
	if err := decoder.Decode(&schemes); err != nil || decoder.More() || schemes == nil || len(schemes) > maxTerminalCustomSchemes {
		return "", false
	}
	seen := make(map[string]bool, len(schemes))
	for i := range schemes {
		scheme := &schemes[i]
		if !terminalCustomSchemeIDPattern.MatchString(scheme.ID) || seen[scheme.ID] || !validTerminalSchemeName(scheme.Name) || len(scheme.ANSI) != 16 {
			return "", false
		}
		seen[scheme.ID] = true
		colors := []*string{&scheme.Background, &scheme.Foreground}
		for j := range scheme.ANSI {
			colors = append(colors, &scheme.ANSI[j])
		}
		for _, color := range colors {
			if !terminalSchemeColorPattern.MatchString(*color) {
				return "", false
			}
			*color = strings.ToLower(*color)
		}
		for _, color := range []*string{&scheme.Cursor, &scheme.Selection} {
			if *color == "" {
				continue
			}
			if !terminalSchemeColorPattern.MatchString(*color) {
				return "", false
			}
			*color = strings.ToLower(*color)
		}
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(schemes); err != nil {
		return "", false
	}
	canonical := strings.TrimSuffix(out.String(), "\n")
	if len(canonical) > maxTerminalCustomSchemesBytes {
		return "", false
	}
	return canonical, true
}

func validTerminalSchemeName(name string) bool {
	if strings.TrimSpace(name) == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxTerminalSchemeName {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func invalidPreferenceValue(key string) error {
	return ipc.BadParam(msg.Errorf("The value of preference %q is invalid", key))
}

// preferenceUpdate translates set/clear into one atomic write of namespaced keys.
func preferenceUpdate(prefix string, set map[string]json.RawMessage, clear []string) (map[string]string, []string, error) {
	values := map[string]string{}
	for key, raw := range set {
		canonical, err := validatePreferenceValue(key, raw)
		if err != nil {
			return nil, nil, err
		}
		if preferenceSpecs[key].elsewhere {
			return nil, nil, ipc.BadParam(msg.Errorf("Undeclared preference key %q", key))
		}
		values[prefix+key] = canonical
	}
	deleteKeys := make([]string, 0, len(clear))
	for _, key := range clear {
		if spec, ok := preferenceSpecs[key]; !ok || spec.kind == preferenceKindMerged {
			return nil, nil, ipc.BadParam(msg.Errorf("Undeclared preference key %q", key))
		}
		deleteKeys = append(deleteKeys, prefix+key)
	}
	return values, deleteKeys, nil
}

type Preferences struct {
	store PreferenceStore
}

func NewPreferences(store PreferenceStore) *Preferences {
	return &Preferences{store: store}
}

// preferenceList lists the declared key/value pairs set under a namespace; values are the stored JSON text. A value
// stored under a key that is no longer declared is left in place and ignored.
func (p *Preferences) preferenceList(ctx context.Context, prefix string) (map[string]json.RawMessage, error) {
	stored, err := p.store.SettingListPrefix(ctx, prefix)
	if err != nil {
		return nil, err
	}
	values := make(map[string]json.RawMessage, len(stored))
	for key, value := range stored {
		key = strings.TrimPrefix(key, prefix)
		if spec, declared := preferenceSpecs[key]; !declared || spec.elsewhere {
			continue
		}
		values[key] = json.RawMessage(value)
	}
	return values, nil
}

func (p *Preferences) preferenceUpdate(ctx context.Context, prefix string, set map[string]json.RawMessage, clear []string) (map[string]json.RawMessage, error) {
	values, deleteKeys, err := preferenceUpdate(prefix, set, clear)
	if err != nil {
		return nil, err
	}
	if err := p.store.SettingSetManyDelete(ctx, values, deleteKeys...); err != nil {
		return nil, err
	}
	return p.preferenceList(ctx, prefix)
}

func (p *Preferences) Defaults(ctx context.Context) (map[string]json.RawMessage, error) {
	return p.preferenceList(ctx, preferenceDefaultPrefix)
}

func (p *Preferences) UpdateDefaults(ctx context.Context, set map[string]json.RawMessage, clear []string) (map[string]json.RawMessage, error) {
	return p.preferenceUpdate(ctx, preferenceDefaultPrefix, set, clear)
}

func (p *Preferences) UserOverrides(ctx context.Context, userID string) (map[string]json.RawMessage, error) {
	return p.preferenceList(ctx, preferenceUserKeyPrefix(userID))
}

func (p *Preferences) UpdateUserOverrides(ctx context.Context, userID string, set map[string]json.RawMessage, clear []string) (map[string]json.RawMessage, error) {
	replaced := make(map[string]json.RawMessage, len(set))
	for key, raw := range set {
		if !PreferenceKeyMerged(key) || preferenceSpecs[key].elsewhere {
			replaced[key] = raw
			continue
		}
		if err := p.mergeOwnEdit(ctx, userID, key, raw); err != nil {
			return nil, err
		}
	}
	recorder, ok := p.store.(preferenceTombstoneRecorder)
	cleared := map[string]int64{}
	if ok {
		for _, key := range clear {
			at, _, err := recorder.SettingUpdatedAt(ctx, preferenceUserKeyPrefix(userID)+key)
			if err != nil {
				return nil, err
			}
			cleared[key] = at
		}
	}
	updated, err := p.preferenceUpdate(ctx, preferenceUserKeyPrefix(userID), replaced, clear)
	if err != nil {
		return nil, err
	}
	if !ok {
		return updated, nil
	}
	enabled, err := recorder.PreferencesSyncOptIn(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return updated, nil
	}
	for _, key := range clear {
		if !PreferenceKeySynced(key) {
			continue
		}
		if err := recorder.SyncTombstoneRecord(ctx, PreferenceObjectID(key), "preference", max(ids.NowMS(), cleared[key]+1)); err != nil {
			return nil, err
		}
	}
	return updated, nil
}

type preferenceDatedInserter interface {
	SettingInsertAt(ctx context.Context, key, value string, updatedAt int64) (bool, error)
}

// ImportUserOverride stores a value carried over from before the preference synced, dated updatedAt (when the
// device value was last saved) so any choice made later on any device wins over it in sync. It stores nothing
// when the account already has a value for the key, and reports whether it stored the value.
func (p *Preferences) ImportUserOverride(ctx context.Context, userID, key string, raw json.RawMessage, updatedAt int64) (bool, error) {
	canonical, err := validatePreferenceValue(key, raw)
	if err != nil {
		return false, err
	}
	inserter, ok := p.store.(preferenceDatedInserter)
	if !ok {
		return false, ipc.NewError(ipc.CodeUnsupported, msg.T("Settings storage is not configured"))
	}
	return inserter.SettingInsertAt(ctx, preferenceUserKeyPrefix(userID)+key, canonical, updatedAt)
}

// MergePreferences merges effective values with "override wins over default"; an explicit null (unbind) is also a valid override.
func MergePreferences(defaults, overrides map[string]json.RawMessage) map[string]json.RawMessage {
	merged := make(map[string]json.RawMessage, len(defaults)+len(overrides))
	for key, value := range defaults {
		merged[key] = value
	}
	for key, value := range overrides {
		merged[key] = value
	}
	return merged
}
