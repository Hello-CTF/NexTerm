// Package highlight validates the terminal keyword highlight settings stored
// in the account preference terminal.keywordHighlights. The frontend renders
// the highlights; this package only bounds what may be stored and synced.
//
// Patterns are RE2. The frontend matches them with an RE2 engine too, so
// matching runs in time linear in the text; the program size caps shared with
// state rules bound the work per character.
package highlight

import (
	"bytes"
	"encoding/json"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/terminal/staterule"
)

// Limits of the keyword highlight settings. The whole value stays below the
// 64 KiB account request body.
const (
	MaxRules        = 50
	MaxPatternBytes = 256
	MaxAssets       = 32
	MaxPresets      = 32
	MaxValueBytes   = 48 << 10
)

// Colors is the palette a rule may use; the frontend maps each name to a
// color that reads on light and dark terminal themes.
var Colors = []string{"red", "orange", "yellow", "green", "cyan", "blue", "magenta", "gray"}

var (
	ruleIDPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	presetIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
)

// Rule is one user-defined highlight rule. Rules are applied in order; an
// earlier rule wins where matches overlap.
type Rule struct {
	ID            string `json:"id"`
	Pattern       string `json:"pattern"`
	Regex         bool   `json:"regex"`
	CaseSensitive bool   `json:"caseSensitive"`
	WholeWord     bool   `json:"wholeWord"`
	// Foreground and Background are palette names; empty keeps the
	// terminal's own color.
	Foreground string `json:"foreground"`
	Background string `json:"background"`
	Underline  bool   `json:"underline"`
	Enabled    bool   `json:"enabled"`
	// AssetIDs limits the rule to sessions of these assets; empty applies
	// it to every session.
	AssetIDs []string `json:"assetIds,omitempty"`
}

// Settings is the stored value: the enabled built-in presets and the user's
// rules. Preset IDs are not checked against the client's catalog, so a
// preset added by a newer client survives on an older one, which skips it.
type Settings struct {
	Presets []string `json:"presets"`
	Rules   []Rule   `json:"rules"`
}

// Normalize validates a stored or submitted value and returns its canonical
// JSON text. Fields this version does not know are dropped rather than
// refused, so a value written by a newer client can still be saved.
func Normalize(raw []byte) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var settings Settings
	if err := decoder.Decode(&settings); err != nil || decoder.More() {
		return "", msg.New("Keyword highlight settings are malformed")
	}
	if settings.Presets == nil {
		settings.Presets = []string{}
	}
	if settings.Rules == nil {
		settings.Rules = []Rule{}
	}
	if len(settings.Presets) > MaxPresets {
		return "", msg.Errorf("More presets than the limit of %d", MaxPresets)
	}
	seenPresets := make(map[string]bool, len(settings.Presets))
	for _, preset := range settings.Presets {
		if !presetIDPattern.MatchString(preset) || seenPresets[preset] {
			return "", msg.Errorf("Invalid preset %q", preset)
		}
		seenPresets[preset] = true
	}
	if len(settings.Rules) > MaxRules {
		return "", msg.Errorf("More rules than the limit of %d", MaxRules)
	}
	seenRules := make(map[string]bool, len(settings.Rules))
	total := 0
	for i := range settings.Rules {
		rule := &settings.Rules[i]
		if !ruleIDPattern.MatchString(rule.ID) || seenRules[rule.ID] {
			return "", msg.Errorf("Rule %d has an invalid ID", i+1)
		}
		seenRules[rule.ID] = true
		size, err := ProgramSize(*rule)
		if err != nil {
			return "", msg.Errorf("Rule %d: %w", i+1, err)
		}
		total += size
		if err := validateStyle(*rule); err != nil {
			return "", msg.Errorf("Rule %d: %w", i+1, err)
		}
		if len(rule.AssetIDs) > MaxAssets {
			return "", msg.Errorf("Rule %d: more hosts than the limit of %d", i+1, MaxAssets)
		}
		seenAssets := make(map[string]bool, len(rule.AssetIDs))
		for _, id := range rule.AssetIDs {
			if !ids.Valid(id) || seenAssets[id] {
				return "", msg.Errorf("Rule %d: invalid host ID", i+1)
			}
			seenAssets[id] = true
		}
		if len(rule.AssetIDs) == 0 {
			rule.AssetIDs = nil
		}
	}
	if total > staterule.MaxSetProgram {
		return "", msg.Errorf("The rules are too complex: they compile to %d instructions, over the limit of %d", total, staterule.MaxSetProgram)
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(settings); err != nil {
		return "", err
	}
	canonical := strings.TrimSuffix(out.String(), "\n")
	if len(canonical) > MaxValueBytes {
		return "", msg.Errorf("Keyword highlight settings exceed %d KiB", MaxValueBytes>>10)
	}
	return canonical, nil
}

func validateStyle(rule Rule) error {
	if rule.Foreground == "" && rule.Background == "" && !rule.Underline {
		return msg.New("Choose at least one style")
	}
	for _, color := range []string{rule.Foreground, rule.Background} {
		if color != "" && !validColor(color) {
			return msg.Errorf("Invalid color %q", color)
		}
	}
	return nil
}

func validColor(color string) bool {
	for _, allowed := range Colors {
		if color == allowed {
			return true
		}
	}
	return false
}

// EffectivePattern is the RE2 pattern a rule matches: plain text is quoted
// and a case-insensitive rule gets the (?i) flag. Whole-word matching is a
// boundary check around each match and does not change the pattern.
func EffectivePattern(rule Rule) string {
	pattern := rule.Pattern
	if !rule.Regex {
		pattern = regexp.QuoteMeta(pattern)
	}
	if !rule.CaseSensitive {
		pattern = "(?i)" + pattern
	}
	return pattern
}

// ProgramSize validates a rule's pattern and returns its compiled RE2
// program size.
func ProgramSize(rule Rule) (int, error) {
	if strings.TrimSpace(rule.Pattern) == "" {
		return 0, msg.New("The pattern cannot be empty")
	}
	if len(rule.Pattern) > MaxPatternBytes {
		return 0, msg.Errorf("The pattern exceeds %d bytes", MaxPatternBytes)
	}
	if !utf8.ValidString(rule.Pattern) || strings.IndexFunc(rule.Pattern, unicode.IsControl) >= 0 {
		return 0, msg.New("The pattern cannot contain control characters")
	}
	pattern := EffectivePattern(rule)
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return 0, msg.Errorf("Invalid regular expression: %v", err)
	}
	program, err := syntax.Compile(parsed.Simplify())
	if err != nil {
		return 0, msg.Errorf("Invalid regular expression: %v", err)
	}
	if len(program.Inst) > staterule.MaxProgram {
		return 0, msg.Errorf("The regular expression is too complex: it compiles to %d instructions, over the limit of %d", len(program.Inst), staterule.MaxProgram)
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return 0, msg.Errorf("Invalid regular expression: %v", err)
	}
	if re.MatchString("") {
		return 0, msg.New("The pattern cannot match empty text")
	}
	return len(program.Inst), nil
}
