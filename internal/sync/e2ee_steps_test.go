package sync

import (
	"context"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/e2ee"
)

func reasonOfTest(problem *E2EEProblem) E2EEReason {
	if problem == nil {
		return ""
	}
	return problem.Reason
}

// within fails when fn does not return: a step waits for a lock without a limit then.
func within[T any](t *testing.T, what string, fn func() T) T {
	t.Helper()
	done := make(chan T, 1)
	go func() { done <- fn() }()
	select {
	case value := <-done:
		return value
	case <-time.After(5 * time.Second):
		t.Fatalf("%s does not return", what)
		panic("unreachable")
	}
}

// A long sync round must not hold a device step past its time, and a step that waits must not hold up the others.
func TestDeviceStepsDoNotWaitForASyncRound(t *testing.T) {
	instance := newTestInstance(t, true)
	service, ctx := instance.service, context.Background()
	service.engine.opMu.Lock()
	defer service.engine.opMu.Unlock()

	waiting, stop := context.WithCancel(ctx)
	defer stop()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_, _ = service.E2EENewAccountKey(waiting)
	}()
	time.Sleep(20 * time.Millisecond) // lets the other step reach the lock; the right code passes without it
	if problem := within(t, "cancelling while another step waits", func() *E2EEProblem { return must(service.E2EEKeyJoinCancel(ctx)) }); problem != nil {
		t.Fatalf("cancel = %+v", problem)
	}
	if result := within(t, "poll", func() E2EEPairResult { return must(service.E2EEPairPoll(ctx)) }); result.Pairing != nil || result.Problem != nil {
		t.Fatalf("poll = %+v", result)
	}
	stop()
	within(t, "a step whose caller gave up", func() struct{} { <-stopped; return struct{}{} })

	shortSteps(t)
	for name, step := range map[string]func() *E2EEProblem{
		"show":          func() *E2EEProblem { return must(service.E2EEPairShow(ctx, "")).Problem },
		"new key":       func() *E2EEProblem { return must(service.E2EENewAccountKey(ctx)).Problem },
		"replace key":   func() *E2EEProblem { return must(service.E2EEReplaceKey(ctx, "x")) },
		"remove":        func() *E2EEProblem { return must(service.E2EERemoveDevice(ctx, "x", nil, "", true)) },
		"devices":       func() *E2EEProblem { return must(service.E2EEDevices(ctx)).Problem },
		"typed key":     func() *E2EEProblem { return must(service.E2EEKeyJoinCheck(ctx, e2ee.NewAccountKey().Text())).Problem },
		"confirm typed": func() *E2EEProblem { return must(service.E2EEKeyJoinConfirm(ctx, "x", "")).Problem },
	} {
		if got := reasonOfTest(within(t, name, step)); got != E2EEReasonSyncing {
			t.Errorf("%s = %q, want %q", name, got, E2EEReasonSyncing)
		}
	}
}

func shortSteps(t *testing.T) {
	t.Helper()
	pair, change := e2eePairStepTimeout, e2eeChangeTimeout
	e2eePairStepTimeout, e2eeChangeTimeout = 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { e2eePairStepTimeout, e2eeChangeTimeout = pair, change })
}

// Every attempt checks the account, also when the link changed between the look at the members and the change.
func TestChangesStayWithTheirAccount(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	service := w.firstDevice(t).service
	own := must(service.memberPlace(ctx)).e2eeTarget
	for name, target := range map[string]e2eeTarget{"other link": {own.link + "x", own.userID}, "other account": {own.link, "other"}} {
		built := false
		err := service.changeLog(ctx, &target, func(*e2ee.State, *e2ee.Keyring, *e2ee.Device) (e2eeStep, error) {
			built = true
			return e2eeStep{}, nil
		})
		if problem := e2eeProblemOf(err); reasonOfTest(problem) != E2EEReasonCancelled || built {
			t.Errorf("change for the %s = %+v, %v; built %v", name, problem, err, built)
		}
		if _, _, _, err := service.snapshot(ctx, &target); reasonOfTest(e2eeProblemOf(err)) != E2EEReasonCancelled {
			t.Errorf("snapshot of the %s = %v", name, err)
		}
		if err := service.installDevice(ctx, &target, E2EEDevice{Keys: w.first.device, Pin: w.first.pin, Log: w.serverLog(t)}); reasonOfTest(e2eeProblemOf(err)) != E2EEReasonCancelled {
			t.Errorf("install for the %s = %v", name, err)
		}
	}
}

