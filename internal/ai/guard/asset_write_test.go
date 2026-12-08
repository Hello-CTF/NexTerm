package guard

import (
	"encoding/json"
	"testing"
)

func TestAssetToolClassification(t *testing.T) {
	if ruling := ClassifyTool("asset_get", json.RawMessage(`{"asset_id":"a"}`), Config{}); ruling.Risk != Safe {
		t.Fatalf("asset_get = %+v", ruling)
	}
	for _, name := range []string{"asset_create", "asset_update"} {
		ruling := ClassifyTool(name, json.RawMessage(`{}`), Config{})
		if ruling.Risk != NeedsConfirm || ruling.Kind != KindAssetWrite || !ruling.AlwaysAsk() {
			t.Fatalf("%s = %+v", name, ruling)
		}
		if Rememberable(ruling) {
			t.Fatalf("%s must not be rememberable", name)
		}
		if _, ok := kindLabels[KindAssetWrite]; !ok {
			t.Fatal("asset_write has no label")
		}
	}
}

func TestAssetWriteIsConfirmedInEveryInteractiveModeAndDeniedOtherwise(t *testing.T) {
	ruling := ClassifyTool("asset_update", json.RawMessage(`{}`), Config{})
	memory := NewMemory()
	memory.Remember(ruling)
	memory.Add(KindAssetWrite)
	want := map[Mode]Action{
		ReadOnly:   ActionDeny,
		Unattended: ActionDeny,
		ReadWrite:  ActionAsk,
		Silent:     ActionAsk,
		FullAccess: ActionAsk,
	}
	for mode, action := range want {
		if got := Decide(Config{Mode: mode}, ruling, memory); got.Action != action {
			t.Errorf("%s: action = %s, want %s", mode, got.Action, action)
		}
		if got := DecideResource(Config{Mode: mode}, ruling, memory, Resource{Action: "asset_update"}); got.Action != action {
			t.Errorf("%s resource: action = %s, want %s", mode, got.Action, action)
		}
	}
	// A rule or grant branch must never reach it either: no memory kind stuck.
	if memory.Contains(KindAssetWrite) || memory.Covers(ruling) {
		t.Fatal("asset writes entered the session memory")
	}
}

func TestOtherConfirmationsKeepTheirModes(t *testing.T) {
	ruling := Confirm(KindProcess, "x")
	if got := Decide(Config{Mode: Silent}, ruling, NewMemory()); got.Action != ActionAllow {
		t.Fatalf("silent mode no longer allows ordinary confirmations: %v", got.Action)
	}
	if got := Decide(Config{Mode: FullAccess}, ruling, NewMemory()); got.Action != ActionAllow {
		t.Fatalf("full access no longer allows ordinary confirmations: %v", got.Action)
	}
}
