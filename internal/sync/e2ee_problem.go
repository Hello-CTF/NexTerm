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

	// The reasons below belong to turning encryption on or off.

	// E2EEReasonForbidden: the operator of the server does not allow turning it on. E2EEReasonPlatformAccount: the account
	// belongs to the platform and has no password. E2EEReasonPasswordReset: a password reset has to be completed first.
	E2EEReasonForbidden       E2EEReason = "forbidden_by_operator"
	E2EEReasonPlatformAccount E2EEReason = "platform_account"
	E2EEReasonPasswordReset   E2EEReason = "password_reset"
	E2EEReasonWrongPassword   E2EEReason = "wrong_password"
	// E2EEReasonCodeRequired: the account has a second factor and the call named no code.
	E2EEReasonCodeRequired       E2EEReason = "two_factor_code_required"
	E2EEReasonWrongTwoFactorCode E2EEReason = "wrong_two_factor_code"
	// E2EEReasonThrottled: too many wrong passwords or codes; the user has to wait.
	E2EEReasonThrottled E2EEReason = "throttled"
	// E2EEReasonSwitchBusy: another device runs a switch. Any device may cancel it.
	E2EEReasonSwitchBusy E2EEReason = "switch_busy"
	// E2EEReasonSwitchExpired: the server no longer knows the attempt, because somebody cancelled it or it was idle for days.
	E2EEReasonSwitchExpired E2EEReason = "switch_expired"
	// E2EEReasonSwitchMoved: another device changed the account in the moment of the switch, and nothing was switched.
	E2EEReasonSwitchMoved E2EEReason = "switch_moved"
	E2EEReasonAlreadyOn   E2EEReason = "already_on"
	// E2EEReasonUnreadableObjects: objects on the server cannot be opened. The result lists them; the user repairs them,
	// updates the app, or gives each of them up.
	E2EEReasonUnreadableObjects E2EEReason = "unreadable_objects"
	// E2EEReasonServerOutdated: the server does not know how to turn end-to-end encryption on or off.
	E2EEReasonServerOutdated E2EEReason = "server_outdated"
	// E2EEReasonSignInAgain: the session is older than the server's knowledge of encryption, and the saved password alone
	// cannot replace it. The user signs in again in the sync settings and repeats the step.
	E2EEReasonSignInAgain E2EEReason = "sign_in_again"
	// E2EEReasonKeyNotConfirmed: the user has not typed back the asked parts of the new key, or typed them wrongly.
	E2EEReasonKeyNotConfirmed E2EEReason = "key_not_confirmed"
	// E2EEReasonSwitchRunning: this device is turning encryption on or off right now.
	E2EEReasonSwitchRunning E2EEReason = "switch_running"

	// E2EEReasonUnexpectedObjects: the server holds objects in the old format that arrived after the account was encrypted.
	// E2EEDisableCheckResult.Unexpected is their number; the start needs the user's agreement to delete them.
	E2EEReasonUnexpectedObjects E2EEReason = "unexpected_objects"
	// E2EEReasonAccountKeyNeeded: an earlier attempt was given up and is continued, so the user has to enter the account key.
	E2EEReasonAccountKeyNeeded E2EEReason = "account_key_needed"
	// E2EEReasonKeyStored: a confirmed account key is already stored for the start.
	E2EEReasonKeyStored E2EEReason = "key_stored"
	// E2EEReasonSwitchedByOther: encryption is off, but by another request than the one of this run.
	E2EEReasonSwitchedByOther E2EEReason = "switched_by_other"
	// E2EEReasonCopyDamaged: encryption is off, but the server does not return the copy this device made.
	E2EEReasonCopyDamaged E2EEReason = "copy_damaged"
	// E2EEReasonWorkspaceChanged: the server data is not the one the user confirmed. Read the inventory again.
	E2EEReasonWorkspaceChanged E2EEReason = "workspace_changed"
	// E2EEReasonWorkspaceOpen: items have no decision yet, or the server holds data this version does not know.
	E2EEReasonWorkspaceOpen E2EEReason = "workspace_open"
	// E2EEReasonWorkspaceInUse: something still runs for the account on the server, so nothing was deleted.
	E2EEReasonWorkspaceInUse E2EEReason = "workspace_in_use"
	// E2EEReasonWorkspaceDeleting: the deletion runs; decisions wait until it is done.
	E2EEReasonWorkspaceDeleting E2EEReason = "workspace_deleting"
	// E2EEReasonWorkspaceUnexpected: the server sent something that does not belong to the data this device asked for.
	// Nothing of that page was copied.
	E2EEReasonWorkspaceUnexpected E2EEReason = "workspace_unexpected"
	// E2EEReasonWorkspaceFileExists: the target of an export exists. The result suggests another path.
	E2EEReasonWorkspaceFileExists E2EEReason = "workspace_file_exists"

	// The reasons below belong to the decisions of the user about a stopped account.

	// E2EEReasonAccountChanged: another account is linked than the one the user decided about.
	E2EEReasonAccountChanged E2EEReason = "account_changed"
	// E2EEReasonNoKeys: this device remembers nothing about the account, so there is nothing to forget or to try.
	E2EEReasonNoKeys E2EEReason = "no_keys"
	// E2EEReasonOtherKeys: the server's account does not continue what the kept keys have seen.
	E2EEReasonOtherKeys E2EEReason = "other_keys"
	// E2EEReasonStillEncrypted: nobody turned encryption off, or the server has not finished doing it.
	E2EEReasonStillEncrypted E2EEReason = "still_encrypted"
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
	// RetryAfter is the number of seconds to wait after E2EEReasonThrottled and, for a password reset, E2EEReasonTooManyRequests; 0 when the server did not say.
	RetryAfter int `json:"retryAfter,omitempty"`
}

