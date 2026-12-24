package sync

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/e2ee"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// Approving a device. The two devices exchange the messages of internal/e2ee through /auth/e2ee/requests, one request
// at a time on each device. The interface starts a flow, polls it while it waits, and passes on what the user scans,
// types and confirms. A poll only moves messages; nothing is approved without E2EEPairConfirm or the right code from
// the user. A flow lives in memory, because its secrets are worth nothing after a few minutes: ending the app ends it,
// and the user starts again.
//
// The step that counts is durable on the server first, as an entry of the key log, and then in the vault of the new
// device. When the app of the new device ends in between, the account lists a device whose keys are lost. It opens
// nothing and can be removed like any other device; the new device enrols again with fresh keys.

// E2EEPairState is what the interface shows for a flow.
type E2EEPairState string

const (
	// E2EEPairWaiting: the other device has to act; poll.
	E2EEPairWaiting E2EEPairState = "waiting"
	// E2EEPairShowCode: the new device shows Code, which the user types into the approving device; poll.
	E2EEPairShowCode E2EEPairState = "show_code"
	// E2EEPairEnterCode: the user types the code the other device shows; keep polling to notice a cancellation.
	E2EEPairEnterCode E2EEPairState = "enter_code"
	// E2EEPairConfirm: the user of the approving device confirms the device named Label.
	E2EEPairConfirm E2EEPairState = "confirm_device"
	// E2EEPairFinishing: this device's part is decided and still has to reach the server; poll.
	E2EEPairFinishing E2EEPairState = "finishing"
	E2EEPairDone      E2EEPairState = "done"
	E2EEPairFailed    E2EEPairState = "failed"
)

const e2eePairAttempts = 3

// E2EEPairing is a flow as the interface sees it. Code is the only secret in it: on the new device the code to type into
// the approving one, on the approving device, once the new one is a member, the code to type there.
type E2EEPairing struct {
	ID string `json:"id"`
	// Approver is set on the device that is already approved.
	Approver bool          `json:"approver"`
	State    E2EEPairState `json:"state"`
	// Label is the name of the device that is to be, or was, approved; empty until it is verified.
	Label string `json:"label,omitempty"`
	// Fingerprint is a short form of that device's keys. Both devices show it for the user to compare.
	Fingerprint string `json:"fingerprint,omitempty"`
	// NameTaken is set on the approving device when a member already has a name that reads like Label.
	NameTaken    bool         `json:"nameTaken,omitempty"`
	Code         string       `json:"code,omitempty"`
	AttemptsLeft int          `json:"attemptsLeft,omitempty"`
	ExpiresInMS  int64        `json:"expiresInMs"`
	Problem      *E2EEProblem `json:"problem,omitempty"`
}

// E2EEPairResult is the answer of every flow command. Pairing is nil when no flow is open. QRText is set only in the
// answer that starts a flow with a QR code; it must be shown as a QR code and never as a link.
type E2EEPairResult struct {
	Pairing *E2EEPairing `json:"pairing"`
	QRText  string       `json:"qrText,omitempty"`
	Problem *E2EEProblem `json:"problem,omitempty"`
}

type e2eeOutgoing struct {
	step    string
	message []byte
}

// e2eePairing is the flow of this device. pairMu guards it.
type e2eePairing struct {
	id, kind string
	approver bool
	e2eeTarget
	deadline    time.Time
	state       E2EEPairState
	problem     *E2EEProblem
	label, code string
	nameTaken   bool
	attempts    int

	// outgoing is a message the server has not confirmed yet.
	outgoing *e2eeOutgoing
	invite   *e2ee.Invite

	// The new device.
	device *e2ee.Device
	member e2ee.Member
	joiner *e2ee.CodeJoiner
	// pin is authenticated; what is left is to join from it.
	pin *e2ee.Pin

	// The approving device.
	approval *e2ee.CodeApprover
	// sent is set when the approval is decided, posted before the log entry goes to the server, and added once the log
	// holds it. lost means that the flow ends without knowing which it is.
	sent, posted, added, lost bool
}

func (p *e2eePairing) over() bool { return p.state == E2EEPairDone || p.state == E2EEPairFailed }

// finish drops every secret except the code the user still has to read.
func (p *e2eePairing) finish(state E2EEPairState, problem *E2EEProblem) {
	p.state, p.problem = state, problem
	p.outgoing, p.invite, p.device, p.joiner, p.pin, p.approval = nil, nil, nil, nil, nil, nil
	if state == E2EEPairFailed {
		p.code = ""
	}
}

