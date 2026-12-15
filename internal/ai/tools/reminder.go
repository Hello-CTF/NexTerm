package tools

import (
	"context"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	ReminderTool       = "send_reminder"
	reminderMessageMax = 500
	reminderDelayMax   = 30 * 24 * time.Hour
)

type Reminder struct {
	Message string
	At      time.Time
}

type ScheduledReminder struct {
	ID string
	At time.Time
}

type ReminderScheduler interface {
	ScheduleReminder(ctx context.Context, conversationID string, reminder Reminder) (ScheduledReminder, error)
}

type SendReminderArgs struct {
	Message      string `json:"message" jsonschema:"required" jsonschema_description:"Reminder text (at most 500 characters)"`
	DelayMinutes int64  `json:"delay_minutes,omitempty" jsonschema_description:"Minutes from now (1-43200, up to 30 days); use this or at, not both"`
	At           string `json:"at,omitempty" jsonschema_description:"Absolute time in RFC3339, e.g. 2026-01-02T15:04:05+08:00, within 30 days; use this or delay_minutes, not both"`
}

func ValidateReminderArgs(now time.Time, args SendReminderArgs) (Reminder, error) {
	message := strings.TrimSpace(args.Message)
	if message == "" {
		return Reminder{}, invalid("%s", msg.T("The reminder content cannot be empty"))
	}
	if !utf8.ValidString(message) || len([]rune(message)) > reminderMessageMax {
		return Reminder{}, invalid(msg.T("The reminder content is too long or not valid UTF-8 (limit %d characters)"), reminderMessageMax)
	}
	if args.DelayMinutes != 0 && args.At != "" {
		return Reminder{}, invalid("%s", msg.T("Use either delay_minutes or at, not both"))
	}
	var at time.Time
	switch {
	case args.At != "":
		parsed, err := time.Parse(time.RFC3339, args.At)
		if err != nil {
			return Reminder{}, invalid("%s", msg.T("at must be an RFC3339 time (such as 2026-01-02T15:04:05+08:00)"))
		}
		at = parsed
	case args.DelayMinutes != 0:
		if args.DelayMinutes < 0 {
			return Reminder{}, invalid("%s", msg.T("delay_minutes cannot be negative"))
		}
		if args.DelayMinutes > int64(reminderDelayMax/time.Minute) {
			return Reminder{}, invalid(msg.T("delay_minutes exceeds the 30-day limit (%d minutes)"), int64(reminderDelayMax/time.Minute))
		}
		at = now.Add(time.Duration(args.DelayMinutes) * time.Minute)
	default:
		return Reminder{}, invalid("%s", msg.T("Provide either delay_minutes or at"))
	}
	if !at.After(now) {
		return Reminder{}, invalid("%s", msg.T("The reminder time must be later than the current time"))
	}
	if at.Sub(now) > reminderDelayMax {
		return Reminder{}, invalid("%s", msg.T("The reminder time can be set at most 30 days ahead"))
	}
	return Reminder{Message: message, At: at}, nil
}

func (e *Execution) executeReminder(ctx context.Context, call Call) Output {
	var args SendReminderArgs
	if err := decode(call.Args, &args); err != nil {
		return Fail(err)
	}
	reminder, err := ValidateReminderArgs(e.Registry.deps.now(), args)
	if err != nil {
		return Fail(err)
	}
	if e.ConversationID == "" {
		return Fail(msg.New("The current run has no session identifier, so the reminder cannot be delivered"))
	}
	scheduled, err := e.Registry.deps.Reminders.ScheduleReminder(ctx, e.ConversationID, reminder)
	if err != nil {
		return Fail(msg.Errorf("Failed to create the reminder: %w", err))
	}
	if e.Registry.deps.Audit != nil {
		entry := AuditEntry{Kind: "exec", Payload: map[string]any{"tool": call.Name, "args": redactArguments(call.Args), "run_id": e.JobID, "call_id": call.ID}}
		_ = e.Registry.deps.Audit(context.WithoutCancel(ctx), entry)
	}
	return OK(msg.Sprintf("Reminder created (task %s); it will be delivered to the current session at %s. You can check the delivery status in the scheduled tasks list",
		scheduled.ID, scheduled.At.Format(time.RFC3339)))
}
