package ipc

import "sync/atomic"

// CallResult is how one call ended: sizes and outcome, never content.
type CallResult struct {
	OK          bool
	Code        string // error code of a failed call
	ResultBytes int
}

// CallObserver is told about every known command that starts and returns the function to call when it ends.
type CallObserver func(command string, argsBytes int) (finished func(CallResult))

var callObserver atomic.Pointer[CallObserver]

// SetCallObserver installs an observer for all dispatchers of the process, or removes it with nil. Only a diagnostic
// recording sets one; otherwise a call costs one atomic load.
func SetCallObserver(observe CallObserver) {
	if observe == nil {
		callObserver.Store(nil)
		return
	}
	callObserver.Store(&observe)
}

// observeCall must not let a fault in the observer change the outcome of a call.
func observeCall(command string, argsBytes int) (finished func(Response)) {
	finished = func(Response) {}
	observe := callObserver.Load()
	if observe == nil {
		return finished
	}
	defer func() { _ = recover() }()
	done := (*observe)(command, argsBytes)
	return func(response Response) {
		defer func() { _ = recover() }()
		result := CallResult{OK: response.OK, ResultBytes: len(response.Data)}
		if response.Error != nil {
			result.Code = string(response.Error.Code)
		}
		done(result)
	}
}