func (p *e2eePairing) view(now time.Time) *E2EEPairing {
	view := &E2EEPairing{ID: p.id, Approver: p.approver, State: p.state, Label: p.label, Code: p.code, Problem: p.problem,
		ExpiresInMS: max(p.deadline.Sub(now), 0).Milliseconds()}
	if p.label != "" {
		view.Fingerprint, view.NameTaken = p.member.Fingerprint(), p.nameTaken
	}
	if p.approver && !p.added {
		view.Code = "" // it tells the new device to trust the account, so the account has to list it first
	}
	if p.state == E2EEPairEnterCode {
		view.AttemptsLeft = e2eePairAttempts - p.attempts
	}
	return view
}

type approvalRequestView struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	State       string `json:"state"`
	Payload     []byte `json:"payload"`
	Offer       []byte `json:"offer"`
	Reveal      []byte `json:"reveal"`
	Reply       []byte `json:"reply"`
	Label       string `json:"label"`
	Name        string `json:"name"`
	Platform    string `json:"platform"`
	Origin      string `json:"origin"`
	CreatedAt   int64  `json:"created_at"`
	ExpiresInMS int64  `json:"expires_in_ms"`
}

const approvalPath = "/auth/e2ee/requests"

// approvalCall sends one request about approvals with the session of the linked account. With an open session it does
// not take engine.opMu, so a long sync round does not hold up a waiting flow.
func (s *Service) approvalCall(ctx context.Context, target e2eeTarget, method, path string, payload, out any) error {
	err := s.approvalCallOnce(ctx, target, method, path, payload, out)
	if errors.Is(err, errSessionUnlinked) {
		// The app signed in again since. Verifying the account states which device the session belongs to.
		if _, err := s.memberPlace(ctx); err != nil {
			return err
		}
		err = s.approvalCallOnce(ctx, target, method, path, payload, out)
	}
	if errors.Is(err, errSessionUnlinked) {
		return e2eeFail(E2EEReasonNotMember)
	}
	return err
}

// errSessionUnlinked: the server knows no device behind this session.
var errSessionUnlinked = errors.New("sync: the session is linked to no device")

func (s *Service) approvalCallOnce(ctx context.Context, target e2eeTarget, method, path string, payload, out any) error {
	secret, err := s.readLinkSecret(ctx)
	if err != nil {
		return err
	}
	config := remoteConfigFromSecret(secret)
	if target.link != "" && remoteConfigKey(config) != target.link {
		return e2eeFail(E2EEReasonCancelled) // the user linked another account meanwhile
	}
	return s.engine.remoteCall(ctx, config, func(ctx context.Context, client *remoteClient) error {
		if target.userID != "" {
			if session := s.engine.cachedSession(config); session != nil && session.userID != target.userID {
				return e2eeFail(E2EEReasonCancelled)
			}
		}
		status, rpcErr, err := client.request(ctx, method, path, payload, out)
		if missingRoute(status, rpcErr) || errors.Is(err, errWebPage) {
			// Only the account itself tells an older server from something in between.
			if _, meErr := client.me(ctx); meErr == nil && !encryptedMode(client.accountMode()) {
				if client.encrypted.Load() {
					return e2eeStopError(E2EEStateDowngraded)
				}
				return e2eeFail(E2EEReasonNotEncrypted)
			}
		}
		if err != nil {
			return err
		}
		switch {
		case status == http.StatusOK:
			return nil
		case status == http.StatusUnauthorized:
			return errSessionExpired
		case status == http.StatusNotFound && rpcErr != nil:
			return e2eeFail(E2EEReasonExpired)
		case status == http.StatusConflict:
			return e2eeFail(E2EEReasonUsed)
		case status == http.StatusTooManyRequests:
			return e2eeFail(E2EEReasonTooManyRequests)
		case status == http.StatusPreconditionFailed:
			return errSessionUnlinked
		}
		return remoteAPIError(status, rpcErr)
	})
}

// e2eeTarget is the account a flow, a new key or a typed key belongs to. Every step checks it again, because the user can
// link another account between two steps, and the server can answer for another one.
type e2eeTarget struct{ link, userID string }

