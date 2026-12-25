package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
)

func putListPref(t *testing.T, device *testDevice, userID, key string, value any, at int64) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	normalized, err := account.NormalizePreferenceValue(key, raw)
	if err != nil {
		t.Fatalf("normalize %s: %v", key, err)
	}
	if err := device.engine.settingPut(context.Background(), account.PreferenceUserKeyPrefix(userID)+key, normalized, at); err != nil {
		t.Fatal(err)
	}
}

func getListPref(t *testing.T, device *testDevice, userID, key string) string {
	t.Helper()
	val, found, err := device.db.SettingGet(context.Background(), account.PreferenceUserKeyPrefix(userID)+key)
	if err != nil || !found {
		t.Fatalf("get %s: found=%v err=%v", key, found, err)
	}
	return val
}

func TestQuickCommandsMerge(t *testing.T) {
	cmd := func(label, text string) map[string]any {
		return map[string]any{"label": label, "text": text, "appendEnter": true}
	}

	t.Run("add edit remove and duplicate labels", func(t *testing.T) {
		w := newMergeWorld(t)
		base := []any{cmd("disk", "df -h"), cmd("up", "uptime"), cmd("drop", "rm -i")}
		putListPref(t, w.a, w.userID, quickCommandsKey, base, 100)
		w.sync(w.a, w.b)

		// Device A edits "up", adds a second "disk" (disk#2), removes "drop", and adds "fromA".
		putListPref(t, w.a, w.userID, quickCommandsKey, []any{
			cmd("disk", "df -h"), cmd("up", "w"), cmd("disk", "du -sh"), cmd("fromA", "ls"),
		}, 300)
		// Device B (newer) edits "disk" (first occurrence) and adds "fromB".
		putListPref(t, w.b, w.userID, quickCommandsKey, []any{
			cmd("disk", "df -Th"), cmd("up", "uptime"), cmd("drop", "rm -i"), cmd("fromB", "id"),
		}, 400)

		w.sync(w.a)
		if report := w.sync(w.b); len(report.Warnings) != 0 {
			t.Errorf("unexpected warnings: %v", report.Warnings)
		}
		w.sync(w.a)

		for index, device := range []*testDevice{w.a, w.b} {
			var got []struct {
				Label string `json:"label"`
				Text  string `json:"text"`
			}
			if err := json.Unmarshal([]byte(getListPref(t, device, w.userID, quickCommandsKey)), &got); err != nil {
				t.Fatal(err)
			}
			// Order of newer list (B): disk, up, fromB; then A-only entries: disk#2, fromA. "drop" removed.
			want := []string{"disk=df -Th", "up=w", "fromB=id", "disk=du -sh", "fromA=ls"}
			var actual []string
			for _, item := range got {
				actual = append(actual, item.Label+"="+item.Text)
			}
			if strings.Join(actual, ",") != strings.Join(want, ",") {
				t.Errorf("device %d: got %v, want %v", index, actual, want)
			}
		}
		w.settled(w.a, w.b)
	})

	t.Run("rename on A and edit on B keeps both", func(t *testing.T) {
		for _, aNewer := range []bool{false, true} {
			w := newMergeWorld(t)
			putListPref(t, w.a, w.userID, quickCommandsKey, []any{cmd("up", "uptime")}, 100)
			w.sync(w.a, w.b)

			atA, atB := int64(300), int64(400)
			if aNewer {
				atA, atB = 400, 300
			}
			// A renames "up" -> "load" (removes "up", adds "load").
			putListPref(t, w.a, w.userID, quickCommandsKey, []any{cmd("load", "uptime")}, atA)
			// B edits "up" text -> "w".
			putListPref(t, w.b, w.userID, quickCommandsKey, []any{cmd("up", "w")}, atB)

			w.sync(w.a)
			if report := w.sync(w.b); len(report.Warnings) != 0 {
				t.Errorf("aNewer=%v warnings: %v", aNewer, report.Warnings)
			}
			w.sync(w.a)

			got := getListPref(t, w.a, w.userID, quickCommandsKey)
			if !strings.Contains(got, `"label":"load"`) || !strings.Contains(got, `"text":"w"`) {
				t.Errorf("aNewer=%v: expected both load and edited up, got %s", aNewer, got)
			}
			w.settled(w.a, w.b)
		}
	})

	t.Run("conflicting edit of same entry keeps newer and warns", func(t *testing.T) {
		w := newMergeWorld(t)
		putListPref(t, w.a, w.userID, quickCommandsKey, []any{cmd("up", "uptime")}, 100)
		w.sync(w.a, w.b)
		putListPref(t, w.a, w.userID, quickCommandsKey, []any{cmd("up", "uptime -p")}, 300)
		putListPref(t, w.b, w.userID, quickCommandsKey, []any{cmd("up", "w")}, 400)
		w.sync(w.a)
		report := w.sync(w.b)
		if len(report.Warnings) != 1 || !strings.Contains(report.Warnings[0], "quick commands") {
			t.Errorf("expected conflict warning, got %v", report.Warnings)
		}
		w.sync(w.a)
		if got := getListPref(t, w.a, w.userID, quickCommandsKey); !strings.Contains(got, `"text":"w"`) {
			t.Errorf("expected newer edit, got %s", got)
		}
		w.settled(w.a, w.b)
	})
}

