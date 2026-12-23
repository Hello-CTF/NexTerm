package sync

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"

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
)

var errE2EEKeysUnreadable = errors.New("saved encryption keys unreadable")

type e2eeAccountLink struct {
	URL      string `json:"url"`
	Username string `json:"username"`
}

type e2eeAccountMark struct {
	UserID string            `json:"userId"`
	Links  []e2eeAccountLink `json:"links"`
}

func e2eeLink(config RemoteConfig) e2eeAccountLink {
	base, username := deviceIdentity(config)
	return e2eeAccountLink{URL: base, Username: username}
}

// e2eeMarks returns the accounts this device knows as encrypted that the link or the user id names. Both count: the user
// id comes from the server, which could present the same sign-in as a new account, and an address can change.
func (e *Engine) e2eeMarks(ctx context.Context, link e2eeAccountLink, userID string) ([]e2eeAccountMark, error) {
	rows, err := e.store.SettingListPrefix(ctx, settingE2EEAccount)
	if err != nil {
		return nil, err
	}
	var marks []e2eeAccountMark
	for key, value := range rows {
		mark := e2eeAccountMark{}
		if json.Unmarshal([]byte(value), &mark) != nil {
			mark = e2eeAccountMark{}
		}
		mark.UserID = strings.TrimPrefix(key, settingE2EEAccount)
		if mark.UserID == userID || slices.Contains(mark.Links, link) {
			marks = append(marks, mark)
		}
	}
	return marks, nil
}

func (e *Engine) rememberE2EEAccount(ctx context.Context, config RemoteConfig, userID string) error {
	link := e2eeLink(config)
	marks, err := e.e2eeMarks(ctx, link, userID)
	if err != nil {
		return err
	}
	mark := e2eeAccountMark{UserID: userID}
	for _, known := range marks {
		if known.UserID != userID {
			continue
		}
		if slices.Contains(known.Links, link) {
			return nil
		}
		mark = known
	}
	mark.Links = append(mark.Links, link)
	encoded, err := json.Marshal(mark)
	if err != nil {
		return err
	}
	return e.store.SettingSet(ctx, settingE2EEAccount+userID, string(encoded))
}

// e2eeDevice is this device's place in an encrypted account.
type e2eeDevice struct {
	device *e2ee.Device
	pin    e2ee.Pin
	// resetTokenHash is the hash of the current account key's reset token, which no device can compute again.
	resetTokenHash string
	log            [][]byte
	// state is the opened log, or nil when the saved log is missing or damaged; the server has to send it again then.
	state *e2ee.State
}

type savedE2EEPin struct {
	Pin            []byte `json:"pin"`
	ResetTokenHash string `json:"resetTokenHash"`
}

func (e *Engine) loadE2EESecret(ctx context.Context, key string) (value string, found bool, err error) {
	raw, found, err := e.store.SettingGet(ctx, key)
	if err != nil || !found {
		return "", false, err
	}
	if e.vault == nil {
		return "", true, ipc.NewError(ipc.CodeVaultNotInit, msg.T("The credential vault has not been initialized"))
	}
	value, err = e.vault.DecryptSecret(ctx, raw)
	if paused, _ := vaultPauseState(err); paused {
		return "", true, err
	}
	if err != nil {
		return "", true, errE2EEKeysUnreadable
	}
	return value, true, nil
}

// loadE2EEDevice returns nil without an error when this device never got keys for the account. Keys without a pin, or
// the reverse, are errE2EEKeysUnreadable and never a first contact.
func (e *Engine) loadE2EEDevice(ctx context.Context, userID string) (*e2eeDevice, error) {
	keys, haveKeys, err := e.loadE2EESecret(ctx, settingE2EEDevice+userID)
	if err != nil {
		return nil, err
	}
	savedPin, havePin, err := e.loadE2EESecret(ctx, settingE2EEPin+userID)
	if err != nil {
		return nil, err
	}
	savedLog, haveLog, logErr := e.loadE2EESecret(ctx, settingE2EELog+userID)
	if logErr != nil && !errors.Is(logErr, errE2EEKeysUnreadable) {
		return nil, logErr
	}
	if !haveKeys && !havePin && !haveLog {
		return nil, nil
	}
	if !haveKeys || !havePin {
		return nil, errE2EEKeysUnreadable
	}
	loaded := &e2eeDevice{}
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

// saveE2EEDevice stores the pin, and with keys or log set those as well, in one transaction.
func (e *Engine) saveE2EEDevice(ctx context.Context, userID string, device *e2eeDevice, keys, log bool) error {
	if e.vault == nil {
		return ipc.NewError(ipc.CodeVaultNotInit, msg.T("The credential vault has not been initialized"))
	}
	pin, err := json.Marshal(savedE2EEPin{Pin: device.pin.Marshal(), ResetTokenHash: device.resetTokenHash})
	if err != nil {
		return err
	}
	plain := map[string]string{settingE2EEPin + userID: string(pin)}
	if keys {
		// DecryptSecret returns text and would change binary data.
		plain[settingE2EEDevice+userID] = base64.StdEncoding.EncodeToString(device.device.Marshal())
	}
	if log {
		encoded, err := json.Marshal(device.log)
		if err != nil {
			return err
		}
		plain[settingE2EELog+userID] = string(encoded)
	}
	rows := make(map[string]string, len(plain))
	for key, value := range plain {
		if rows[key], err = e.vault.EncryptSecret(ctx, value); err != nil {
			return err
		}
	}
	return e.store.SettingSetMany(ctx, rows)
}

func e2eeKeyRows(userID string) []string {
	return []string{settingE2EEDevice + userID, settingE2EEPin + userID, settingE2EELog + userID}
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
