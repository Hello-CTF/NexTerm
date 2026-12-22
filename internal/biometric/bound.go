package biometric

import (
	"errors"
	"sync"

	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// The Android unlock material is encrypted with a Keystore key that the system releases only for one operation after a
// successful prompt (BiometricVault.java). This file decides what happens with it; the host only runs the primitives.
//
// Earlier versions kept the material in EncryptedSharedPreferences, readable without any prompt ("legacy" here). The
// first unlock encrypts it with the new key, the next one proves that the new copy can be decrypted, and only then is
// the old copy deleted.

// boundMode names the kind of proof the key accepts.
type boundMode string

const (
	// boundStrong is a class 3 biometric; a changed enrolment destroys the key, as on iOS.
	boundStrong boundMode = "strong"
	// boundCredential is the screen lock, for devices without a class 3 biometric (Android 11 and later).
	boundCredential boundMode = "credential"
)

type boundPurpose string

const (
	boundSeal boundPurpose = "seal"
	boundOpen boundPurpose = "open"
)

type boundTarget string

const (
	boundAll    boundTarget = "all"
	boundSealed boundTarget = "sealed"
	boundLegacy boundTarget = "legacy"
)

type boundStatus struct {
	Strong     bool      `json:"strong"`
	Credential bool      `json:"credential"`
	Sealed     bool      `json:"sealed"`
	Mode       boundMode `json:"mode"`
	Legacy     bool      `json:"legacy"`
}

// mode is the best proof a new key can ask for, or "" when the device offers none.
func (s boundStatus) mode() boundMode {
	switch {
	case s.Strong:
		return boundStrong
	case s.Credential:
		return boundCredential
	}
	return ""
}

// Codes of the host; anything else is a failure of the system.
const (
	hostCanceled    = "canceled"
	hostLocked      = "locked"
	hostInvalidated = "invalidated"
	hostCorrupt     = "corrupt"
	hostNotEnrolled = "none"
	hostKeystore    = "keystore"
	hostTimeout     = "timeout"
)

// hostError is a refused or failed host operation; Message is the system's own localized text, if any.
type hostError struct {
	Code    string
	Message string
}

func (e *hostError) Error() string { return e.Code + " " + e.Message }

func hostCode(err error) string {
	var failure *hostError
	if errors.As(err, &failure) {
		return failure.Code
	}
	return ""
}

type boundHost interface {
	Status() (boundStatus, error)
	// Prompt prepares the key for one operation and waits for the user. The result is good for one Finish.
	Prompt(purpose boundPurpose, mode boundMode) (int64, error)
	// Seal encrypts and stores value with the operation the prompt released; Open decrypts the stored value.
	Seal(prompt int64, value string) error
	Open(prompt int64) (string, error)
	Remove(target boundTarget) error
	ReadLegacy() (string, bool, error)
	// PromptLegacy verifies the user without a key, for a device that cannot bind one.
	PromptLegacy() error
}

type boundStore struct {
	mu   sync.Mutex
	host boundHost
}

func (s *boundStore) current() (Status, error) {
	host, err := s.host.Status()
	if err != nil {
		// The password still unlocks; only the quick way is missing.
		return Status{}, nil
	}
	return Status{
		Available:   true,
		CanEvaluate: host.mode() != "" || host.Sealed || host.Legacy,
		HasMaterial: host.Sealed || host.Legacy,
	}, nil
}

func (s *boundStore) unlock() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	host, err := s.host.Status()
	if err != nil {
		return "", boundMessage(err)
	}
	if host.Sealed {
		return s.openSealed(host)
	}
	if host.Legacy {
		return s.migrate(host)
	}
	return "", ErrNoMaterial
}

