package sync

import (
	"context"
	"errors"
	"net/http"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// E2EESwitchAuthority is what the account layer decides about changing the encryption of an account. The server names one
// per request in E2EESession; without one every switch request is refused.
type E2EESwitchAuthority struct {
	// Refusal returns why this account must not turn encryption on, or "". It is asked at the start and at the switch.
	Refusal func(ctx context.Context) (E2EEReason, error)
	// Verify checks the password and the second factor again. It returns the hash the password was compared with, or an
	// expected refusal as a reason.
	Verify func(ctx context.Context, password, code string) (passwordHash string, refused E2EEReason, err error)
	// VerifyPassword is Verify without the second factor.
	VerifyPassword func(ctx context.Context, password string) (passwordHash string, refused E2EEReason, err error)
	// Exclusive runs the switch in order with sign-ins and other revocations.
	Exclusive func(fn func() error) error
	// Began and Cancelled are called after an operation was begun or cancelled, for the audit log.
	Began     func(disable bool)
	Cancelled func(disable bool)
	// Switched is called after the switch was committed, without locks and before the answer.
	Switched func(E2EESwitched)
	// Stop ends all work of the account on the server and fails when something is still running.
	Stop func(ctx context.Context) error
	// Audit records a step of dealing with the readable server data, without content.
	Audit func(kind string, detail map[string]any)
}

// E2EESwitched says what a switch did beside the data.
type E2EESwitched struct {
	Enabled       bool
	EndedSessions []string
	Tokens, Links int64
	Objects       int64
	Skipped       int
}

type E2EESwitchStatusRequest struct {
	Protocol    int    `json:"protocol"`
	OperationID string `json:"operation_id,omitempty"`
}

type E2EESwitchStatusResponse struct {
	Protocol int `json:"protocol"`
	// Mode is ordinary, enabling, active or disabling.
	Mode string `json:"mode"`
	// Own is set when the running or finished operation is the one the request named.
	Own        bool  `json:"own"`
	Generation int64 `json:"generation"`
	Staged     int64 `json:"staged"`
	Sources    int64 `json:"sources"`
	// Unexpected counts objects in the old format that arrived after the account was encrypted.
	Unexpected int64 `json:"unexpected,omitempty"`
	UpdatedAt  int64 `json:"updated_at"`
	// Refusal is why this account cannot turn encryption on, or empty.
	Refusal E2EEReason `json:"refusal,omitempty"`
}

type E2EESwitchBeginRequest struct {
	Protocol int `json:"protocol"`
	// OperationID is a random value of the device that switches. It resumes the operation and is not told to others.
	OperationID string `json:"operation_id"`
	// Disable turns encryption off.
	Disable bool `json:"disable,omitempty"`
	// DiscardUnexpected is the number of unexpected objects the user agreed to delete.
	DiscardUnexpected int64  `json:"discard_unexpected,omitempty"`
	Password          string `json:"password"`
	// Code is the second factor of an account that has one.
	Code string `json:"code,omitempty"`
}

type E2EESwitchBeginResponse struct {
	Protocol   int   `json:"protocol"`
	Generation int64 `json:"generation"`
}

// E2EESwitchStageRequest uploads a batch. Restart asks for an empty generation instead and carries nothing else.
type E2EESwitchStageRequest struct {
	Protocol    int          `json:"protocol"`
	OperationID string       `json:"operation_id"`
	Restart     bool         `json:"restart,omitempty"`
	Generation  int64        `json:"generation"`
	Objects     []WireObject `json:"objects,omitempty"`
	Deletes     []string     `json:"deletes,omitempty"`
}

type E2EESwitchStageResponse struct {
	Protocol   int   `json:"protocol"`
	Generation int64 `json:"generation"`
}

type E2EESwitchCommitRequest struct {
	Protocol       int      `json:"protocol"`
	OperationID    string   `json:"operation_id"`
	Generation     int64    `json:"generation"`
	KnownHead      string   `json:"known_head"`
	Skipped        []string `json:"skipped,omitempty"`
	Entry          []byte   `json:"entry"`
	Manifest       []byte   `json:"manifest"`
	ResetTokenHash string   `json:"reset_token_hash"`
}

// E2EESwitchDisableRequest is the switch back to an ordinary account. The envelopes wrap its new data key with Password.
type E2EESwitchDisableRequest struct {
	Protocol    int    `json:"protocol"`
	OperationID string `json:"operation_id"`
	// Generation is the run that made the copy, and CopyHash the plainCopyHash of that copy.
	Generation       int64    `json:"generation"`
	CopyHash         []byte   `json:"copy_hash"`
	ManifestVersion  int64    `json:"manifest_version"`
	Skipped          []string `json:"skipped,omitempty"`
	Entry            []byte   `json:"entry"`
	Password         string   `json:"password"`
	DEKEnvelope      []byte   `json:"dek_envelope"`
	KDFSalt          []byte   `json:"kdf_salt"`
	KDFParams        string   `json:"kdf_params"`
	RecoveryEnvelope []byte   `json:"recovery_envelope"`
	RecoveryHash     string   `json:"recovery_hash"`
}

type E2EESwitchCommitResponse struct {
	Protocol int `json:"protocol"`
}

type E2EESwitchCancelResponse struct {
	Protocol  int    `json:"protocol"`
	Cancelled bool   `json:"cancelled"`
	Mode      string `json:"mode"`
}

const (
	e2eeSwitchStatusPath  = "switch/status"
	e2eeSwitchBeginPath   = "switch/begin"
	e2eeSwitchStagePath   = "switch/stage"
	e2eeSwitchCommitPath  = "switch/commit"
	e2eeSwitchDisablePath = "switch/disable"
	e2eeSwitchCancelPath  = "switch/cancel"
)

func (h *ObjectHandler) switchFailed(w http.ResponseWriter, action, userID string, err error) {
	var refused *ipc.Error
	if errors.As(err, &refused) {
		if detail, ok := refused.Detail.(e2eeSwitchRefusal); ok && detail.Reason == E2EEReasonSwitchMoved {
			h.logger.Info("encryption switch not done: the account moved", "user", userID)
			writeSyncError(w, http.StatusConflict, err)
			return
		}
	}
	h.e2eeFailed(w, "switch "+action, userID, err)
}

func validOperation(id string) bool { return len(id) >= 16 && len(id) <= 128 }

func (h *ObjectHandler) serveE2EESwitch(w http.ResponseWriter, r *http.Request, userID, action string) {
	session := e2eeSessionFrom(r.Context())
	if session.Switch == nil || session.ID == "" {
		http.NotFound(w, r)
		return
	}
	switch action {
	case e2eeSwitchStatusPath:
		h.serveSwitchStatus(w, r, userID, session)
	case e2eeSwitchBeginPath:
		h.serveSwitchBegin(w, r, userID, session)
	case e2eeSwitchStagePath:
		h.serveSwitchStage(w, r, userID, session)
	case e2eeSwitchCommitPath:
		h.serveSwitchCommit(w, r, userID, session)
	case e2eeSwitchDisablePath:
		h.serveSwitchDisable(w, r, userID, session)
	case e2eeSwitchCancelPath:
		h.serveSwitchCancel(w, r, userID, session)
	default:
		http.NotFound(w, r)
	}
}

func (h *ObjectHandler) serveSwitchStatus(w http.ResponseWriter, r *http.Request, userID string, session E2EESession) {
	var request E2EESwitchStatusRequest
	if !decodeSyncRequest(w, r, &request) || !e2eeProtocolOK(w, request.Protocol) {
		return
	}
	status, err := h.e2ee.switchStatus(r.Context(), userID)
	refusal := E2EEReason("")
	if err == nil {
		refusal, err = session.Switch.Refusal(r.Context())
	}
	if err != nil {
		h.switchFailed(w, "status", userID, err)
		return
	}
	writeSyncJSON(w, http.StatusOK, E2EESwitchStatusResponse{Protocol: E2EEProtocolVersion, Mode: string(status.Mode),
		Own:        request.OperationID != "" && request.OperationID == status.Operation,
		Generation: status.Generation, Staged: status.Staged, Sources: status.Sources, Unexpected: status.Unexpected, UpdatedAt: status.UpdatedAt, Refusal: refusal})
}

func (h *ObjectHandler) serveSwitchBegin(w http.ResponseWriter, r *http.Request, userID string, session E2EESession) {
	var request E2EESwitchBeginRequest
	if !decodeSyncRequest(w, r, &request) || !e2eeProtocolOK(w, request.Protocol) {
		return
	}
	generation, err := func() (int64, error) {
		if !validOperation(request.OperationID) {
			return 0, e2eeInvalid("operation id")
		}
		if !request.Disable { // turning it off stays possible when the operator no longer allows turning it on
			if refusal, err := session.Switch.Refusal(r.Context()); err != nil || refusal != "" {
				return 0, orRefused(err, refusal)
			}
		} else if err := h.e2ee.requireMember(r.Context(), userID, session.ID); err != nil {
			return 0, err
		}
		if _, refusal, err := session.Switch.Verify(r.Context(), request.Password, request.Code); err != nil || refusal != "" {
			return 0, orRefused(err, refusal)
		}
		if request.Disable {
			return 0, h.e2ee.beginDisable(r.Context(), userID, request.OperationID, request.DiscardUnexpected)
		}
		return h.e2ee.beginEnable(r.Context(), userID, request.OperationID)
	}()
	if err != nil {
		h.switchFailed(w, "begin", userID, err)
		return
	}
	h.logger.Info("encryption switch began", "user", userID, "disable", request.Disable, "generation", generation)
	session.Switch.Began(request.Disable)
	if request.Disable {
		notifyHeadChanged(userID) // every device shows that its changes are refused
	}
	writeSyncJSON(w, http.StatusOK, E2EESwitchBeginResponse{Protocol: E2EEProtocolVersion, Generation: generation})
}

func orRefused(err error, reason E2EEReason) error {
	if err != nil {
		return err
	}
	return switchRefused(reason)
}

func (h *ObjectHandler) serveSwitchStage(w http.ResponseWriter, r *http.Request, userID string, session E2EESession) {
	var request E2EESwitchStageRequest
	if !decodeSyncRequest(w, r, &request) || !e2eeProtocolOK(w, request.Protocol) {
		return
	}
	generation, err := request.Generation, h.e2ee.requireMember(r.Context(), userID, session.ID)
	if err != nil {
		h.switchFailed(w, "stage", userID, err)
		return
	}
	if request.Restart {
		generation, err = h.e2ee.restartStaging(r.Context(), userID, request.OperationID)
	} else {
		err = h.e2ee.stage(r.Context(), userID, request.OperationID, request.Generation, request.Objects, request.Deletes)
	}
	if err != nil {
		h.switchFailed(w, "stage", userID, err)
		return
	}
	writeSyncJSON(w, http.StatusOK, E2EESwitchStageResponse{Protocol: E2EEProtocolVersion, Generation: generation})
}

func (h *ObjectHandler) serveSwitchCommit(w http.ResponseWriter, r *http.Request, userID string, session E2EESession) {
	var request E2EESwitchCommitRequest
	if !decodeSyncRequest(w, r, &request) || !e2eeProtocolOK(w, request.Protocol) {
		return
	}
	// The client may go away while the switch runs. It is finished then, and the client finds that out.
	ctx := context.WithoutCancel(r.Context())
	enable := e2eeEnable{Operation: request.OperationID, Generation: request.Generation, KnownHead: request.KnownHead,
		Skipped: request.Skipped, Entry: request.Entry, Manifest: request.Manifest, ResetTokenHash: request.ResetTokenHash, SessionID: session.ID}
	// Exclusive holds up the whole server, so a request that cannot succeed is refused before it.
	_, _, err := checkEnable(enable)
	if err == nil {
		err = h.e2ee.ready(ctx, userID, request.OperationID, request.Generation)
	}
	if err != nil {
		h.switchFailed(w, "commit", userID, err)
		return
	}
	var result e2eeSwitched
	err = session.Switch.Exclusive(func() (err error) {
		status, err := h.e2ee.switchStatus(ctx, userID)
		if err != nil {
			return err
		}
		if status.Mode == account.E2EEEnabling {
			if refusal, err := session.Switch.Refusal(ctx); err != nil || refusal != "" {
				return orRefused(err, refusal)
			}
		}
		result, err = h.e2ee.enable(ctx, userID, enable)
		return err
	})
	if err != nil {
		h.switchFailed(w, "commit", userID, err)
		return
	}
	if !result.Repeated {
		h.logger.Info("end-to-end encryption turned on", "user", userID, "objects", result.Objects, "skipped", len(request.Skipped))
		notifyHeadChanged(userID)
		session.Switch.Switched(E2EESwitched{Enabled: true, EndedSessions: result.Ended, Tokens: result.Tokens, Links: result.Links,
			Objects: result.Objects, Skipped: len(request.Skipped)})
	}
	// The next start goes on with what is left after a failure.
	if err := h.e2ee.dropOrdinaryObjects(ctx, userID); err != nil {
		h.logger.Warn("delete the replaced sync objects", "user", userID, "error", err)
	}
	_ = ipc.Emit(ctx, h.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: userID})
	writeSyncJSON(w, http.StatusOK, E2EESwitchCommitResponse{Protocol: E2EEProtocolVersion})
}