func TestLayoutTemplatesMerge(t *testing.T) {
	tmpl := func(id, name string) map[string]any {
		return map[string]any{"id": id, "name": name, "assetId": "h1", "layout": map[string]any{"type": "leaf"}}
	}

	w := newMergeWorld(t)
	putListPref(t, w.a, w.userID, layoutTemplatesKey, []any{tmpl("t1", "one"), tmpl("t2", "two"), tmpl("t3", "three")}, 100)
	w.sync(w.a, w.b)

	// A edits t1, removes t2, removes t3, adds tA.
	putListPref(t, w.a, w.userID, layoutTemplatesKey, []any{tmpl("t1", "one-edited"), tmpl("tA", "fromA")}, 400)
	// B (older) edits t2 (vs A's removal -> edit must stay!), leaves t3 untouched (-> removed), adds tB.
	putListPref(t, w.b, w.userID, layoutTemplatesKey, []any{tmpl("t1", "one"), tmpl("t2", "two-edited"), tmpl("t3", "three"), tmpl("tB", "fromB")}, 300)

	w.sync(w.a)
	if report := w.sync(w.b); len(report.Warnings) != 0 {
		t.Errorf("unexpected warnings: %v", report.Warnings)
	}
	w.sync(w.a)

	for index, device := range []*testDevice{w.a, w.b} {
		var got []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(getListPref(t, device, w.userID, layoutTemplatesKey)), &got); err != nil {
			t.Fatal(err)
		}
		// Order of newer (A): t1, tA; then B-only kept entries: t2, tB. t3 removed.
		want := []string{"t1=one-edited", "tA=fromA", "t2=two-edited", "tB=fromB"}
		var actual []string
		for _, item := range got {
			actual = append(actual, item.ID+"="+item.Name)
		}
		if strings.Join(actual, ",") != strings.Join(want, ",") {
			t.Errorf("device %d: got %v, want %v", index, actual, want)
		}
	}
	w.settled(w.a, w.b)
}

func TestKeywordHighlightsMerge(t *testing.T) {
	rule := func(id, pattern string) map[string]any {
		return map[string]any{
			"id": id, "pattern": pattern, "regex": false, "caseSensitive": false, "wholeWord": false,
			"foreground": "red", "background": "", "underline": false, "enabled": true,
		}
	}

	w := newMergeWorld(t)
	putListPref(t, w.a, w.userID, keywordHighlightsKey, map[string]any{
		"presets": []string{"errors", "warnings"},
		"rules":   []any{rule("r1", "ERROR"), rule("r2", "WARN")},
	}, 100)
	w.sync(w.a, w.b)

	// A removes "warnings" preset, adds "ip" preset, edits r1, removes r2.
	putListPref(t, w.a, w.userID, keywordHighlightsKey, map[string]any{
		"presets": []string{"errors", "ip"},
		"rules":   []any{rule("r1", "FATAL"), rule("rA", "DEBUG")},
	}, 300)
	// B adds "urls" preset, edits r2 (removal vs edit -> edit stays!), adds rB.
	putListPref(t, w.b, w.userID, keywordHighlightsKey, map[string]any{
		"presets": []string{"errors", "warnings", "urls"},
		"rules":   []any{rule("r1", "ERROR"), rule("r2", "WARNING"), rule("rB", "INFO")},
	}, 400)

	w.sync(w.a)
	if report := w.sync(w.b); len(report.Warnings) != 0 {
		t.Errorf("unexpected warnings: %v", report.Warnings)
	}
	w.sync(w.a)

	for index, device := range []*testDevice{w.a, w.b} {
		var got struct {
			Presets []string `json:"presets"`
			Rules   []struct {
				ID      string `json:"id"`
				Pattern string `json:"pattern"`
			} `json:"rules"`
		}
		if err := json.Unmarshal([]byte(getListPref(t, device, w.userID, keywordHighlightsKey)), &got); err != nil {
			t.Fatal(err)
		}
		if strings.Join(got.Presets, ",") != "errors,urls,ip" {
			t.Errorf("device %d presets: got %v", index, got.Presets)
		}
		var rules []string
		for _, r := range got.Rules {
			rules = append(rules, r.ID+"="+r.Pattern)
		}
		if strings.Join(rules, ",") != "r1=FATAL,r2=WARNING,rB=INFO,rA=DEBUG" {
			t.Errorf("device %d rules: got %v", index, rules)
		}
	}
	w.settled(w.a, w.b)
}