func (t e2eeTarget) check(config RemoteConfig, session *remoteSession) error {
	if remoteConfigKey(config) != t.link || session.userID != t.userID {
		return e2eeFail(E2EEReasonCancelled)
	}
	return nil
}

// e2eePlace is where this device stands in the linked account.
type e2eePlace struct {
	e2eeTarget
	// state, device and pin are set on a member.
	state  *e2ee.State
	device *e2ee.Device
	pin    e2ee.Pin
}

func (p *e2eePlace) member() bool { return p.state != nil }

// place verifies the account and finds out whether this device is a member. A device that never was one, or no longer
// is, may enrol; every other stop of sync is returned as an error.
func (s *Service) place(ctx context.Context) (*e2eePlace, error) {
	place := &e2eePlace{}
	err := s.withLinkedSession(ctx, func(config RemoteConfig, session *remoteSession) error {
		a, ok := session.accountProtocol.(*encryptedAccount)
		if !ok {
			return e2eeFail(E2EEReasonNotEncrypted)
		}
		place.e2eeTarget = e2eeTarget{remoteConfigKey(config), session.userID}
		err := session.verify(ctx, config, session)
		if err == nil {
			place.state, place.device, place.pin = a.device.state, a.device.device, a.device.pin
		}
		if state := e2eeStateOf(err); state == E2EEStateNeedsApproval || state == E2EEStateRemoved || state == E2EEStateSwitchedElsewhere {
			return nil
		}
		return err
	})
	return place, err
}

func (s *Service) memberPlace(ctx context.Context) (*e2eePlace, error) {
	place, err := s.place(ctx)
	if err == nil && !place.member() {
		return nil, e2eeFail(E2EEReasonNotMember)
	}
	return place, err
}

func (s *Service) newcomerPlace(ctx context.Context) (*e2eePlace, error) {
	place, err := s.place(ctx)
	if err == nil && place.member() {
		return nil, e2eeFail(E2EEReasonAlreadyMember)
	}
	return place, err
}

func newApprovalID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

// pairStep runs one command on the flow. Expected failures become problems: of the flow when it cannot go on, of the
// answer otherwise.
//
// needOp is false for the steps that can mostly do without the sync lock; see flowStep.
func (s *Service) pairStep(ctx context.Context, needOp bool, fn func(ctx context.Context) (qrText string, err error)) (E2EEPairResult, error) {
	if err := s.requireDesktop(); err != nil {
		return E2EEPairResult{}, err
	}
	result, ran := E2EEPairResult{}, false
	view := func() {
		if s.pairing != nil {
			result.Pairing = s.pairing.view(time.Now())
		}
	}
	err := s.flowStep(ctx, e2eePairStepTimeout, needOp, func(ctx context.Context) error {
		qrText, err := fn(ctx)
		if errors.Is(err, errNeedOp) {
			return err
		}
		ran, result.QRText = true, qrText
		view()
		return err
	})
	if result.Problem = e2eeProblemOf(err); err != nil && result.Problem == nil {
		return E2EEPairResult{}, err
	}
	if !ran { // the step never got its locks, but the open flow is still there
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if lockContext(ctx, &s.pairMu) == nil {
			view()
			s.pairMu.Unlock()
		}
	}
	return result, nil
}

// startPairing opens a request for a new flow. An open flow has to be cancelled first, so that a second request can
// never take the place of the one the user is looking at.
func (s *Service) startPairing(ctx context.Context, p *e2eePairing, message []byte) error {
	var view approvalRequestView
	request := map[string]any{"id": p.id, "kind": p.kind, "message": message}
	if p.kind == account.E2EERequestCode {
		request["label"] = p.label // the user picks this device from a list; with a QR code only the code leads to it
	}
	if err := s.approvalCall(ctx, p.e2eeTarget, http.MethodPost, approvalPath, request, &view); err != nil {
		return err
	}
	s.openPairing(p, view)
	return nil
}

func (s *Service) openPairing(p *e2eePairing, view approvalRequestView) {
	// The server names the time that is left; it cannot make a request last longer than the protocol allows.
	left := min(time.Duration(max(view.ExpiresInMS, 0))*time.Millisecond, account.E2EERequestTTL)
	p.deadline = time.Now().Add(left)
	if p.state == "" {
		p.state = E2EEPairWaiting
	}
	s.pairing = p
}