func (s *boundStore) openSealed(host boundStatus) (string, error) {
	prompt, err := s.host.Prompt(boundOpen, host.Mode)
	if hostCode(err) == hostInvalidated {
		// The old copy must go as well: falling back to it would accept whoever changed the enrolment. Nothing is
		// lost, the material is the protection password the user knows.
		if removeErr := s.host.Remove(boundAll); removeErr != nil {
			return "", boundMessage(removeErr)
		}
		return "", boundMessage(err)
	}
	if err != nil {
		return "", boundMessage(err)
	}
	value, err := s.host.Open(prompt)
	if err == nil && value != "" {
		if host.Legacy {
			// Best effort: an old copy that stays is deleted by the next unlock.
			_ = s.host.Remove(boundLegacy)
		}
		return value, nil
	}
	if err == nil {
		err = &hostError{Code: hostCorrupt}
	}
	if hostCode(err) == hostCorrupt {
		_ = s.host.Remove(boundSealed)
	}
	if host.Legacy {
		// The user was verified and the new copy never proved itself, so the old one still counts.
		if value, found, legacyErr := s.host.ReadLegacy(); legacyErr == nil && found && value != "" {
			return value, nil
		}
	}
	return "", boundMessage(err)
}

func (s *boundStore) migrate(host boundStatus) (string, error) {
	mode := host.mode()
	if mode == "" {
		return s.unlockLegacy()
	}
	prompt, err := s.host.Prompt(boundSeal, mode)
	if hostCode(err) == hostKeystore {
		// This device cannot create the key; the existing enrolment keeps working as before.
		return s.unlockLegacy()
	}
	if err != nil {
		return "", boundMessage(err)
	}
	value, err := s.readLegacy()
	if err != nil {
		return "", err
	}
	// A failure leaves the old copy in place, and the next unlock tries again.
	_ = s.host.Seal(prompt, value)
	return value, nil
}

func (s *boundStore) unlockLegacy() (string, error) {
	if err := s.host.PromptLegacy(); err != nil {
		return "", boundMessage(err)
	}
	return s.readLegacy()
}

func (s *boundStore) readLegacy() (string, error) {
	value, found, err := s.host.ReadLegacy()
	if err != nil {
		return "", err
	}
	if !found || value == "" {
		return "", ErrNoMaterial
	}
	return value, nil
}

// enable replaces the material. What is stored may belong to a password that no longer exists, so it goes first and
// a canceled prompt leaves nothing behind.
func (s *boundStore) enable(password string) error {
	if password == "" {
		return msg.New("The unlock material is empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.host.Remove(boundAll); err != nil {
		return boundMessage(err)
	}
	host, err := s.host.Status()
	if err != nil {
		return boundMessage(err)
	}
	mode := host.mode()
	if mode == "" {
		return boundMessage(&hostError{Code: hostNotEnrolled})
	}
	prompt, err := s.host.Prompt(boundSeal, mode)
	if err != nil {
		return boundMessage(err)
	}
	return boundMessage(s.host.Seal(prompt, password))
}

func (s *boundStore) disable() error {
	return boundMessage(s.host.Remove(boundAll))
}

// boundMessage turns a host failure into text for the user; other errors pass unchanged.
func boundMessage(err error) error {
	var failure *hostError
	if !errors.As(err, &failure) {
		return err
	}
	switch failure.Code {
	case hostCanceled:
		return msg.New("Biometric verification canceled")
	case hostLocked:
		return msg.New("Too many failed attempts locked biometric verification. Unlock with your password.")
	case hostInvalidated:
		return msg.New("The fingerprints, faces or screen lock of this device changed, so quick unlock was turned off. Unlock with your password, then turn it on again.")
	case hostCorrupt:
		return msg.New("The saved unlock material can no longer be read, so quick unlock was turned off. Unlock with your password, then turn it on again.")
	case hostNotEnrolled:
		return msg.New("The device has no biometrics or screen lock password enrolled. Unlock with a password.")
	case hostKeystore:
		return msg.New("This device could not create a key protected by biometrics, so quick unlock cannot be turned on.")
	case hostTimeout:
		return msg.New("Biometric verification timed out. Try again.")
	}
	if failure.Message != "" {
		return errors.New(failure.Message)
	}
	return msg.New("Biometric verification failed")
}