func (h *ObjectHandler) serveSwitchDisable(w http.ResponseWriter, r *http.Request, userID string, session E2EESession) {
	var request E2EESwitchDisableRequest
	if !decodeSyncRequest(w, r, &request) || !e2eeProtocolOK(w, request.Protocol) {
		return
	}
	err := h.e2ee.ready(r.Context(), userID, request.OperationID, request.Generation)
	if err == nil {
		err = h.e2ee.requireMember(r.Context(), userID, session.ID)
	}
	if err != nil {
		h.switchFailed(w, "disable", userID, err)
		return
	}
	// The password matters because it wraps the new data key; the second factor was checked at the start.
	hash, refusal, err := session.Switch.VerifyPassword(r.Context(), request.Password)
	if err != nil || refusal != "" {
		h.switchFailed(w, "disable", userID, orRefused(err, refusal))
		return
	}
	ctx := context.WithoutCancel(r.Context())
	var result e2eeSwitched
	err = session.Switch.Exclusive(func() (err error) {
		// Again: a removal of the device may have come in between.
		if err := h.e2ee.requireMember(ctx, userID, session.ID); err != nil {
			return err
		}
		result, err = h.e2ee.disable(ctx, userID, e2eeDisable{Operation: request.OperationID, Run: request.Generation, CopyHash: request.CopyHash, ManifestVersion: request.ManifestVersion, Skipped: request.Skipped,
			Entry: request.Entry, PasswordHash: hash, Envelopes: &vault.UserDEKEnvelopes{DEKEnvelope: request.DEKEnvelope, KDFSalt: request.KDFSalt,
				KDFParams: request.KDFParams, RecoveryEnvelope: request.RecoveryEnvelope, RecoveryHash: request.RecoveryHash}})
		return err
	})
	if err != nil {
		h.switchFailed(w, "disable", userID, err)
		return
	}
	if !result.Repeated {
		h.logger.Info("end-to-end encryption turned off", "user", userID, "objects", result.Objects, "skipped", len(request.Skipped))
		notifyHeadChanged(userID)
		session.Switch.Switched(E2EESwitched{Objects: result.Objects, Skipped: len(request.Skipped)})
	}
	_ = ipc.Emit(ctx, h.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: userID})
	writeSyncJSON(w, http.StatusOK, E2EESwitchCommitResponse{Protocol: E2EEProtocolVersion})
}