func (s *Service) pairingFree(ctx context.Context) error {
	p := s.pairing
	if p == nil || p.over() {
		return nil
	}
	if time.Now().Before(p.deadline.Add(account.E2EERequestGrace)) {
		return e2eeFail(E2EEReasonBusy)
	}
	if err := s.outcome(ctx, p); err != nil {
		return err
	}
	s.pairing = nil
	return p.leftover()
}

// outcome finds out from the key log whether an approval whose answer was lost took effect. Only a yes is certain: the
// server holds a signed entry and can show the state from before it, so an entry that is missing leaves the flow lost. An
// error means that the flow has to stay open, because asking again can still tell.
func (s *Service) outcome(ctx context.Context, p *e2eePairing) error {
	if !p.posted || p.added {
		return nil
	}
	state, _, _, err := s.snapshot(ctx, &p.e2eeTarget)
	if errors.Is(err, errNeedOp) {
		return err
	}
	if err == nil {
		p.added = slices.Contains(memberIDs(state), p.member.ID())
		p.lost = !p.added
		if p.added {
			s.statusChanged(ctx)
		}
		return nil
	}
	if problem := e2eeProblemOf(err); problem != nil {
		switch problem.Reason {
		case E2EEReasonStopped, E2EEReasonCancelled, E2EEReasonUpdateRequired:
			p.lost = true // this device cannot read the log any more
			return nil
		}
	}
	return approvalUnknown(p.member.ID())
}

// leftover is what the user must know about a flow that ends without having finished: the account may hold the device.
func (p *e2eePairing) leftover() error {
	switch {
	case p.added, p.pin != nil: // the approver proves that it added this device before it sends its pin
		err := e2eeFail(E2EEReasonAlreadyAdded).(*e2eeReasonError)
		err.memberID = p.member.ID()
		return err
	case p.posted && p.lost:
		return approvalUnknown(p.member.ID())
	}
	return nil
}

// endFlows ends everything that belongs to the account that was linked until now. The caller holds opMu.
func (s *Service) endFlows() {
	defer s.stepGate.stop()()
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	s.endFlowsLocked()
}

// endFlowsLocked is endFlows for a caller that holds pairMu too.
func (s *Service) endFlowsLocked() {
	if p := s.pairing; p != nil && !p.over() {
		p.lost = !p.added
		err := p.leftover()
		if err == nil {
			err = e2eeFail(E2EEReasonCancelled)
		}
		p.finish(E2EEPairFailed, e2eeProblemOf(err))
	}
	s.dropNewKey()
	s.dropKeyJoin()
	s.dropEnabling()
	s.dropDisabling()
}

// E2EEPairShow starts a flow with a QR code for the other device to scan. Whether this device approves or is approved
// follows from its place in the account. label names this device when it is the new one.
func (s *Service) E2EEPairShow(ctx context.Context, label string) (E2EEPairResult, error) {
	return s.pairStep(ctx, true, func(ctx context.Context) (string, error) {
		if err := s.pairingFree(ctx); err != nil {
			return "", err
		}
		place, err := s.place(ctx)
		if err != nil {
			return "", err
		}
		p := &e2eePairing{e2eeTarget: place.e2eeTarget, approver: place.member(), kind: account.E2EERequestMemberShown}
		if p.id, err = newApprovalID(); err != nil {
			return "", err
		}
		if p.invite, err = e2ee.NewInvite(p.id); err != nil {
			return "", err
		}
		var message []byte
		if !p.approver {
			if err := p.newDevice(label); err != nil {
				return "", err
			}
			p.kind, message = account.E2EERequestJoinerShown, p.invite.Join(p.member)
		}
		text := p.invite.Text()
		if err := s.startPairing(ctx, p, message); err != nil {
			return "", err
		}
		return text, nil
	})
}

func (p *e2eePairing) newDevice(label string) (err error) {
	if p.device, err = e2ee.NewDevice(); err != nil {
		return err
	}
	p.member = p.device.Member(deviceLabel(label))
	p.label = p.member.Label
	return nil
}

