//go:build ios

package biometric

/*
#cgo CFLAGS: -x objective-c -fmodules -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework LocalAuthentication -framework Security
#include <stdlib.h>
#include "biometric_ios.h"
*/
import "C"

import (
	"errors"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"strconv"
	"strings"
	"unsafe"
)

func cString(s string) (*C.char, func()) {
	c := C.CString(s)
	return c, func() { C.free(unsafe.Pointer(c)) }
}

func cStr(p *C.char) string {
	if p == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(p))
	return C.GoString(p)
}

type keychainState int

const (
	keychainEmpty keychainState = iota
	keychainUnprotected
	keychainProtected
)

// Current summarizes device biometric capability and Keychain material state.
func Current() (Status, error) {
	status := Status{Available: true, CanEvaluate: bool(C.nx_biometric_can_evaluate())}
	state, err := keychainItemState()
	if err != nil {
		return Status{}, err
	}
	status.HasMaterial = state == keychainProtected
	return status, nil
}

// Unlock returns the Keychain unlock material after triggering the system face/fingerprint verification.
// The verification prompt comes from SecItemCopyMatching itself; an item without access control is not unlock material.
// User cancellation or verification failure returns an error (message is display-ready); the material never leaks.
func Unlock() (string, error) {
	state, err := keychainItemState()
	if err != nil {
		return "", err
	}
	if state != keychainProtected {
		return "", ErrNoMaterial
	}
	value, found, err := keychainRead(evaluateReason)
	if err != nil {
		return "", err
	}
	if !found {
		return "", ErrNoMaterial
	}
	return value, nil
}

// Enable rebuilds the unlock material (credential vault master password) as an ACL item bound to the current face set
// (WhenUnlockedThisDeviceOnly + BiometryCurrentSet); the old material becomes invalid after faces are added or removed.
func Enable(password string) error {
	if password == "" {
		return msg.New("The unlock material is empty")
	}
	account, freeAccount := cString(materialAccount)
	defer freeAccount()
	value, freeValue := cString(password)
	defer freeValue()
	var errMsg *C.char
	if !bool(C.nx_keychain_set(account, value, &errMsg)) {
		if message := cStr(errMsg); message != "" {
			return nativeError(message)
		}
		return msg.New("Failed to write to the Keychain")
	}
	return nil
}

// Disable deletes the unlock material from the Keychain; a missing item counts as success.
func Disable() error {
	account, free := cString(materialAccount)
	defer free()
	var errMsg *C.char
	if !bool(C.nx_keychain_delete(account, &errMsg)) {
		if message := cStr(errMsg); message != "" {
			return nativeError(message)
		}
		return msg.New("Failed to delete from the Keychain")
	}
	return nil
}

func keychainItemState() (keychainState, error) {
	account, free := cString(materialAccount)
	defer free()
	var errMsg *C.char
	state := C.nx_keychain_state(account, &errMsg)
	if message := cStr(errMsg); message != "" {
		return keychainEmpty, nativeError(message)
	}
	return keychainState(state), nil
}

func keychainRead(prompt string) (string, bool, error) {
	account, freeAccount := cString(materialAccount)
	defer freeAccount()
	var cPrompt *C.char
	if prompt != "" {
		p, freePrompt := cString(prompt)
		defer freePrompt()
		cPrompt = p
	}
	var value *C.char
	var errMsg *C.char
	found := bool(C.nx_keychain_get(account, cPrompt, &value, &errMsg))
	if message := cStr(errMsg); message != "" {
		return "", false, nativeError(message)
	}
	if !found {
		return "", false, nil
	}
	return cStr(value), true, nil
}

// nativeError turns a code from biometric_ios.m into a catalog message; "system:" carries the system's own
// localized description.
func nativeError(code string) error {
	switch code {
	case "canceled":
		return msg.New("Biometric verification canceled")
	case "locked":
		return msg.New("Biometric verification is locked. Unlock with your passcode.")
	case "auth_failed":
		return msg.New("Biometric verification failed. Unlock with your passcode.")
	case "empty":
		return msg.New("The unlock material is empty")
	case "acl":
		return msg.New("Failed to create the Keychain access control")
	case "failed":
		return msg.New("Biometric verification failed")
	}
	if text, ok := strings.CutPrefix(code, "system:"); ok {
		return errors.New(text)
	}
	if rest, ok := strings.CutPrefix(code, "status:"); ok {
		action, number, _ := strings.Cut(rest, ":")
		status, _ := strconv.Atoi(number)
		switch action {
		case "save":
			return msg.Errorf("Failed to save the unlock material (Keychain status %d)", status)
		case "check":
			return msg.Errorf("Failed to check the unlock material (Keychain status %d)", status)
		case "read":
			return msg.Errorf("Failed to read the unlock material (Keychain status %d)", status)
		case "delete":
			return msg.Errorf("Failed to delete the unlock material (Keychain status %d)", status)
		}
	}
	return errors.New(code)
}
