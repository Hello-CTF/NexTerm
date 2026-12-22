//go:build android

package biometric

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// Wails offers no call for app methods of the Android host, so BiometricVault.java answers the requests that carry
// this prefix through the secure storage call. The page has no access to it.
const boundRequestPrefix = "nexterm-biometric:"

// boundEvent is {id, code, message}, sent when the prompt with that id ended; code is "" after a success. Events also
// reach the page, so it never carries the material.
const boundEvent = "common:biometricVault"

// legacyEvent is the result of the Wails prompt, which is not bound to a key.
const legacyEvent = "common:biometric"

const authenticateTimeout = 2 * time.Minute

var store = &boundStore{host: &androidHost{}}

func Current() (Status, error) { return store.current() }

func Unlock() (string, error) { return store.unlock() }

func Enable(password string) error { return store.enable(password) }

func Disable() error { return store.disable() }

type androidHost struct {
	sequence atomic.Int64
}

type boundRequest struct {
	Op      string       `json:"op"`
	ID      int64        `json:"id,omitempty"`
	Purpose boundPurpose `json:"purpose,omitempty"`
	Mode    boundMode    `json:"mode,omitempty"`
	Target  boundTarget  `json:"target,omitempty"`
	// Value is base64: JNI strings cannot carry every UTF-8 text unchanged.
	Value string `json:"value,omitempty"`
}

type boundReply struct {
	boundStatus
	Code    string `json:"code"`
	Message string `json:"message"`
	Value   string `json:"value"`
}

func (h *androidHost) call(request boundRequest) (boundReply, error) {
	payload, err := json.Marshal(request)
	if err != nil {
		return boundReply{}, err
	}
	raw, _, err := application.Android.SecureGet(boundRequestPrefix + string(payload))
	if err != nil {
		return boundReply{}, err
	}
	var reply boundReply
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		return boundReply{}, err
	}
	if reply.Code != "" {
		return boundReply{}, &hostError{Code: reply.Code, Message: reply.Message}
	}
	return reply, nil
}

func (h *androidHost) Status() (boundStatus, error) {
	reply, err := h.call(boundRequest{Op: "status"})
	return reply.boundStatus, err
}

func (h *androidHost) Prompt(purpose boundPurpose, mode boundMode) (int64, error) {
	id := h.sequence.Add(1)
	err := waitForEvent(boundEvent, func(data map[string]any) (bool, error) {
		// JSON numbers arrive as float64.
		if number, _ := data["id"].(float64); int64(number) != id {
			return false, nil
		}
		code, _ := data["code"].(string)
		if code == "" {
			return true, nil
		}
		message, _ := data["message"].(string)
		return true, &hostError{Code: code, Message: message}
	}, func() error {
		_, err := h.call(boundRequest{Op: "prompt", ID: id, Purpose: purpose, Mode: mode})
		return err
	})
	if hostCode(err) == hostTimeout {
		_, _ = h.call(boundRequest{Op: "cancel", ID: id})
	}
	return id, err
}

func (h *androidHost) Seal(prompt int64, value string) error {
	_, err := h.call(boundRequest{Op: "finish", ID: prompt, Value: base64.StdEncoding.EncodeToString([]byte(value))})
	return err
}

func (h *androidHost) Open(prompt int64) (string, error) {
	reply, err := h.call(boundRequest{Op: "finish", ID: prompt})
	if err != nil {
		return "", err
	}
	value, err := base64.StdEncoding.DecodeString(reply.Value)
	return string(value), err
}

func (h *androidHost) Remove(target boundTarget) error {
	_, err := h.call(boundRequest{Op: "remove", Target: target})
	return err
}

func (h *androidHost) ReadLegacy() (string, bool, error) {
	return application.Android.SecureGet(materialAccount)
}

func (h *androidHost) PromptLegacy() error {
	return waitForEvent(legacyEvent, func(data map[string]any) (bool, error) {
		if ok, _ := data["ok"].(bool); ok {
			return true, nil
		}
		message, _ := data["error"].(string)
		if strings.Contains(message, "no biometrics or device credential") {
			return true, &hostError{Code: hostNotEnrolled}
		}
		return true, &hostError{Code: "system", Message: message}
	}, func() error {
		application.Android.BiometricAuthenticate(evaluateReason)
		return nil
	})
}

// waitForEvent listens for the outcome of start, which accept recognizes and reads. boundStore runs one at a time.
func waitForEvent(name string, accept func(map[string]any) (bool, error), start func() error) error {
	app := application.Get()
	if app == nil {
		return ErrUnavailable
	}
	result := make(chan error, 1)
	stop := app.Event.On(name, func(event *application.CustomEvent) {
		data, _ := event.Data.(map[string]any)
		accepted, err := accept(data)
		if !accepted {
			return
		}
		select {
		case result <- err:
		default:
		}
	})
	defer stop()
	if err := start(); err != nil {
		return err
	}
	timer := time.NewTimer(authenticateTimeout)
	defer timer.Stop()
	select {
	case err := <-result:
		return err
	case <-timer.C:
		return &hostError{Code: hostTimeout}
	}
}