// E2EEPairScan answers a scanned QR code of either direction.
func (s *Service) E2EEPairScan(ctx context.Context, text, label string) (E2EEPairResult, error) {
	return s.pairStep(ctx, true, func(ctx context.Context) (string, error) {
		if err := s.pairingFree(ctx); err != nil {
			return "", err
		}
		invite, err := e2ee.ParseInvite(strings.TrimSpace(text))
		if errors.Is(err, e2ee.ErrUnsupported) {
			return "", err
		}
		if err != nil {
			return "", e2eeFail(E2EEReasonInvalidQR)
		}
		place, err := s.place(ctx)
		if err != nil {
			return "", err
		}
		p := &e2eePairing{id: invite.RequestID, invite: invite, e2eeTarget: place.e2eeTarget, approver: place.member()}
		view, err := s.approvalRequest(ctx, p)
		if err != nil {
			return "", err
		}
		if p.kind = view.Kind; (p.kind == account.E2EERequestJoinerShown) != p.approver || p.kind == account.E2EERequestCode {
			return "", e2eeFail(E2EEReasonWrongRole)
		}
		if err := requestProblem(view.State); err != nil {
			return "", err
		}
		if view.State != account.E2EERequestOpen {
			return "", e2eeFail(E2EEReasonUsed)
		}
		if p.approver {
			if err := p.openJoin(view.Payload, place.state); err != nil {
				return "", err
			}
		} else {
			if err := p.newDevice(label); err != nil {
				return "", err
			}
			p.outgoing = &e2eeOutgoing{"join", invite.Join(p.member)}
		}
		s.openPairing(p, *view)
		return "", s.sendOutgoing(ctx, p)
	})
}

// E2EEPairCode starts a flow with short codes. On a new device requestID is empty; the request then waits in the list of
// the approved devices. An approved device names the request the user picked there.
func (s *Service) E2EEPairCode(ctx context.Context, requestID, label string) (E2EEPairResult, error) {
	return s.pairStep(ctx, true, func(ctx context.Context) (string, error) {
		if err := s.pairingFree(ctx); err != nil {
			return "", err
		}
		if requestID == "" {
			place, err := s.newcomerPlace(ctx)
			if err != nil {
				return "", err
			}
			p := &e2eePairing{e2eeTarget: place.e2eeTarget, kind: account.E2EERequestCode}
			if p.id, err = newApprovalID(); err != nil {
				return "", err
			}
			if err := p.newDevice(label); err != nil {
				return "", err
			}
			var commitment []byte
			p.joiner, commitment = e2ee.NewCodeJoiner(p.id, p.member)
			return "", s.startPairing(ctx, p, commitment)
		}
		place, err := s.memberPlace(ctx)
		if err != nil {
			return "", err
		}
		p := &e2eePairing{id: requestID, e2eeTarget: place.e2eeTarget, approver: true, kind: account.E2EERequestCode}
		view, err := s.approvalRequest(ctx, p)
		if err != nil {
			return "", err
		}
		if err := requestProblem(view.State); err != nil {
			return "", err
		}
		if view.Kind != p.kind || view.State != account.E2EERequestOpen {
			return "", e2eeFail(E2EEReasonUsed)
		}
		// The only place that answers a commitment: every answer is a guess for a dishonest server.
		approval, offer, err := e2ee.NewCodeApprover(p.id, view.Payload, place.pin)
		if err != nil {
			return "", pairingError(err)
		}
		p.approval, p.outgoing = approval, &e2eeOutgoing{"offer", offer}
		s.openPairing(p, *view)
		return "", s.sendOutgoing(ctx, p)
	})
}

// E2EEPairPoll moves the open flow on. It also returns the open flow to an interface that was reloaded.
func (s *Service) E2EEPairPoll(ctx context.Context) (E2EEPairResult, error) {
	return s.pairStep(ctx, false, func(ctx context.Context) (string, error) {
		p := s.pairing
		if p == nil || p.over() {
			return "", nil
		}
		return "", s.settle(ctx, p, s.advancePairing(ctx, p))
	})
}

// E2EEPairConfirm approves the device the flow shows. Only the interface calls it, after the user pressed the button. id
// names the flow the user saw, so that a late press cannot confirm another one.
func (s *Service) E2EEPairConfirm(ctx context.Context, id string) (E2EEPairResult, error) {
	return s.pairStep(ctx, true, func(ctx context.Context) (string, error) {
		p := s.pairing
		if p == nil || p.id != id || p.state != E2EEPairConfirm {
			return "", e2eeFail(E2EEReasonNoRequest)
		}
		return "", s.settle(ctx, p, s.approve(ctx, p))
	})
}

