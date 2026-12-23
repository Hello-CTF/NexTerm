package ipc

import (
	"context"
	"encoding/json"
	"testing"
)

func TestDispatchReportsEveryKnownCallToTheObserver(t *testing.T) {
	type seen struct {
		command string
		args    int
		result  CallResult
	}
	var calls []seen
	started := 0
	SetCallObserver(func(command string, argsBytes int) func(CallResult) {
		started++
		return func(result CallResult) { calls = append(calls, seen{command, argsBytes, result}) }
	})
	defer SetCallObserver(nil)

	dispatcher := NewDispatcher()
	handlers := map[string]Handler{
		"good": func(context.Context, *Call) (any, error) { return "abc", nil },
		"bad":  func(context.Context, *Call) (any, error) { return nil, NewError(CodeForbidden, "no") },
		"boom": func(context.Context, *Call) (any, error) { panic("x") },
	}
	for name, handler := range handlers {
		if err := dispatcher.RegisterRaw(name, handler); err != nil {
			t.Fatal(err)
		}
	}
	for _, command := range []string{"good", "bad", "boom", "client made this up"} {
		dispatcher.Dispatch(t.Context(), Request{Command: command, Args: json.RawMessage(`{"a":1}`)}, Environment{})
	}
	want := []seen{
		{"good", 7, CallResult{OK: true, ResultBytes: 5}},
		{"bad", 7, CallResult{Code: string(CodeForbidden)}},
		{"boom", 7, CallResult{Code: string(CodeInternal)}},
	}
	if started != 3 || len(calls) != 3 {
		t.Fatalf("started %d, finished %+v", started, calls)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Errorf("call %d: got %+v, want %+v", i, calls[i], want[i])
		}
	}
}

func TestAFaultyObserverDoesNotChangeACall(t *testing.T) {
	defer SetCallObserver(nil)
	dispatcher := NewDispatcher()
	if err := dispatcher.RegisterRaw("good", func(context.Context, *Call) (any, error) { return 1, nil }); err != nil {
		t.Fatal(err)
	}
	for _, observer := range []CallObserver{
		func(string, int) func(CallResult) { panic("start") },
		func(string, int) func(CallResult) { return func(CallResult) { panic("end") } },
	} {
		SetCallObserver(observer)
		if response := dispatcher.Dispatch(t.Context(), Request{Command: "good"}, Environment{}); !response.OK {
			t.Fatalf("%+v", response.Error)
		}
	}
}