// Time running out does not hide that the device was added, neither to a poll nor to the next flow.
func TestExpiredApprovalReportsAnAddedDevice(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	service := w.firstDevice(t).service
	place := must(service.memberPlace(ctx))
	expired := func(member e2ee.Member, posted bool) {
		service.pairing = &e2eePairing{e2eeTarget: place.e2eeTarget, approver: true, state: E2EEPairFinishing, sent: true, posted: posted, member: member}
	}
	added, absent := place.device.Member("x"), must(e2ee.NewDevice()).Member("y")

	expired(added, true)
	if poll := must(service.E2EEPairPoll(ctx)); poll.Pairing == nil || reasonOfTest(poll.Pairing.Problem) != E2EEReasonAlreadyAdded || poll.Pairing.Problem.MemberID != added.ID() {
		t.Fatalf("poll = %+v", poll.Pairing)
	}
	expired(added, true)
	if next := must(service.E2EEPairShow(ctx, "")); reasonOfTest(next.Problem) != E2EEReasonAlreadyAdded || next.Problem.MemberID != added.ID() || next.Pairing != nil {
		t.Fatalf("next flow = %+v", next.Problem)
	}
	expired(absent, false)
	if poll := must(service.E2EEPairPoll(ctx)); poll.Pairing == nil || reasonOfTest(poll.Pairing.Problem) != E2EEReasonExpired {
		t.Fatalf("poll = %+v", poll.Pairing)
	}
	// The server had the entry and does not show it.
	expired(absent, true)
	if poll := must(service.E2EEPairPoll(ctx)); poll.Pairing == nil || reasonOfTest(poll.Pairing.Problem) != E2EEReasonUnconfirmed || poll.Pairing.Problem.MemberID != absent.ID() {
		t.Fatalf("poll = %+v", poll.Pairing)
	}
	expired(absent, true)
	if next := must(service.E2EEPairShow(ctx, "")); reasonOfTest(next.Problem) != E2EEReasonUnconfirmed || next.Problem.MemberID != absent.ID() {
		t.Fatalf("next flow = %+v", next.Problem)
	}
}

// The keys leave the memory by themselves, and at once when they cannot be used any more.
func TestAccountKeysDoNotStayInMemory(t *testing.T) {
	ctx := context.Background()
	w := newE2EEWorld(t)
	first, joiner := w.firstDevice(t).service, w.newcomer(t).service
	wiped := new(e2ee.AccountKey).Text()
	ttl := e2eeKeyTTL
	t.Cleanup(func() { e2eeKeyTTL = ttl })

	e2eeKeyTTL = 200 * time.Millisecond
	created := must(first.E2EENewAccountKey(ctx))
	checked := must(joiner.E2EEKeyJoinCheck(ctx, w.account.key.Text()))
	if created.Problem != nil || checked.Problem != nil {
		t.Fatalf("new key %+v, typed key %+v", created.Problem, checked.Problem)
	}
	gone := func(service *Service, held func() bool) func() bool {
		return func() bool {
			service.pairMu.Lock()
			defer service.pairMu.Unlock()
			return !held()
		}
	}
	for name, done := range map[string]func() bool{
		"new key":   gone(first, func() bool { return first.newKey != nil }),
		"typed key": gone(joiner, func() bool { return joiner.keyJoin != nil }),
	} {
		for limit := time.Now().Add(5 * time.Second); !done(); time.Sleep(time.Millisecond) {
			if time.Now().After(limit) {
				t.Fatalf("the %s stays in memory", name)
			}
		}
	}

	e2eeKeyTTL = ttl
	checked = must(joiner.E2EEKeyJoinCheck(ctx, w.account.key.Text()))
	key := joiner.keyJoin.key
	replacement := must(first.E2EENewAccountKey(ctx))
	if problem := must(first.E2EEReplaceKey(ctx, replacement.ID)); problem != nil {
		t.Fatalf("replace = %+v", problem)
	}
	if result := must(joiner.E2EEKeyJoinConfirm(ctx, checked.ID, "")); reasonOfTest(result.Problem) != E2EEReasonWrongKey {
		t.Fatalf("confirm = %+v", result.Problem)
	}
	if joiner.keyJoin != nil || key.Text() != wiped {
		t.Fatal("a typed key that is not valid any more stays in memory")
	}
}

// A step that waits for a slow server ends at once when the link changes.
func TestLinkChangeEndsARunningStep(t *testing.T) {
	ctx := context.Background()
	service := newTestInstance(t, true).service
	running, result := make(chan struct{}), make(chan error, 1)
	go func() {
		result <- service.flowStep(ctx, time.Minute, false, func(ctx context.Context) error {
			close(running)
			<-ctx.Done()
			return ctx.Err()
		})
	}()
	<-running
	within(t, "changing the link", func() struct{} {
		service.engine.opMu.Lock()
		defer service.engine.opMu.Unlock()
		service.endFlows()
		return struct{}{}
	})
	if err := within(t, "the step", func() error { return <-result }); reasonOfTest(e2eeProblemOf(err)) != E2EEReasonCancelled {
		t.Fatalf("step = %v", err)
	}
	if err := service.flowStep(ctx, time.Minute, false, func(ctx context.Context) error { return ctx.Err() }); err != nil {
		t.Fatalf("the next step = %v", err)
	}
}
