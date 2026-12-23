package sync

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// command runs an IPC command as the interface does.
func (c *e2eeClient) command(t *testing.T, name string, input, out any) {
	t.Helper()
	dispatcher := ipc.NewDispatcher()
	if err := c.service.RegisterCommands(dispatcher); err != nil {
		t.Fatal(err)
	}
	response := dispatcher.Dispatch(context.Background(), ipc.Request{Command: name, Args: must(json.Marshal(map[string]any{"args": input}))}, ipc.Environment{})
	if !response.OK {
		t.Fatalf("%s = %+v", name, response.Error)
	}
	if err := json.Unmarshal(must(json.Marshal(response.Data)), out); err != nil {
		t.Fatal(err)
	}
}

func (c *e2eeClient) decideOn(t *testing.T, name string, account E2EEAddress) *E2EEProblem {
	t.Helper()
	var result E2EEActionResult
	c.command(t, name, E2EEAccountRequest{Account: account}, &result)
	return result.Problem
}

func TestE2EEDecisionCommands(t *testing.T) {
	w, a := newEncryptedSwitchWorld(t, "one")
	b := w.approve(t, a, "phone")
	b.round(t)
	home, other := w.address(), E2EEAddress{URL: w.URL, Username: "bob"}
	names := []string{CommandE2EEConfirmDisabled, CommandE2EEConfirmOrdinary, CommandE2EEForget, CommandE2EERejoin}
	before := b.dump(t)
	for _, name := range names {
		requireReason(t, b.decideOn(t, name, other), E2EEReasonAccountChanged)
	}
	var everywhere E2EEForgetEverywhereResult
	b.command(t, CommandE2EEForgetEverywhere, E2EEForgetEverywhereRequest{Account: other}, &everywhere)
	requireReason(t, everywhere.Problem, E2EEReasonAccountChanged)

	// Keys do not go away under a running switch.
	b.service.switching.mu.Lock()
	for _, name := range names {
		requireReason(t, b.decideOn(t, name, home), E2EEReasonSwitchRunning)
	}
	b.command(t, CommandE2EEForgetEverywhere, E2EEForgetEverywhereRequest{Account: home}, &everywhere)
	requireReason(t, everywhere.Problem, E2EEReasonSwitchRunning)
	var restored E2EEAcceptRestoredResult
	b.command(t, CommandE2EEAcceptRestored, E2EERestoreRequest{}, &restored)
	requireReason(t, restored.Problem, E2EEReasonSwitchRunning)
	b.service.switching.mu.Unlock()
	requireReason(t, b.decideOn(t, CommandE2EEConfirmDisabled, home), E2EEReasonStillEncrypted)
	if b.dump(t) != before {
		t.Fatal("a refused decision changed local data")
	}

	requireDone(t, a.startDisable(t, a.prepareDisable(t).ID))
	b.stopped(t, w.e2eeWorld, E2EEStateDisabled)
	if problem := b.decideOn(t, CommandE2EEConfirmDisabled, home); problem != nil {
		t.Fatalf("confirm = %+v", problem)
	}
	b.round(t)
	requireReason(t, b.decideOn(t, CommandE2EERejoin, home), E2EEReasonNotEncrypted)
	requireReason(t, b.decideOn(t, CommandE2EEForget, home), E2EEReasonNoKeys)
}

// Forgetting ends the flows that work with the forgotten keys, and names the addresses that lose them too.
func TestE2EEForgetCommands(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	a.round(t)
	home := w.address()
	if prepared, err := a.service.E2EEDisablePrepare(ctx); err != nil || prepared.Problem != nil {
		t.Fatalf("prepare = %+v, %v", prepared.Problem, err)
	}
	w.URL = strings.Replace(w.URL, "127.0.0.1", "localhost", 1)
	w.link(t, a)
	a.round(t)
	if prepared, err := a.service.E2EEDisablePrepare(ctx); err != nil || prepared.Problem != nil {
		t.Fatalf("prepare = %+v, %v", prepared.Problem, err)
	}
	var everywhere E2EEForgetEverywhereResult
	a.command(t, CommandE2EEForgetEverywhere, E2EEForgetEverywhereRequest{Account: w.address()}, &everywhere)
	if everywhere.Problem != nil || everywhere.Unconfirmed == nil || !slices.Equal(everywhere.Unconfirmed.Addresses, []E2EEAddress{home}) || a.service.disabling == nil {
		t.Fatalf("unconfirmed = %+v", everywhere)
	}
	if problem := a.decideOn(t, CommandE2EEForget, w.address()); problem != nil || a.service.disabling != nil {
		t.Fatalf("forget = %+v", problem)
	}
	if state := a.status(t).Encryption; state != E2EEStateNeedsApproval {
		t.Fatalf("state = %q", state)
	}
	if problem := a.decideOn(t, CommandE2EERejoin, w.address()); problem != nil {
		t.Fatalf("rejoin = %+v", problem)
	}
	a.round(t)
	confirmed := everywhere.Unconfirmed
	everywhere = E2EEForgetEverywhereResult{}
	a.command(t, CommandE2EEForgetEverywhere, E2EEForgetEverywhereRequest{Account: w.address(), Confirmed: confirmed}, &everywhere)
	if everywhere.Problem != nil || everywhere.Unconfirmed != nil || len(a.rows(settingE2EEDevice)) != 0 {
		t.Fatalf("everywhere = %+v", everywhere)
	}
}

func TestE2EEAcceptRestoredCommand(t *testing.T) {
	w := newE2EEWorld(t)
	a := w.firstDevice(t)
	a.put(t, "one")
	a.round(t)
	backup := w.backup(t)
	id := a.put(t, "two")
	a.round(t)
	w.restore(t, backup)
	a.stopped(t, w, E2EEStateRestored)
	var result E2EEAcceptRestoredResult
	a.command(t, CommandE2EEAcceptRestored, E2EERestoreRequest{Token: "another state"}, &result)
	if requireReason(t, result.Problem, E2EEReasonStopped); result.Problem.State != E2EEStateRestored {
		t.Fatalf("problem = %+v", result.Problem)
	}
	result = E2EEAcceptRestoredResult{}
	a.command(t, CommandE2EEAcceptRestored, E2EERestoreRequest{Token: a.status(t).EncryptionServer.Token}, &result)
	if result.Problem != nil || result.Unknown != nil || a.status(t).Encryption != E2EEStateActive {
		t.Fatalf("accept = %+v", result)
	}
	w.open(t, a, id)
}

func TestE2EEConfirmOrdinaryCommand(t *testing.T) {
	w, other := newE2EEWorld(t), newSwitchWorld(t)
	a := w.firstDevice(t)
	a.round(t)
	other.link(t, a)
	a.stopped(t, other.e2eeWorld, E2EEStateUnconfirmed)
	if problem := a.decideOn(t, CommandE2EEConfirmOrdinary, other.address()); problem != nil {
		t.Fatalf("confirm = %+v", problem)
	}
	a.round(t)
	if other.mode(t) != account.E2EEOrdinary {
		t.Fatal("mode changed")
	}
}
