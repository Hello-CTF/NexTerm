package sync

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// What a device stores for an encrypted account. All rows start with settingE2EEPrefix, belong to this device only and
// are removed by SignOutForErase. They are separate from the saved session, which a password change, an expired session
// and a sign-out clear: losing the device keys would lock the user out of the account until another device approves this
// one again.
const (
	settingE2EEPrefix = "sync.e2ee."
	// The account row is plain text, like the remembered link account. It says that this account is encrypted, so that
	// a server cannot turn it back into an ordinary one, and must be readable when the vault is not.
	settingE2EEAccount = settingE2EEPrefix + "account."
	settingE2EEDevice  = settingE2EEPrefix + "device."
	settingE2EEPin     = settingE2EEPrefix + "pin."
	// The log holds the key log up to the pin. A server restored from a backup gets the entries it lost from here.
	settingE2EELog = settingE2EEPrefix + "log."
	// The ordinary row lists the links that may sync readable data next to an encrypted account; see e2eeRecords.
	settingE2EEOrdinary = settingE2EEPrefix + "ordinary"
)

var errE2EEKeysUnreadable = errors.New("saved encryption keys unreadable")

// e2eeDevice is this device's place in an encrypted account.
type e2eeDevice struct {
	device *e2ee.Device
	pin    e2ee.Pin
	// resetTokenHash is the hash of the current account key's reset token, which no device can compute again. No signature
	// covers it: a device that learns of a replaced account key from the server's log takes the hash of the same answer. A
	// wrong one reaches the server again only when this device repairs a restored server, and makes the new account key
	// useless for a password reset, or lets somebody who knows the token of the wrong hash reset the password. It opens no
	// data.
	resetTokenHash string
	log            [][]byte
	// state is the opened log, or nil when the saved log is missing or damaged; the server has to send it again then.
	state *e2ee.State
	// savedPin is the stored pin row this was read from or written to.
	savedPin string
}

type savedE2EEPin struct {
	Pin            []byte `json:"pin"`
	ResetTokenHash string `json:"resetTokenHash"`
}

func (e *Engine) loadE2EESecret(ctx context.Context, key string) (value, raw string, found bool, err error) {
	raw, found, err = e.store.SettingGet(ctx, key)
	if err != nil || !found {
		return "", "", false, err
	}
	if e.vault == nil {
		return "", raw, true, ipc.NewError(ipc.CodeVaultNotInit, msg.T("The credential vault has not been initialized"))
	}
	value, err = e.vault.DecryptSecret(ctx, raw)
	if paused, _ := vaultPauseState(err); paused {
		return "", raw, true, err
	}
	if err != nil {
		return "", raw, true, errE2EEKeysUnreadable
	}
	return value, raw, true, nil
}

// loadE2EEDevice returns nil without an error when this device never got keys for the account. Keys without a pin, or
// the reverse, are errE2EEKeysUnreadable and never a first contact.
func (e *Engine) loadE2EEDevice(ctx context.Context, userID string) (*e2eeDevice, error) {
	keys, _, haveKeys, err := e.loadE2EESecret(ctx, settingE2EEDevice+userID)
	if err != nil {
		return nil, err
	}
	savedPin, rawPin, havePin, err := e.loadE2EESecret(ctx, settingE2EEPin+userID)
	if err != nil {
		return nil, err
	}
	savedLog, _, haveLog, logErr := e.loadE2EESecret(ctx, settingE2EELog+userID)
	if logErr != nil && !errors.Is(logErr, errE2EEKeysUnreadable) {
		return nil, logErr
	}
	if !haveKeys && !havePin && !haveLog {
		return nil, nil
	}
	if !haveKeys || !havePin {
		return nil, errE2EEKeysUnreadable
	}
	loaded := &e2eeDevice{savedPin: rawPin}
	var pin savedE2EEPin
	raw, err := base64.StdEncoding.DecodeString(keys)
	if err == nil {
		loaded.device, err = e2ee.ParseDevice(raw)
	}
	if err == nil {
		err = json.Unmarshal([]byte(savedPin), &pin)
	}
	if err == nil {
		loaded.pin, err = e2ee.ParsePin(pin.Pin)
	}
	if errors.Is(err, e2ee.ErrUnsupported) {
		return nil, e2eeNewerVersion()
	}
	if err != nil {
		return nil, errE2EEKeysUnreadable
	}
	loaded.resetTokenHash = pin.ResetTokenHash
	if haveLog && logErr == nil && json.Unmarshal([]byte(savedLog), &loaded.log) == nil {
		if state, err := e2ee.OpenLog(loaded.log); err == nil && pinInLog(loaded.pin, state) {
			loaded.state = state
		}
	}
	if loaded.state == nil {
		loaded.log = nil
	}
	return loaded, nil
}