// E2EEPairEnterCode takes the code the user read from the other device. On the approving device the right code approves.
func (s *Service) E2EEPairEnterCode(ctx context.Context, id, code string) (E2EEPairResult, error) {
	return s.pairStep(ctx, true, func(ctx context.Context) (string, error) {
		p := s.pairing
		if p == nil || p.id != id || p.state != E2EEPairEnterCode {
			return "", e2eeFail(E2EEReasonNoRequest)
		}
		if p.expired(time.Now()) {
			return "", s.settle(ctx, p, e2eeFail(E2EEReasonExpired))
		}
		if p.approver {
			state, _, _, err := s.snapshot(ctx, &p.e2eeTarget)
			if err != nil {
				return "", s.settle(ctx, p, err)
			}
			member, confirm, err := p.approval.Check(code)
			if err != nil {
				return "", s.settle(ctx, p, p.wrongCode(err))
			}
			if err := p.recognize(member, state); err != nil {
				return "", s.settle(ctx, p, err)
			}
			p.code = confirm
			return "", s.settle(ctx, p, s.approve(ctx, p))
		}
		pin, err := p.joiner.Confirm(code)
		if err != nil {
			return "", s.settle(ctx, p, p.wrongCode(err))
		}
		p.pin, p.state = &pin, E2EEPairFinishing
		return "", s.settle(ctx, p, s.join(ctx, p))
	})
}

func (p *e2eePairing) wrongCode(err error) error {
	if !errors.Is(err, e2ee.ErrPairingCode) {
		return pairingError(err)
	}
	if p.attempts++; p.attempts >= e2eePairAttempts {
		return e2eeFail(E2EEReasonTooManyAttempts)
	}
	return e2eeFail(E2EEReasonWrongCode)
}

// E2EEPairCancel ends the flow and tells the other device. On the approving device this is the refusal. It does not
// undo an approval that is already in the key log: the answer is then E2EEReasonAlreadyAdded with the member to remove.
// While that is not known the flow stays open. id names the flow the user saw: when another one or none is open, nothing
// happens and the answer is E2EEReasonNoRequest. Without an id the open flow ends, whichever it is.
func (s *Service) E2EEPairCancel(ctx context.Context, id string) (E2EEPairResult, error) {
	return s.pairStep(ctx, false, func(ctx context.Context) (string, error) {
		p := s.pairing
		if id != "" && (p == nil || p.id != id) {
			return "", e2eeFail(E2EEReasonNoRequest)
		}
		if p == nil || p.over() {
			s.pairing = nil
			return "", nil
		}
		if err := s.outcome(ctx, p); err != nil {
			return "", err
		}
		left := p.leftover()
		if !p.added && p.pin == nil && s.closeRequest(ctx, p) != nil {
			s.engine.logger.Info("approval request not closed: no open session")
		}
		s.pairing = nil
		return "", left
	})
}

// E2EEPairRefuse refuses a waiting request from the list without opening a flow for it.
func (s *Service) E2EEPairRefuse(ctx context.Context, requestID string) (*E2EEProblem, error) {
	if err := s.requireDesktop(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, e2eePairStepTimeout)
	defer cancel()
	return e2eeResult(s.approvalCall(ctx, e2eeTarget{}, http.MethodDelete, approvalPath+"/"+url.PathEscape(requestID), nil, nil))
}

// closeRequest is a courtesy to the other device; the request expires without it. The only error is errNeedOp.
func (s *Service) closeRequest(ctx context.Context, p *e2eePairing) error {
	err := s.approvalCall(ctx, p.e2eeTarget, http.MethodDelete, approvalPath+"/"+url.PathEscape(p.id), nil, nil)
	if errors.Is(err, errNeedOp) {
		return err
	}
	if err != nil {
		s.engine.logger.Info("approval request not closed", "error", err)
	}
	return nil
}

func e2eeResult(err error) (*E2EEProblem, error) {
	if problem := e2eeProblemOf(err); problem != nil {
		return problem, nil
	}
	return nil, err
}

func (s *Service) approvalRequest(ctx context.Context, p *e2eePairing) (*approvalRequestView, error) {
	var view approvalRequestView
	if err := s.approvalCall(ctx, p.e2eeTarget, http.MethodGet, approvalPath+"/"+url.PathEscape(p.id), nil, &view); err != nil {
		return nil, err
	}
	return &view, nil
}

func requestProblem(state string) error {
	switch state {
	case account.E2EERequestRefused:
		return e2eeFail(E2EEReasonRefused)
	case account.E2EERequestCancelled:
		return e2eeFail(E2EEReasonCancelled)
	case account.E2EERequestExpired:
		return e2eeFail(E2EEReasonExpired)
	}
	return nil
}

