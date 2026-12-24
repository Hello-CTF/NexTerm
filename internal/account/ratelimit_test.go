package account

import (
	"strconv"
	"testing"
	"time"
)

func testThrottle() (*LoginThrottle, *time.Time) {
	now := time.Unix(1_700_000_000, 0)
	throttle := NewLoginThrottle()
	throttle.now = func() time.Time { return now }
	return throttle, &now
}

func TestLoginThrottleWindowLimit(t *testing.T) {
	throttle, now := testThrottle()
	key := "user:alice"
	for attempt := 0; attempt < loginWindowLimit; attempt++ {
		if !throttle.Allow(key) {
			t.Fatalf("attempt %d blocked", attempt+1)
		}
		*now = now.Add(2 * time.Second)
	}
	if throttle.Allow(key) {
		t.Fatal("6th attempt within window allowed")
	}
	*now = now.Add(loginWindow)
	if !throttle.Allow(key) {
		t.Fatal("attempt blocked after window rollover")
	}
}

func TestLoginThrottleBackoffDoublingAndCap(t *testing.T) {
	throttle, now := testThrottle()
	key := "ip:192.0.2.7"
	expected := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour}
	for round, want := range expected {
		if !throttle.Allow(key) {
			t.Fatalf("round %d blocked before failure", round)
		}
		throttle.RecordFailure(key)
		*now = now.Add(want - time.Second)
		if throttle.Allow(key) {
			t.Fatalf("round %d allowed during backoff", round)
		}
		*now = now.Add(time.Second)
	}
	if !throttle.Allow(key) {
		t.Fatal("blocked beyond cap")
	}
	throttle.RecordFailure(key)
	*now = now.Add(loginBackoffMax)
	if !throttle.Allow(key) {
		t.Fatal("backoff beyond cap still blocked")
	}
}

func TestLoginThrottleKeysIndependentAndSuccessResets(t *testing.T) {
	throttle, now := testThrottle()
	throttle.Allow("user:bob")
	throttle.RecordFailure("user:bob")
	*now = now.Add(loginBackoffBase - time.Second)
	if throttle.Allow("user:bob") {
		t.Fatal("bob not in backoff")
	}
	if !throttle.Allow("ip:192.0.2.8") {
		t.Fatal("unrelated ip key blocked")
	}
	if !throttle.Allow("user:carol") {
		t.Fatal("unrelated user key blocked")
	}
	throttle.RecordSuccess("user:bob")
	if !throttle.Allow("user:bob") {
		t.Fatal("success did not reset guard")
	}
}

func TestLoginThrottleCapacityBoundedAndEvicts(t *testing.T) {
	throttle, now := testThrottle()
	total := loginGuardMaxEntries + 512
	for i := 0; i < total; i++ {
		key := "user:flood-" + strconv.Itoa(i)
		if !throttle.Allow(key) {
			t.Fatalf("key %d blocked", i)
		}
	}
	if len(throttle.entries) > loginGuardMaxEntries {
		t.Fatalf("entries=%d exceed hard cap", len(throttle.entries))
	}

	for i := 0; i < total; i++ {
		key := "user:flood-" + strconv.Itoa(i)
		throttle.Allow(key)
	}
	if len(throttle.entries) > loginGuardMaxEntries {
		t.Fatalf("entries=%d exceed hard cap after re-touch", len(throttle.entries))
	}

	*now = now.Add(loginGuardIdleTTL + time.Minute)
	for i := 0; i < loginGuardMaxEntries; i++ {
		throttle.Allow("user:second-wave-" + strconv.Itoa(i))
	}
	if len(throttle.entries) > loginGuardMaxEntries {
		t.Fatalf("entries=%d exceed hard cap after idle expiry", len(throttle.entries))
	}
	idle := 0
	for _, element := range throttle.entries {
		if now.Sub(element.Value.(*loginGuard).lastSeen) >= loginGuardIdleTTL {
			idle++
		}
	}
	if idle != 0 {
		t.Fatalf("idle entries linger: %d", idle)
	}
}

func testPolicyThrottle(policy ThrottlePolicy) (*LoginThrottle, *time.Time) {
	now := time.Unix(1_700_000_000, 0)
	throttle := NewLoginThrottleWithPolicy(policy)
	throttle.now = func() time.Time { return now }
	return throttle, &now
}