// pinInLog reports whether the log passed through the pinned position. AcceptRestored checks that first and answers
// ErrRollback only for it, before it looks at the manifest, which is left out here.
func pinInLog(pin e2ee.Pin, state *e2ee.State) bool {
	_, _, err := pin.AcceptRestored(state, nil)
	return !errors.Is(err, e2ee.ErrRollback)
}

// e2eeSave is one durable step of this device in an encrypted account.
type e2eeSave struct {
	// previous is what next was derived from, or nil when nothing was stored.
	previous, next *e2eeDevice
	// keys and log store those as well as the pin.
	keys, log bool
	// marks are further rows of the same transaction.
	marks map[string]string
	// accepted lets another manifest take the place of the pinned one with the same version, after the user accepted a
	// restored server.
	accepted bool
	// replace drops the previous pin, which no server ever confirmed.
	replace bool
}

var errE2EEPinBackwards = errors.New("the new pin does not continue the stored one")

// saveE2EEDevice stores all of it in one transaction. A pin never moves back: next has to continue previous, and the
// stored row must still be the one previous stands for. Otherwise nothing is written; errHeadMismatch asks the caller to
// read the stored state again.
func (e *Engine) saveE2EEDevice(ctx context.Context, userID string, save e2eeSave) error {
	if e.vault == nil {
		return ipc.NewError(ipc.CodeVaultNotInit, msg.T("The credential vault has not been initialized"))
	}
	next := save.next
	expected := ""
	if save.previous != nil {
		expected = save.previous.savedPin
		if !save.replace && !pinContinues(save.previous.pin, next, save.accepted) {
			return errE2EEPinBackwards
		}
	}
	pin, err := json.Marshal(savedE2EEPin{Pin: next.pin.Marshal(), ResetTokenHash: next.resetTokenHash})
	if err != nil {
		return err
	}
	plain := map[string]string{settingE2EEPin + userID: string(pin)}
	if save.keys {
		// DecryptSecret returns text and would change binary data.
		plain[settingE2EEDevice+userID] = base64.StdEncoding.EncodeToString(next.device.Marshal())
	}
	if save.log {
		encoded, err := json.Marshal(next.log)
		if err != nil {
			return err
		}
		plain[settingE2EELog+userID] = string(encoded)
	}
	rows := maps.Clone(save.marks)
	if rows == nil {
		rows = map[string]string{}
	}
	for key, value := range plain {
		if rows[key], err = e.vault.EncryptSecret(ctx, value); err != nil {
			return err
		}
	}
	written, err := e.store.SettingSetManyIf(ctx, settingE2EEPin+userID, expected, rows)
	if err != nil {
		return err
	}
	if !written {
		return errHeadMismatch
	}
	next.savedPin = rows[settingE2EEPin+userID]
	return nil
}

func pinContinues(old e2ee.Pin, next *e2eeDevice, accepted bool) bool {
	if next.state == nil || !pinInLog(old, next.state) || next.pin.Version() < old.Version() {
		return false
	}
	return accepted || next.pin.Version() > old.Version() || samePinnedManifest(old, next.pin)
}

// samePinnedManifest compares the manifest hashes, which are the last 32 bytes of a stored pin.
func samePinnedManifest(a, b e2ee.Pin) bool {
	x, y := a.Marshal(), b.Marshal()
	return bytes.Equal(x[len(x)-32:], y[len(y)-32:])
}

// replacedKeySince reports whether the log replaces the account key after the position of the pin.
func replacedKeySince(pin e2ee.Pin, log [][]byte) bool {
	var state *e2ee.State
	known := false
	for _, entry := range log {
		var err error
		if state == nil {
			state, err = e2ee.OpenLog([][]byte{entry})
		} else {
			state, err = state.Append(entry)
		}
		if err != nil {
			return false
		}
		if known && state.LastAction() == e2ee.ActionReplaceKey {
			return true
		}
		known = known || pinInLog(pin, state)
	}
	return false
}

// e2eeKeyRows also names the operation that used the keys.
func e2eeKeyRows(userID string) []string {
	return []string{settingE2EEDevice + userID, settingE2EEPin + userID, settingE2EELog + userID, settingE2EEOperation + userID}
}

// clearE2EE removes the keys, pins, logs and marks of every encrypted account.
func (e *Engine) clearE2EE(ctx context.Context) error {
	rows, err := e.store.SettingListPrefix(ctx, settingE2EEPrefix)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(rows))
	for key := range rows {
		keys = append(keys, key)
	}
	return e.store.SettingSetManyDelete(ctx, nil, keys...)
}

// resetSyncProgress makes the next round compare every object again, as after the account changed its protection.
func (e *Engine) resetSyncProgress(ctx context.Context, userID string) error {
	state := e.store.Query().SyncState
	if _, err := state.WithContext(ctx).Where(state.UserID.Eq(userID)).Delete(); err != nil {
		return ipc.WrapError(ipc.CodeDB, msg.Sprintf("Database error: %s", err.Error()), err)
	}
	return e.saveCursor(ctx, userID, syncCursor{})
}