func (h *ObjectHandler) serveSwitchCancel(w http.ResponseWriter, r *http.Request, userID string, session E2EESession) {
	var request E2EESwitchStatusRequest
	if !decodeSyncRequest(w, r, &request) || !e2eeProtocolOK(w, request.Protocol) {
		return
	}
	operation := request.OperationID
	if !validOperation(operation) {
		operation = "" // most callers name none
	}
	cancelled, mode, err := h.e2ee.cancelSwitch(r.Context(), userID, operation)
	if err != nil {
		h.switchFailed(w, "cancel", userID, err)
		return
	}
	if cancelled {
		h.logger.Info("encryption switch cancelled", "user", userID)
		session.Switch.Cancelled(mode.Encrypted())
		notifyHeadChanged(userID)
		if err := h.e2ee.dropOrdinaryObjects(context.WithoutCancel(r.Context()), userID); err != nil {
			h.logger.Warn("delete the copy of a cancelled switch", "user", userID, "error", err)
		}
	}
	writeSyncJSON(w, http.StatusOK, E2EESwitchCancelResponse{Protocol: E2EEProtocolVersion, Cancelled: cancelled, Mode: string(mode)})
}

// ResumeE2EECleanups deletes the replaced ordinary objects a crash left behind after a switch. Call it once at the start.
func (h *ObjectHandler) ResumeE2EECleanups(ctx context.Context) error {
	userIDs, err := h.e2ee.pendingCleanups(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, userID := range userIDs {
		errs = append(errs, h.e2ee.dropOrdinaryObjects(ctx, userID))
	}
	if h.workspace != nil {
		userIDs, err := h.workspace.unfinished(ctx)
		errs = append(errs, err)
		for _, userID := range userIDs {
			h.run(userID)
		}
	}
	return errors.Join(errs...)
}
