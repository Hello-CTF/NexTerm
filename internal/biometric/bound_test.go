package biometric

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// fakeHost behaves like the Android host: a prompt releases exactly one operation.
type fakeHost struct {
	status     boundStatus
	statusErr  error
	sealed     string
	legacy     string
	promptErr  error
	sealErr    error
	openErr    error
	removeErr  error
	legacyFail error
	calls      []string
	next       int64
	released   int64
	// readBeforePrompt records a read of the old copy that no prompt preceded.
	readBeforePrompt bool
	verified         bool
}

func (h *fakeHost) Status() (boundStatus, error) {
	status := h.status
	status.Sealed = h.sealed != ""
	status.Legacy = h.legacy != ""
	return status, h.statusErr
}

func (h *fakeHost) Prompt(purpose boundPurpose, mode boundMode) (int64, error) {
	h.calls = append(h.calls, "prompt "+string(purpose)+" "+string(mode))
	if h.promptErr != nil {
		return 0, h.promptErr
	}
	h.next++
	h.released = h.next
	h.verified = true
	return h.next, nil
}

func (h *fakeHost) use(prompt int64) error {
	if prompt == 0 || prompt != h.released {
		return &hostError{Code: "system"}
	}
	h.released = 0
	return nil
}

func (h *fakeHost) Seal(prompt int64, value string) error {
	if err := errors.Join(h.use(prompt), h.sealErr); err != nil {
		return err
	}
	h.sealed = value
	h.status.Mode = h.status.mode()
	return nil
}

func (h *fakeHost) Open(prompt int64) (string, error) {
	if err := errors.Join(h.use(prompt), h.openErr); err != nil {
		return "", err
	}
	return h.sealed, nil
}

func (h *fakeHost) Remove(target boundTarget) error {
	h.calls = append(h.calls, "remove "+string(target))
	if h.removeErr != nil {
		return h.removeErr
	}
	if target != boundLegacy {
		h.sealed = ""
	}
	if target != boundSealed {
		h.legacy = ""
	}
	return nil
}

func (h *fakeHost) ReadLegacy() (string, bool, error) {
	h.readBeforePrompt = h.readBeforePrompt || !h.verified
	return h.legacy, h.legacy != "", nil
}

func (h *fakeHost) PromptLegacy() error {
	h.calls = append(h.calls, "prompt legacy")
	h.verified = h.legacyFail == nil
	return h.legacyFail
}

func newFake(status boundStatus) (*boundStore, *fakeHost) {
	host := &fakeHost{status: status}
	return &boundStore{host: host}, host
}

func TestBoundStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		host fakeHost
		want Status
	}{
		{"nothing enrolled", fakeHost{}, Status{Available: true}},
		{"strong biometrics", fakeHost{status: boundStatus{Strong: true}}, Status{Available: true, CanEvaluate: true}},
		{"screen lock only", fakeHost{status: boundStatus{Credential: true}}, Status{Available: true, CanEvaluate: true}},
		{"enrolled", fakeHost{status: boundStatus{Strong: true}, sealed: "pw"}, Status{Available: true, CanEvaluate: true, HasMaterial: true}},
		{"old enrolment without strong biometrics", fakeHost{legacy: "pw"}, Status{Available: true, CanEvaluate: true, HasMaterial: true}},
		{"broken host", fakeHost{statusErr: errors.New("bridge")}, Status{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (&boundStore{host: &tc.host}).current()
			if err != nil || got != tc.want {
				t.Fatalf("status = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestBoundEnableAndUnlock(t *testing.T) {
	store, host := newFake(boundStatus{Strong: true, Credential: true})
	if err := store.enable("пароль 🔑"); err != nil {
		t.Fatal(err)
	}
	if got, err := store.unlock(); err != nil || got != "пароль 🔑" {
		t.Fatalf("unlock = %q, %v", got, err)
	}
	want := []string{"remove all", "prompt seal strong", "prompt open strong"}
	if !reflect.DeepEqual(host.calls, want) {
		t.Fatalf("calls = %v, want %v", host.calls, want)
	}
	if err := store.disable(); err != nil || host.sealed != "" {
		t.Fatalf("disable left %q, %v", host.sealed, err)
	}
	if _, err := store.unlock(); !errors.Is(err, ErrNoMaterial) {
		t.Fatalf("unlock after disable = %v", err)
	}
}

func TestBoundEnableLeavesNoStaleMaterial(t *testing.T) {
	store, host := newFake(boundStatus{Strong: true})
	host.sealed, host.legacy = "old", "old"
	host.promptErr = &hostError{Code: hostCanceled}
	if err := store.enable("new"); err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("enable = %v", err)
	}
	if host.sealed != "" || host.legacy != "" {
		t.Fatalf("a canceled enable kept %q and %q", host.sealed, host.legacy)
	}
	if err := store.enable(""); err == nil {
		t.Fatal("an empty password was accepted")
	}
}

func TestBoundEnableWithoutEnrolment(t *testing.T) {
	store, host := newFake(boundStatus{})
	if err := store.enable("pw"); err == nil || !strings.Contains(err.Error(), "enrolled") {
		t.Fatalf("enable = %v", err)
	}
	if host.sealed != "" {
		t.Fatal("material was stored without a key")
	}
}

func TestBoundMigrationDeletesTheOldCopyOnlyAfterTheNewOneOpened(t *testing.T) {
	store, host := newFake(boundStatus{Strong: true})
	host.legacy = "pw"
	if got, err := store.unlock(); err != nil || got != "pw" {
		t.Fatalf("first unlock = %q, %v", got, err)
	}
	if host.sealed != "pw" || host.legacy != "pw" {
		t.Fatalf("after the first unlock sealed = %q, legacy = %q", host.sealed, host.legacy)
	}
	if host.readBeforePrompt {
		t.Fatal("the old copy was read before the prompt")
	}
	if got, err := store.unlock(); err != nil || got != "pw" {
		t.Fatalf("second unlock = %q, %v", got, err)
	}
	if host.legacy != "" {
		t.Fatal("the old copy outlived a verified new one")
	}
}

func TestBoundMigrationKeepsTheOldEnrolmentWorking(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*fakeHost)
		want  string
	}{
		{"no way to bind a key", func(h *fakeHost) { h.status = boundStatus{} }, "prompt legacy"},
		{"the key cannot be created", func(h *fakeHost) { h.promptErr = &hostError{Code: hostKeystore} }, "prompt legacy"},
		{"sealing fails", func(h *fakeHost) { h.sealErr = &hostError{Code: "system"} }, "prompt seal strong"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, host := newFake(boundStatus{Strong: true})
			host.legacy = "pw"
			tc.setup(host)
			if got, err := store.unlock(); err != nil || got != "pw" {
				t.Fatalf("unlock = %q, %v", got, err)
			}
			if host.legacy != "pw" || host.sealed != "" {
				t.Fatalf("legacy = %q, sealed = %q", host.legacy, host.sealed)
			}
			if host.calls[len(host.calls)-1] != tc.want {
				t.Fatalf("calls = %v, want the last to be %q", host.calls, tc.want)
			}
		})
	}

	store, host := newFake(boundStatus{Strong: true})
	host.legacy = "pw"
	host.promptErr = &hostError{Code: hostCanceled}
	if got, err := store.unlock(); err == nil || got != "" || host.legacy != "pw" || host.readBeforePrompt {
		t.Fatalf("a canceled migration returned %q, %v and left %q", got, err, host.legacy)
	}
}

func TestBoundUnreadableNewCopyFallsBackToTheOldOne(t *testing.T) {
	store, host := newFake(boundStatus{Strong: true, Mode: boundStrong})
	host.sealed, host.legacy = "broken", "pw"
	host.openErr = &hostError{Code: hostCorrupt}
	if got, err := store.unlock(); err != nil || got != "pw" {
		t.Fatalf("unlock = %q, %v", got, err)
	}
	if host.sealed != "" || host.legacy != "pw" {
		t.Fatalf("sealed = %q, legacy = %q", host.sealed, host.legacy)
	}

	host.sealed, host.legacy = "broken", ""
	if _, err := store.unlock(); err == nil || !strings.Contains(err.Error(), "turned off") || host.sealed != "" {
		t.Fatalf("unlock = %v, sealed = %q", err, host.sealed)
	}

	// A passing failure of the system must not cost the enrolment.
	host.sealed, host.openErr = "pw", &hostError{Code: "system", Message: "busy"}
	if _, err := store.unlock(); err == nil || err.Error() != "busy" || host.sealed != "pw" {
		t.Fatalf("unlock = %v, sealed = %q", err, host.sealed)
	}
}

func TestBoundChangedEnrolmentAsksForThePassword(t *testing.T) {
	store, host := newFake(boundStatus{Strong: true, Mode: boundStrong})
	host.sealed, host.legacy = "pw", "pw"
	host.promptErr = &hostError{Code: hostInvalidated}
	got, err := store.unlock()
	if got != "" || err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("unlock = %q, %v", got, err)
	}
	if status, _ := store.current(); status.HasMaterial {
		t.Fatal("an invalidated enrolment is still offered")
	}
	host.promptErr = nil
	if err := store.enable("pw"); err != nil {
		t.Fatalf("turning it on again: %v", err)
	}
	if got, err := store.unlock(); err != nil || got != "pw" {
		t.Fatalf("unlock = %q, %v", got, err)
	}
}

func TestBoundPromptFailuresKeepTheEnrolment(t *testing.T) {
	for code, want := range map[string]string{
		hostCanceled: "canceled", hostLocked: "Too many", hostTimeout: "timed out", "system": "verification failed",
	} {
		store, host := newFake(boundStatus{Strong: true, Mode: boundStrong})
		host.sealed = "pw"
		host.promptErr = &hostError{Code: code}
		if _, err := store.unlock(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: unlock = %v, want %q", code, err, want)
		}
		if host.sealed != "pw" {
			t.Errorf("%s removed the enrolment", code)
		}
	}
}
