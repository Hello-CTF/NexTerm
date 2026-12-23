package sync

import (
	"context"
	"errors"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// E2EEReason tells the interface why a step of a device flow did not succeed, so that it never has to compare texts.
type E2EEReason string

const (
	// E2EEReasonExpired: the request ran out of time, or the server does not know it.
	E2EEReasonExpired E2EEReason = "expired"
	// E2EEReasonUsed: another device answered the request, or it is already over.
	E2EEReasonUsed E2EEReason = "used"
	// E2EEReasonRefused: the other device said no. E2EEReasonCancelled: it, or the user here, gave up.
	E2EEReasonRefused   E2EEReason = "refused"
	E2EEReasonCancelled E2EEReason = "cancelled"
	// E2EEReasonWrongCode: a mistyped code; the user may try again.
	E2EEReasonWrongCode       E2EEReason = "wrong_code"
	E2EEReasonTooManyAttempts E2EEReason = "too_many_attempts"
	// E2EEReasonNotVerified: a message or the server's data is not what the other device signed. It may be an attack.
	E2EEReasonNotVerified E2EEReason = "not_verified"
	E2EEReasonInvalidQR   E2EEReason = "invalid_qr"
	// E2EEReasonWrongRole: both devices are approved already, or neither is.
	E2EEReasonWrongRole E2EEReason = "wrong_role"
	// E2EEReasonInvalidKey: the typed account key has a typing error. E2EEReasonWrongKey: it is not the current one.
	E2EEReasonInvalidKey      E2EEReason = "invalid_key"
	E2EEReasonWrongKey        E2EEReason = "wrong_key"
	E2EEReasonKeyNotPrepared  E2EEReason = "key_not_prepared"
	E2EEReasonMembersChanged  E2EEReason = "members_changed"
	E2EEReasonBusy            E2EEReason = "busy"
	E2EEReasonNoRequest       E2EEReason = "no_request"
	E2EEReasonTooManyRequests E2EEReason = "too_many_requests"
	E2EEReasonTooManyDevices  E2EEReason = "too_many_devices"
	E2EEReasonAlreadyMember   E2EEReason = "already_member"
	// E2EEReasonAlreadyAdded: the flow ended after the device had become a member. E2EEProblem.MemberID names it, for
	// removing it.
	E2EEReasonAlreadyAdded E2EEReason = "already_added"
	E2EEReasonNotMember    E2EEReason = "not_member"
	// E2EEReasonUnknownDevice: the device to remove was never a member.
	E2EEReasonUnknownDevice E2EEReason = "unknown_device"
	// E2EEReasonInvalidName: the new device has no readable name, or one with hidden characters.
	E2EEReasonInvalidName    E2EEReason = "invalid_name"
	E2EEReasonThisDevice     E2EEReason = "this_device"
	E2EEReasonNotEncrypted   E2EEReason = "not_encrypted"
	E2EEReasonUpdateRequired E2EEReason = "update_required"
	E2EEReasonOffline        E2EEReason = "offline"
	// E2EEReasonSyncing: sync or another step is still running on this device. Nothing was done.
	E2EEReasonSyncing E2EEReason = "syncing"
	// E2EEReasonUnconfirmed: the server's answer to a change was lost. The same call again settles it. Until then a new
	// account key may or may not be the valid one, so the user keeps both. For an approval MemberID names the device that
	// may have been added.
	E2EEReasonUnconfirmed E2EEReason = "unconfirmed"
	E2EEReasonVaultLocked E2EEReason = "vault_locked"
	// E2EEReasonConflict: other devices kept changing the account; the same call can be repeated.
	E2EEReasonConflict E2EEReason = "conflict"
	// E2EEReasonStopped: sync is stopped; E2EEProblem.State says why.
	E2EEReasonStopped E2EEReason = "stopped"
	// E2EEReasonSignInFailed: the password was reset, and then saving it or signing in with it failed.
	E2EEReasonSignInFailed E2EEReason = "sign_in_failed"
)

// passing reports whether the same call can succeed later without anything new from the user.
func (r E2EEReason) passing() bool {
	switch r {
	case E2EEReasonOffline, E2EEReasonUnconfirmed, E2EEReasonConflict, E2EEReasonVaultLocked, E2EEReasonSyncing,
		E2EEReasonMembersChanged, E2EEReasonTooManyDevices:
		return true
	}
	return false
}

// E2EEProblem is an expected failure. The message is for the user and never holds a key, a code or an invite.
type E2EEProblem struct {
	Reason  E2EEReason `json:"reason"`
	State   E2EEState  `json:"state,omitempty"`
	Message string     `json:"message"`
	// MemberID is the new device a flow ended for although the account lists it, or may list it. It can accompany any reason.
	MemberID string `json:"memberId,omitempty"`
}

// e2eeReasonError carries a reason to the edge of the service.
type e2eeReasonError struct {
	reason   E2EEReason
	cause    *ipc.Error
	memberID string
}

func (e *e2eeReasonError) Error() string { return e.cause.Error() }
func (e *e2eeReasonError) Unwrap() error { return e.cause }

func e2eeFail(reason E2EEReason) error {
	code, text := ipc.CodeForbidden, ""
	switch reason {
	case E2EEReasonExpired:
		code, text = ipc.CodeNotFound, msg.T("This approval request has expired or does not exist. Start again on the new device.")
	case E2EEReasonUsed:
		text = msg.T("This approval request was already used. Start again on the new device.")
	case E2EEReasonRefused:
		text = msg.T("The other device refused the request.")
	case E2EEReasonCancelled:
		text = msg.T("The request was cancelled.")
	case E2EEReasonWrongCode:
		text = msg.T("The code does not match. Check it on the other device and type it again.")
	case E2EEReasonTooManyAttempts:
		text = msg.T("The code was wrong too many times. Start again on the new device.")
	case E2EEReasonNotVerified:
		text = msg.T("The other device could not be verified, so nothing was shared. Start again; if this happens repeatedly, do not trust this server.")
	case E2EEReasonInvalidQR:
		code, text = ipc.CodeBadParam, msg.T("This QR code is not a device approval code of NexTerm.")
	case E2EEReasonWrongRole:
		text = msg.T("One of the two devices must already be approved for this account and the other one must be new.")
	case E2EEReasonInvalidKey:
		code, text = ipc.CodeBadParam, msg.T("The account key has a typing error. Check it and try again.")
	case E2EEReasonWrongKey:
		text = msg.T("This is not the current account key of this account.")
	case E2EEReasonKeyNotPrepared:
		code, text = ipc.CodeBadParam, msg.T("Create a new account key and save it first.")
	case E2EEReasonMembersChanged:
		code, text = ipc.CodeNeedsConfirm, msg.T("The devices of this account have changed in the meantime. Check the list again.")
	case E2EEReasonBusy:
		text = msg.T("Another device approval is still open here. Finish or cancel it first.")
	case E2EEReasonNoRequest:
		code, text = ipc.CodeBadParam, msg.T("No device approval is open for this step.")
	case E2EEReasonTooManyRequests:
		text = msg.T("Too many devices are waiting for approval. Try again in a few minutes.")
	case E2EEReasonTooManyDevices:
		text = msg.T("This account already has the largest number of devices. Remove one first.")
	case E2EEReasonAlreadyAdded:
		text = msg.T("The new device was already added to the account. If you do not want that, remove it in the device list.")
	case E2EEReasonAlreadyMember:
		text = msg.T("This device is already approved for this account.")
	case E2EEReasonNotMember:
		code, text = ipc.CodeNotFound, msg.T("This device is not part of the end-to-end encrypted account.")
	case E2EEReasonUnknownDevice:
		code, text = ipc.CodeNotFound, msg.T("The device to remove is not in the device list of this account.")
	case E2EEReasonInvalidName:
		text = msg.T("The new device was refused because its name is empty or contains hidden characters. Give it another name and start again.")
	case E2EEReasonThisDevice:
		text = msg.T("A device cannot remove itself. Sign out here, then remove it on another device.")
	case E2EEReasonSyncing:
		text = msg.T("NexTerm is still syncing on this device. Try again in a moment.")
	case E2EEReasonNotEncrypted:
		text = msg.T("This account is not end-to-end encrypted.")
	}
	return &e2eeReasonError{reason: reason, cause: ipc.NewError(code, text)}
}

// approvalUnknown is E2EEReasonUnconfirmed for a device that may have been added.
func approvalUnknown(memberID string) error {
	return &e2eeReasonError{E2EEReasonUnconfirmed, ipc.NewError(ipc.CodeDisconnected,
		msg.T("It is not known whether the new device was added. Check the device list of that account, and remove the device there if you do not want it. A server can also hide it from the list: replacing the account key shuts such a device out of new data.")), memberID}
}

// e2eeProblemOf sorts an expected failure. It returns nil for any other error, which the caller passes on.
func e2eeProblemOf(err error) *E2EEProblem {
	if err == nil {
		return nil
	}
	problem := func(reason E2EEReason, message string) *E2EEProblem {
		return &E2EEProblem{Reason: reason, Message: message}
	}
	var known *e2eeReasonError
	var unanswered *e2eeUnanswered
	var appErr *ipc.Error
	paused, _ := vaultPauseState(err)
	switch {
	case errors.As(err, &known):
		found := problem(known.reason, known.cause.Message)
		found.MemberID = known.memberID
		return found
	case errors.As(err, &unanswered):
		return problem(E2EEReasonUnconfirmed, msg.T("The answer of the server was lost, so it is not known whether the change took effect. Try again to find out, and keep both account keys until then."))
	case errors.Is(err, errLockWait) && errors.Is(err, context.DeadlineExceeded):
		return e2eeProblemOf(e2eeFail(E2EEReasonSyncing))
	case paused:
		return problem(E2EEReasonVaultLocked, ipc.NormalizeError(err).Message)
	case e2eeStateOf(err) != "":
		stopped := problem(E2EEReasonStopped, ipc.NormalizeError(err).Message)
		stopped.State = e2eeStateOf(err)
		return stopped
	case errors.Is(err, e2ee.ErrUnsupported):
		return problem(E2EEReasonUpdateRequired, ipc.NormalizeError(e2eeNewerVersion()).Message)
	case errors.Is(err, errE2EENewerVersion):
		return problem(E2EEReasonUpdateRequired, ipc.NormalizeError(err).Message)
	case errors.Is(err, errE2EEConflicts):
		return problem(E2EEReasonConflict, ipc.NormalizeError(err).Message)
	case errors.Is(err, context.DeadlineExceeded):
		return problem(E2EEReasonOffline, msg.T("The server does not answer. Check the connection and try again."))
	case errors.As(err, &appErr) && appErr.Code == ipc.CodeDisconnected:
		return problem(E2EEReasonOffline, appErr.Message)
	}
	return nil
}
