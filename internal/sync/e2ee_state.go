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
	// E2EEStateSwitching: this device may have asked the server to turn encryption on and does not know the outcome. The
	// flow goes on with E2EEResumeSwitch; E2EECancelSwitch needs the user's decision.
	E2EEStateSwitching E2EEState = "switching"
	// E2EEStateSwitchedElsewhere: this device asked, or may have asked, to turn encryption on, and the server shows the
	// account as encrypted with the keys of another device. That can be true or a lie. The keys stay here until E2EEInstallDevice replaces them after an approval, or
	// E2EEForget removes them.
	E2EEStateSwitchedElsewhere E2EEState = "switched_elsewhere"
	// E2EEStateOtherAccount: this device holds keys for the linked account, and the server presents another account under
	// the same address and name. Only E2EEForget leads out.
	E2EEStateOtherAccount E2EEState = "other_account"
	// E2EEStateUnconfirmed: this device knows an encrypted account, and the linked one is an ordinary account the user has
	// not decided about since. Readable data is sent only after E2EEConfirmOrdinary.
	E2EEStateUnconfirmed E2EEState = "unconfirmed_ordinary"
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
		text = msg.T("This account is end-to-end encrypted and this device has not been approved yet. The data on this device is kept.")
	case E2EEStateRemoved:
		text = msg.T("This device was removed from the end-to-end encrypted account. Sync has stopped; the data on this device is kept.")
	case E2EEStateRestored:
		text = msg.T("The encrypted data on the server is older than what this device has already seen, or differs from it. A server restored from a backup looks like this, and so does tampering. A device that was removed since then may have written to it. Sync has stopped.")
	case E2EEStateDowngraded:
		text = msg.T("This account is end-to-end encrypted, but the server says that it is not. Sync has stopped.")
	case E2EEStateDisabled:
		text = msg.T("End-to-end encryption was turned off for this account. Sync has stopped until you confirm this on this device.")
	case E2EEStateSwitching:
		text = msg.T("Turning on end-to-end encryption was interrupted, and it is not known whether the server finished it. Sync has stopped until this is settled.")
	case E2EEStateSwitchedElsewhere:
		text = msg.T("The server shows this account as end-to-end encrypted with the keys of another device. If you turned encryption on there, have this device approved there. If you did not, the server may be wrong: do not remove the encryption keys on this device. Sync has stopped.")
	case E2EEStateOtherAccount:
		text = msg.T("This device holds encryption keys for this sign-in, but the server presents a different account. Sync has stopped.")
	case E2EEStateUnconfirmed:
		text = msg.T("This device also holds an end-to-end encrypted account, and the linked account is not encrypted. Sync has stopped until you confirm that the server may read the data of this device.")
	case E2EEStateUnreadable:
		text = msg.T("The encryption keys of this account on this device are damaged or incomplete. Sync has stopped; the data on this device is kept.")
	default:
		state = E2EEStateRollback
		text = msg.T("The server returned encrypted data that does not match what the devices of this account signed. Sync has stopped, and the data that does not match was not used.")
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

// errE2EEConflicts is the cause of giving up after other devices changed the account again and again.
var errE2EEConflicts = errors.New("too many conflicting changes of an encrypted account")

var errE2EENewerVersion = errors.New("encrypted account changed by a newer version")

func e2eeNewerVersion() error {
	return ipc.WrapError(ipc.CodeUnsupported, msg.T("This end-to-end encrypted account was changed by a newer version of NexTerm. Update NexTerm on this device."), errE2EENewerVersion)
}