// The per-username bucket counts failures only, tolerates a streak before
// backing off, caps the backoff short, and forgets the streak after a quiet
// period.
func TestLoginUserThrottlePolicyBacksOffWithShortCap(t *testing.T) {
	policy := LoginUserThrottlePolicy
	throttle, now := testPolicyThrottle(policy)
	key := "login-user|alice"
	for i := 0; i < 1000; i++ {
		if !throttle.Allow(key) {
			t.Fatalf("attempt %d without failures refused", i+1)
		}
	}
	if len(throttle.entries) != 0 {
		t.Fatalf("attempts without failures created %d guards", len(throttle.entries))
	}
	for i := 0; i < policy.FreeFailures; i++ {
		if !throttle.Allow(key) {
			t.Fatalf("attempt %d refused within the free streak", i+1)
		}
		throttle.RecordFailure(key)
	}
	if !throttle.Allow(key) {
		t.Fatal("attempt refused right after the free streak")
	}
	throttle.RecordFailure(key)
	if throttle.Allow(key) {
		t.Fatal("failure past the free streak did not back off")
	}
	for i := 0; i < 20; i++ {
		*now = now.Add(policy.BackoffMax)
		if !throttle.Allow(key) {
			t.Fatalf("round %d still refused after the backoff cap", i)
		}
		throttle.RecordFailure(key)
	}
	*now = now.Add(policy.BackoffMax + policy.FailureDecay)
	if !throttle.Allow(key) {
		t.Fatal("attempt refused after the streak decayed")
	}
	throttle.RecordFailure(key)
	if !throttle.Allow(key) {
		t.Fatal("decayed streak still backs off on the first new failure")
	}
}

func TestLoginIPThrottlePolicyAdmitsMoreThanPerCredential(t *testing.T) {
	policy := LoginIPThrottlePolicy
	throttle, now := testPolicyThrottle(policy)
	key := "login-ip|192.0.2.7"
	for i := 0; i < policy.FreeFailures; i++ {
		if !throttle.Allow(key) {
			t.Fatalf("attempt %d refused within the free streak", i+1)
		}
		throttle.RecordFailure(key)
		*now = now.Add(2 * time.Second)
	}
	if !throttle.Allow(key) {
		t.Fatal("attempt refused right after the free streak")
	}
	throttle.RecordFailure(key)
	if throttle.Allow(key) {
		t.Fatal("address past the free streak did not back off")
	}
	*now = now.Add(policy.BackoffBase)
	if !throttle.Allow(key) {
		t.Fatal("address still refused after the first backoff")
	}
}

// A refund gives back one attempt of the window and nothing else: the failure
// streak, a running backoff and other keys stay.
func TestLoginThrottleRefund(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	throttle := NewLoginThrottle()
	throttle.SetNowForTest(func() time.Time { return now })
	for i := range 4 * loginWindowLimit {
		if !throttle.Allow("k") {
			t.Fatalf("refunded attempt %d was refused", i)
		}
		throttle.Refund("k")
	}
	throttle.Refund("k")
	throttle.Refund("unknown")
	for i := range loginWindowLimit {
		if !throttle.Allow("k") {
			t.Fatalf("attempt %d of the full window was refused", i)
		}
	}
	if throttle.Allow("k") {
		t.Fatal("refunds granted more than the window")
	}

	now = now.Add(loginWindow)
	throttle.Allow("k")
	throttle.RecordFailure("k")
	throttle.Refund("k")
	if throttle.Peek("k") {
		t.Fatal("a refund ended the backoff")
	}
	now = now.Add(loginBackoffBase)
	if !throttle.Allow("k") {
		t.Fatal("the first backoff did not end")
	}
	throttle.Refund("k")
	throttle.RecordFailure("k")
	now = now.Add(loginBackoffBase)
	if throttle.Peek("k") {
		t.Fatal("a refund cleared the failure streak: the second backoff must be longer")
	}
}

func TestConfirmThrottle(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	throttle := NewLoginThrottleWithPolicy(ConfirmThrottlePolicy)
	throttle.now = func() time.Time { return now }
	fail := func() {
		t.Helper()
		if wait := throttle.Wait("alice"); wait != 0 || !throttle.Allow("alice") {
			t.Fatalf("refused for %v", wait)
		}
		throttle.RecordFailure("alice")
	}
	for range 4 {
		fail()
	}
	for _, want := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour} {
		fail()
		if wait := throttle.Wait("alice"); wait != want || throttle.Allow("alice") || throttle.Wait("bob") != 0 {
			t.Fatalf("wait = %v, want %v", wait, want)
		}
		now = now.Add(want)
	}
	// A pause below a day gives no new free failures.
	now = now.Add(22 * time.Hour)
	fail()
	if wait := throttle.Wait("alice"); wait != time.Hour {
		t.Fatalf("wait = %v", wait)
	}
	now = now.Add(24 * time.Hour)
	for range 4 {
		fail()
	}
	throttle.RecordSuccess("alice")
	for range 4 {
		fail()
	}

	// Parallel requests whose failures are not counted yet.
	admitted := 0
	for range 50 {
		if throttle.Allow("carol") {
			admitted++
		}
	}
	if admitted != ConfirmThrottlePolicy.WindowLimit || throttle.Wait("carol") != time.Minute {
		t.Fatalf("%d parallel attempts, wait %v", admitted, throttle.Wait("carol"))
	}
}