// e2eeReasonError carries a reason to the edge of the service.
type e2eeReasonError struct {
	reason     E2EEReason
	cause      *ipc.Error
	memberID   string
	retryAfter int
}

func (e *e2eeReasonError) Error() string { return e.cause.Error() }
func (e *e2eeReasonError) Unwrap() error { return e.cause }

// ThrottledText names the time to wait; 0 seconds means that it is not known.
func ThrottledText(seconds int) string {
	switch {
	case seconds <= 0:
		return msg.T("Too many attempts; try again later")
	case seconds > 120:
		return msg.Sprintf("Too many attempts. Try again in %d min.", (seconds+59)/60)
	}
	return msg.Sprintf("Too many attempts. Try again in %d s.", seconds)
}

func e2eeThrottled(reason E2EEReason, seconds int) *e2eeReasonError {
	return &e2eeReasonError{reason: reason, cause: ipc.NewError(ipc.CodeForbidden, ThrottledText(seconds)), retryAfter: max(seconds, 0)}
}

// retryAfter reads the seconds to wait from a refusal of the server, or 0.
func retryAfter(refused *ipc.Error) int {
	if refused == nil {
		return 0
	}
	detail, _ := refused.Detail.(map[string]any)
	seconds, _ := detail["retry_after"].(float64)
	return int(max(0, min(seconds, 1e6)))
}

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
	case E2EEReasonForbidden:
		text = msg.T("The operator of this server does not allow turning on end-to-end encryption.")
	case E2EEReasonPlatformAccount:
		text = msg.T("This account is managed by the platform the server runs on and has no password of its own, so it cannot use end-to-end encryption.")
	case E2EEReasonPasswordReset:
		text = msg.T("The password of this account has to be reset first.")
	case E2EEReasonWrongPassword:
		text = msg.T("Incorrect current password")
	case E2EEReasonCodeRequired:
		text = msg.T("Enter the two-factor code of this account.")
	case E2EEReasonWrongTwoFactorCode:
		text = msg.T("The two-factor code is not correct.")
	case E2EEReasonThrottled:
		return e2eeThrottled(reason, 0)
	case E2EEReasonSwitchBusy:
		text = msg.T("Another device is changing the end-to-end encryption of this account right now. Finish it there, or cancel it on any device.")
	case E2EEReasonSwitchExpired:
		text = msg.T("This attempt was cancelled or has expired, so the server did not change the encryption of the account. Start again.")
	case E2EEReasonSwitchMoved:
		text = msg.T("Another device changed the account at the same moment, so the server did not change its encryption. Nothing was lost. Try again.")
	case E2EEReasonAlreadyOn:
		text = msg.T("End-to-end encryption is already turned on for this account")
	case E2EEReasonUnreadableObjects:
		text = msg.T("Some data on the server cannot be read by this device, so the encryption of the account was not changed. Update NexTerm, repair the data, or give up each item in the list.")
	case E2EEReasonServerOutdated:
		text = msg.T("This server cannot turn end-to-end encryption on or off. Update NexTerm on the server.")
	case E2EEReasonSignInAgain:
		text = msg.T("This device signed in before the server was updated. Sign in again in the sync settings, then repeat this step.")
	case E2EEReasonKeyNotConfirmed:
		text = msg.T("The typed parts do not match the new account key. Check the key you saved.")
	case E2EEReasonSwitchRunning:
		text = msg.T("This device is already changing the end-to-end encryption of the account.")
	case E2EEReasonUnexpectedObjects:
		text = msg.T("The server holds changes that an older version of the app or the server stored without end-to-end encryption. Turning encryption off would delete them. Check again to see their number.")
	case E2EEReasonAccountKeyNeeded:
		text = msg.T("Enter the account key you saved in the earlier attempt. If you no longer have it, remove the encryption keys from this device and start again.")
	case E2EEReasonKeyStored:
		text = msg.T("The account key you confirmed is already stored for turning on encryption. Start with it, or cancel to create a new one.")
	case E2EEReasonSwitchedByOther:
		text = msg.T("End-to-end encryption was turned off by another request than this one. The recovery key you just saved may not belong to the account. Confirm the change on this device, then create a new recovery key.")
	case E2EEReasonCopyDamaged:
		text = msg.T("End-to-end encryption is off, but the server does not return the data as this device uploaded it. This device keeps its keys. The server keeps the encrypted data for 7 days, or until encryption is turned on again. Until this is solved, do not turn it on and do not remove any device.")
	case E2EEReasonWorkspaceChanged:
		text = msg.T("The data on the server has changed since you checked it. Nothing was deleted. Check it again.")
	case E2EEReasonWorkspaceOpen:
		text = msg.T("Some data on the server is neither transferred, exported nor given up. Nothing was deleted.")
	case E2EEReasonWorkspaceInUse:
		text = msg.T("Something is still running for this account on the server. Nothing was deleted. Try again later.")
	case E2EEReasonWorkspaceUnexpected:
		text = msg.T("The server sent something that does not belong to the data this device asked for. Nothing of it was copied. If this version of NexTerm is older than the server, update it. Otherwise ask who operates the server.")
	case E2EEReasonWorkspaceFileExists:
		text = msg.T("A file with this name exists already. It may hold data you saved before, so it was not replaced. Choose another name.")
	case E2EEReasonWorkspaceDeleting:
		text = msg.T("The server is still deleting the data you confirmed")
	case E2EEReasonAccountChanged:
		text = msg.T("Another account is linked now, so nothing was changed. Check the account and decide again.")
	case E2EEReasonNoKeys:
		code, text = ipc.CodeNotFound, msg.T("This device holds no encryption keys for this account")
	case E2EEReasonOtherKeys:
		text = msg.T("The account on this server does not match the encryption keys kept on this device. Nothing was changed.")
	case E2EEReasonStillEncrypted:
		text = msg.T("End-to-end encryption is still turned on for this account")
	}
	return &e2eeReasonError{reason: reason, cause: ipc.NewError(code, text)}
}

// e2eeFailBecause is e2eeFail with the cause for the log.
func e2eeFailBecause(reason E2EEReason, cause error) error {
	failed := e2eeFail(reason)
	var refused *e2eeReasonError
	if errors.As(failed, &refused) {
		code, text := ipc.CodeForbidden, failed.Error()
		var shown *ipc.Error
		if errors.As(refused.cause, &shown) {
			code, text = shown.Code, shown.Message
		}
		refused.cause = ipc.WrapError(code, text, cause)
	}
	return failed
}

// approvalUnknown is E2EEReasonUnconfirmed for a device that may have been added.
func approvalUnknown(memberID string) error {
	return &e2eeReasonError{reason: E2EEReasonUnconfirmed, cause: ipc.NewError(ipc.CodeDisconnected,
		msg.T("It is not known whether the new device was added. Check the device list of that account, and remove the device there if you do not want it. A server can also hide it from the list: replacing the account key shuts such a device out of new data.")), memberID: memberID}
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
		found.MemberID, found.RetryAfter, found.State = known.memberID, known.retryAfter, e2eeStateOf(err)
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
