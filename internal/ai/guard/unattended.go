package guard

import (
	"context"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/msg"
)

type unattendedKey struct{}

// unattendedSource records what started an unattended run. A run a terminal
// event starts is timed by terminal output, so it is kept apart from
// scheduled runs.
type unattendedSource int

const (
	unattendedScheduled unattendedSource = iota + 1
	unattendedEvent
)

// WithUnattended marks a run nobody watches. It keeps an existing event
// marker, so re-marking never widens an event-triggered run.
func WithUnattended(ctx context.Context) context.Context {
	if EventTriggeredFrom(ctx) {
		return ctx
	}
	return context.WithValue(withRunDeadline(ctx), unattendedKey{}, unattendedScheduled)
}

type runDeadlineKey struct{}

// withRunDeadline keeps the time limit of the run as a value: the runner
// detaches a job from the context that started it, which drops the deadline
// although the job is still canceled when it passes.
func withRunDeadline(ctx context.Context) context.Context {
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithValue(ctx, runDeadlineKey{}, deadline)
	}
	return ctx
}

// RunDeadline reports when the run of ctx reaches its own time limit: the
// earlier of the deadline of ctx (a subagent) and the one of the unattended
// run around it.
func RunDeadline(ctx context.Context) (time.Time, bool) {
	deadline, ok := ctx.Deadline()
	if outer, found := ctx.Value(runDeadlineKey{}).(time.Time); found && (!ok || outer.Before(deadline)) {
		return outer, true
	}
	return deadline, ok
}

// WithEventTriggered marks an unattended run that terminal output started.
// Such a run never uses grant rules or device grants, including rules that
// allow scheduled unattended runs.
func WithEventTriggered(ctx context.Context) context.Context {
	return context.WithValue(withRunDeadline(ctx), unattendedKey{}, unattendedEvent)
}

func UnattendedFrom(ctx context.Context) bool {
	source, _ := ctx.Value(unattendedKey{}).(unattendedSource)
	return source != 0
}

// EventTriggeredFrom reports whether a terminal event started the run.
func EventTriggeredFrom(ctx context.Context) bool {
	source, _ := ctx.Value(unattendedKey{}).(unattendedSource)
	return source == unattendedEvent
}

// InheritUnattended copies the unattended marker of from onto ctx.
func InheritUnattended(ctx, from context.Context) context.Context {
	if source, _ := from.Value(unattendedKey{}).(unattendedSource); source != 0 {
		return context.WithValue(ctx, unattendedKey{}, source)
	}
	return ctx
}

func unattendedReason(ruling Ruling) string {
	prefix := msg.T("Unattended execution cannot be confirmed manually and was refused")
	if ruling.Reason == "" {
		return prefix
	}
	return prefix + ": " + ruling.Reason
}

type alwaysAskKey struct{}

// WithAlwaysAsk marks a call whose confirmations are never answered by anything standing: path and command rules,
// device grants and session approvals the user made for the assistant do not authorize it, so every operation that
// needs confirmation is asked. External clients with an operate token run this way.
func WithAlwaysAsk(ctx context.Context) context.Context {
	return context.WithValue(ctx, alwaysAskKey{}, true)
}

// AlwaysAskFrom reports whether WithAlwaysAsk marked ctx.
func AlwaysAskFrom(ctx context.Context) bool {
	marked, _ := ctx.Value(alwaysAskKey{}).(bool)
	return marked
}
