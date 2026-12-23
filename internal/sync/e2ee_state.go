package sync

import (
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// E2EEState tells the interface why an end-to-end encrypted account does or does not sync on this device. It is empty
// for an ordinary account.
type E2EEState string

const (
	// E2EEStateActive: this device holds keys and knows of no problem.
	E2EEStateActive E2EEState = "active"
	// E2EEStateNeedsApproval: the account is encrypted and this device holds no keys for it.
	E2EEStateNeedsApproval E2EEState = "needs_approval"
	// E2EEStateRemoved: the verified key log no longer lists this device.
	E2EEStateRemoved E2EEState = "removed"
	// E2EEStateRollback: the server's data fails verification or belongs to another history. No confirmation helps.
	E2EEStateRollback E2EEState = "rollback"
	// E2EEStateRestored: everything on the server is authentic, but it does not continue what this device has seen. A
	// restored backup looks exactly like an attack with old data, so only the user can accept it (E2EEAcceptRestored).
	E2EEStateRestored E2EEState = "restored"
	// E2EEStateDowngraded: this device knows the account as encrypted and the server says it is ordinary, without proof.
	E2EEStateDowngraded E2EEState = "downgraded"
	// E2EEStateDisabled: a member signed that encryption was turned off; the user has to confirm it (E2EEConfirmDisabled).
	E2EEStateDisabled E2EEState = "disabled"
	// E2EEStateUnreadable: the keys or the pin saved on this device are missing in part or damaged.
	E2EEStateUnreadable E2EEState = "unreadable_keys"
)

// e2eeStop is the cause of an error that stops sync until something other than a retry happens.
type e2eeStop struct{ state E2EEState }

func (s *e2eeStop) Error() string { return "encrypted sync stopped: " + string(s.state) }

func e2eeStopError(state E2EEState) error {
	var text string
	switch state {
	case E2EEStateNeedsApproval:
		text = msg.T("This account is end-to-end encrypted and this device has not been approved yet. The data on this device is kept and nothing was sent.")
	case E2EEStateRemoved:
		text = msg.T("This device was removed from the end-to-end encrypted account. Sync has stopped; the data on this device is kept.")
	case E2EEStateRestored:
		text = msg.T("The encrypted data on the server is older than what this device has already seen, or differs from it. A server restored from a backup looks like this, and so does tampering. Sync has stopped and nothing was changed.")
	case E2EEStateDowngraded:
		text = msg.T("This account is end-to-end encrypted, but the server says that it is not. Sync has stopped and nothing was sent.")
	case E2EEStateDisabled:
		text = msg.T("End-to-end encryption was turned off for this account. Sync has stopped until you confirm this on this device.")
	case E2EEStateUnreadable:
		text = msg.T("The encryption keys of this account on this device are damaged or incomplete. Sync has stopped; the data on this device is kept.")
	default:
		state = E2EEStateRollback
		text = msg.T("The server returned encrypted data that does not match what the devices of this account signed. Sync has stopped and nothing was changed.")
	}
	return ipc.WrapError(ipc.CodeForbidden, text, &e2eeStop{state})
}

// e2eeStateOf returns the state an error stopped sync in, or "".
func e2eeStateOf(err error) E2EEState {
	var stop *e2eeStop
	if errors.As(err, &stop) {
		return stop.state
	}
	return ""
}

func e2eeNewerVersion() error {
	return ipc.NewError(ipc.CodeUnsupported, msg.T("This end-to-end encrypted account was changed by a newer version of NexTerm. Update NexTerm on this device."))
}