// pairingError turns a message that does not verify into the end of the flow.
func pairingError(err error) error {
	if errors.Is(err, e2ee.ErrUnsupported) {
		return err
	}
	return e2eeFail(E2EEReasonNotVerified)
}

// settle decides what an error means for the flow. Problems the user or the network can solve leave it open; after any
// other one it is over, and the other device is told.
func (s *Service) settle(ctx context.Context, p *e2eePairing, err error) error {
	problem := e2eeProblemOf(err)
	if problem == nil {
		return err
	}
	switch problem.Reason {
	case E2EEReasonUnconfirmed:
		return approvalUnknown(p.member.ID())
	case E2EEReasonWrongCode, E2EEReasonOffline, E2EEReasonConflict, E2EEReasonVaultLocked, E2EEReasonStopped, E2EEReasonSyncing:
		return err
	}
	if err := s.outcome(ctx, p); err != nil {
		return err
	}
	left := p.leftover()
	switch {
	case p.pin != nil:
		problem.MemberID = p.member.ID() // what went wrong matters more to the new device
	case left != nil:
		problem = e2eeProblemOf(left)
	}
	if !p.added && problem.Reason != E2EEReasonExpired {
		if err := s.closeRequest(ctx, p); err != nil {
			return err
		}
	}
	p.finish(E2EEPairFailed, problem)
	return nil
}

// expired reports whether the user ran out of time. What was decided in time may still be delivered for a while.
func (p *e2eePairing) expired(now time.Time) bool {
	deadline := p.deadline
	if p.sent || p.pin != nil {
		deadline = deadline.Add(account.E2EERequestGrace)
	}
	return !now.Before(deadline)
}

func (s *Service) sendOutgoing(ctx context.Context, p *e2eePairing) error {
	if p.outgoing == nil {
		return nil
	}
	err := s.approvalCall(ctx, p.e2eeTarget, http.MethodPost, approvalPath+"/"+url.PathEscape(p.id),
		map[string]any{"step": p.outgoing.step, "message": p.outgoing.message}, nil)
	if err != nil {
		return s.settle(ctx, p, err)
	}
	p.outgoing = nil
	if p.added {
		p.finish(E2EEPairDone, nil)
	}
	return nil
}

func (s *Service) advancePairing(ctx context.Context, p *e2eePairing) error {
	if p.pin != nil {
		return s.join(ctx, p)
	}
	if p.expired(time.Now()) {
		return e2eeFail(E2EEReasonExpired)
	}
	if p.approver && p.state == E2EEPairFinishing && p.outgoing == nil {
		return s.approve(ctx, p)
	}
	if err := s.sendOutgoing(ctx, p); err != nil || p.outgoing != nil || p.over() {
		return err
	}
	view, err := s.approvalRequest(ctx, p)
	if err != nil {
		return err
	}
	if err := requestProblem(view.State); err != nil {
		return err
	}
	switch {
	case p.approver && p.kind == account.E2EERequestMemberShown && p.state == E2EEPairWaiting && view.State == account.E2EERequestJoined:
		state, _, _, err := s.snapshot(ctx, &p.e2eeTarget)
		if err != nil {
			return err
		}
		return p.openJoin(view.Payload, state)
	case p.approver && p.kind == account.E2EERequestCode && p.state == E2EEPairWaiting && view.State == account.E2EERequestRevealed:
		if err := p.approval.Receive(view.Reveal); err != nil {
			return pairingError(err)
		}
		p.state = E2EEPairEnterCode
	case !p.approver && p.kind == account.E2EERequestCode && p.state == E2EEPairWaiting && len(view.Offer) > 0:
		reveal, code, err := p.joiner.Accept(view.Offer)
		if err != nil {
			return pairingError(err)
		}
		p.state, p.code, p.outgoing = E2EEPairShowCode, code, &e2eeOutgoing{"reveal", reveal}
		return s.sendOutgoing(ctx, p)
	case !p.approver && p.kind == account.E2EERequestCode && p.state == E2EEPairShowCode && view.State == account.E2EERequestApproved:
		p.state, p.code = E2EEPairEnterCode, ""
	case !p.approver && p.kind != account.E2EERequestCode && view.State == account.E2EERequestApproved:
		pin, err := p.invite.OpenApprove(p.member, view.Reply)
		if err != nil {
			return pairingError(err)
		}
		p.pin, p.state = &pin, E2EEPairFinishing
		return s.join(ctx, p)
	}
	return nil
}