func TestTerminalCustomSchemesMerge(t *testing.T) {
	ansi := []string{
		"#000000", "#111111", "#222222", "#333333", "#444444", "#555555", "#666666", "#777777",
		"#888888", "#999999", "#aaaaaa", "#bbbbbb", "#cccccc", "#dddddd", "#eeeeee", "#ffffff",
	}
	scheme := func(id, name, bg string) map[string]any {
		return map[string]any{"id": id, "name": name, "background": bg, "foreground": "#ffffff", "ansi": ansi}
	}

	w := newMergeWorld(t)
	putListPref(t, w.a, w.userID, terminalCustomSchemesKey, []any{scheme("custom-1", "One", "#000000")}, 100)
	w.sync(w.a, w.b)

	putListPref(t, w.a, w.userID, terminalCustomSchemesKey, []any{scheme("custom-1", "One", "#101010"), scheme("custom-a", "A", "#000000")}, 300)
	putListPref(t, w.b, w.userID, terminalCustomSchemesKey, []any{scheme("custom-1", "One", "#000000"), scheme("custom-b", "B", "#000000")}, 400)

	w.sync(w.a)
	if report := w.sync(w.b); len(report.Warnings) != 0 {
		t.Errorf("unexpected warnings: %v", report.Warnings)
	}
	w.sync(w.a)

	got := getListPref(t, w.a, w.userID, terminalCustomSchemesKey)
	if !strings.Contains(got, `"background":"#101010"`) || !strings.Contains(got, `"id":"custom-a"`) || !strings.Contains(got, `"id":"custom-b"`) {
		t.Errorf("unexpected merged schemes: %s", got)
	}
	w.settled(w.a, w.b)
}

func TestMergedListOverLimitFallsBackWithWarning(t *testing.T) {
	cmd := func(i int) map[string]any {
		return map[string]any{"label": fmt.Sprintf("cmd-%d", i), "text": fmt.Sprintf("echo %d", i), "appendEnter": true}
	}
	w := newMergeWorld(t)
	putListPref(t, w.a, w.userID, quickCommandsKey, []any{cmd(0)}, 100)
	w.sync(w.a, w.b)

	listA := []any{cmd(0)}
	for i := 1; i <= 30; i++ {
		listA = append(listA, cmd(i))
	}
	listB := []any{cmd(0)}
	for i := 31; i <= 55; i++ {
		listB = append(listB, cmd(i))
	}
	putListPref(t, w.a, w.userID, quickCommandsKey, listA, 300)
	putListPref(t, w.b, w.userID, quickCommandsKey, listB, 400)

	w.sync(w.a)
	report := w.sync(w.b)
	if len(report.Warnings) != 1 || !strings.Contains(report.Warnings[0], "exceeded the limit") {
		t.Fatalf("expected over-limit warning, got %v", report.Warnings)
	}
	w.sync(w.a)

	// Newer list (B, 26 entries) wins as a whole.
	var got []json.RawMessage
	if err := json.Unmarshal([]byte(getListPref(t, w.a, w.userID, quickCommandsKey)), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(listB) {
		t.Errorf("expected newer list of %d entries, got %d", len(listB), len(got))
	}
	w.settled(w.a, w.b)
}

func TestMergedListWithUnknownFieldIsNotMerged(t *testing.T) {
	tmpl := func(id, name string) map[string]any {
		return map[string]any{"id": id, "name": name, "assetId": "h1", "layout": map[string]any{"type": "leaf"}}
	}
	w := newMergeWorld(t)
	putListPref(t, w.a, w.userID, layoutTemplatesKey, []any{tmpl("t1", "one")}, 100)
	w.sync(w.a, w.b)

	future := tmpl("t1", "one-future")
	future["futureField"] = "keep-me"
	rawList, err := json.Marshal([]any{future})
	if err != nil {
		t.Fatal(err)
	}
	pushLegacyObject(t, w.a, w.server, KindPreference, preferenceObjectPrefix+layoutTemplatesKey, map[string]any{
		"id":        preferenceObjectPrefix + layoutTemplatesKey,
		"key":       layoutTemplatesKey,
		"value":     json.RawMessage(rawList),
		"updatedAt": 300,
	})
	putListPref(t, w.b, w.userID, layoutTemplatesKey, []any{tmpl("t1", "one"), tmpl("tB", "fromB")}, 200)

	w.sync(w.b)
	got := getListPref(t, w.b, w.userID, layoutTemplatesKey)
	// Remote was newer (300 > 200) and refused by decodeMerged, so ordinary LWW replaced B's list without merging tB.
	if !strings.Contains(got, `"name":"one-future"`) || strings.Contains(got, `"id":"tB"`) {
		t.Errorf("expected LWW fallback without merging tB, got %s", got)
	}
}