// openJoin reads the new device's keys from its invite message. They are genuine; whether the device is wanted is the
// user's decision.
func (p *e2eePairing) openJoin(message []byte, state *e2ee.State) error {
	member, err := p.invite.OpenJoin(message)
	if err != nil {
		return pairingError(err)
	}
	if err := p.recognize(member, state); err != nil {
		return err
	}
	p.state = E2EEPairConfirm
	return nil
}

// recognize takes over the verified new device if the user can be shown what it is called.
func (p *e2eePairing) recognize(member e2ee.Member, state *e2ee.State) error {
	if !validName(member.Label) {
		return e2eeFail(E2EEReasonInvalidName)
	}
	p.member, p.label = member, member.Label
	p.nameTaken = !slices.Contains(memberIDs(state), member.ID()) && nameTaken(state, member.Label)
	return nil
}

// approve adds the verified device to the key log and sends the new device what it starts from. After a failure the same
// call goes on where it stopped: the log tells whether the entry is already there.
func (s *Service) approve(ctx context.Context, p *e2eePairing) error {
	p.state = E2EEPairFinishing
	if !p.sent {
		if p.expired(time.Now()) {
			return e2eeFail(E2EEReasonExpired)
		}
		view, err := s.approvalRequest(ctx, p)
		if err != nil {
			return err
		}
		if err := requestProblem(view.State); err != nil {
			return err
		}
		if view.State == account.E2EERequestApproved {
			return e2eeFail(E2EEReasonUsed)
		}
		p.sent = true
	}
	if !p.added {
		err := s.changeLog(ctx, &p.e2eeTarget, func(state *e2ee.State, keys *e2ee.Keyring, device *e2ee.Device) (e2eeStep, error) {
			if slices.Contains(memberIDs(state), p.member.ID()) {
				return e2eeStep{}, nil
			}
			change, err := state.Add(device.Signer(), keys, p.member, time.Now().UnixMilli())
			switch {
			case errors.Is(err, e2ee.ErrTooManyMembers):
				return e2eeStep{}, e2eeFail(E2EEReasonTooManyDevices)
			case err != nil:
				return e2eeStep{}, pairingError(err)
			}
			return e2eeStep{change: change, posting: func() { p.posted = true }}, nil
		})
		if err != nil {
			return err
		}
		p.added = true
		s.statusChanged(ctx)
	}
	message := []byte{1} // in the code flow the new device already has the pin and waits for the user
	if p.kind != account.E2EERequestCode {
		_, _, pin, err := s.snapshot(ctx, &p.e2eeTarget)
		if err != nil {
			return err
		}
		message = p.invite.Approve(p.member, pin)
	}
	p.outgoing = &e2eeOutgoing{"approve", message}
	return s.sendOutgoing(ctx, p)
}

// join follows the account from the approver's pin to the server's state, which must list exactly this device's keys,
// and stores the result.
func (s *Service) join(ctx context.Context, p *e2eePairing) error {
	var joined E2EEDevice
	err := s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		if err := p.check(config, session); err != nil {
			return err
		}
		answer, err := a.fetchState(ctx, nil, nil, p.pin.Chain(), int64(p.pin.Version()))
		if errors.Is(err, errE2EEHistory) {
			return e2eeFail(E2EEReasonNotVerified)
		}
		if err != nil {
			return err
		}
		pin, _, err := p.pin.Join(answer.state, p.device, answer.manifests)
		if err != nil {
			return pairingError(err)
		}
		joined = E2EEDevice{Keys: p.device, Pin: pin, Log: answer.log, ResetTokenHash: answer.last.ResetTokenHash}
		return nil
	})
	if err != nil {
		return err
	}
	if err := s.installDevice(ctx, &p.e2eeTarget, joined); err != nil {
		return err
	}
	p.finish(E2EEPairDone, nil)
	s.statusChanged(ctx)
	return nil
}

// statusChanged tells open windows to read the sync status and the device list again.
func (s *Service) statusChanged(ctx context.Context) {
	_ = ipc.Emit(ctx, s.events, ipc.TopicSyncStatus, ipc.SyncStatusEvent{OwnerID: ipc.OwnerID(ctx)})
}
