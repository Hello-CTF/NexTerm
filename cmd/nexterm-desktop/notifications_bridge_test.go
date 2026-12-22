package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	production "github.com/Hello-CTF/NexTerm/internal/app/production"
)

type fakeNotificationBridge struct {
	received func(map[string]any)
	posts    []map[string]any
	answer   map[string]any
}

func (f *fakeNotificationBridge) backend(reportsRefusal bool) *bridgeNotifications {
	return &bridgeNotifications{
		reportsRefusal: reportsRefusal, timeout: 10 * time.Millisecond,
		post: func(payload string) {
			var post map[string]any
			_ = json.Unmarshal([]byte(payload), &post)
			f.posts = append(f.posts, post)
			if f.answer != nil {
				f.received(f.answer)
			}
		},
		subscribe: func(received func(map[string]any)) func() { f.received = received; return func() { f.received = nil } },
	}
}

func TestPhoneNotificationPermissionFollowsTheBridgeAnswer(t *testing.T) {
	ctx := context.Background()
	bridge := &fakeNotificationBridge{answer: map[string]any{"ok": false, "error": "not authorized"}}
	notifier := newDesktopNotifier(bridge.backend(true), "", 0, nil)
	if status := notifier.Status(ctx); !status.Available || status.Permission != production.SystemNotificationPrompt || status.Reason == "" || len(bridge.posts) != 0 {
		t.Fatalf("first status = %+v, posts %v", status, bridge.posts)
	}
	if status := notifier.RequestPermission(ctx); status.Permission != production.SystemNotificationDenied || status.Reason == "" || len(bridge.posts) != 1 {
		t.Fatalf("refused = %+v, posts %v", status, bridge.posts)
	}
	if status := notifier.Status(ctx); status.Permission != production.SystemNotificationDenied {
		t.Fatalf("status after a refusal = %+v", status)
	}
	bridge.answer = map[string]any{"ok": true, "scheduled": 1.0}
	if status := notifier.RequestPermission(ctx); status.Permission != production.SystemNotificationGranted || status.Reason != "" {
		t.Fatalf("granted on iOS = %+v", status)
	}
	bridge.answer = nil
	if status := notifier.RequestPermission(ctx); status.Available || status.Reason == "" {
		t.Fatalf("unanswered request = %+v", status)
	}

	android := &fakeNotificationBridge{answer: map[string]any{"ok": true}}
	if status := newDesktopNotifier(android.backend(false), "", 0, nil).RequestPermission(ctx); status.Permission != production.SystemNotificationGranted || status.Reason == "" {
		t.Fatalf("Android cannot prove the permission and must say so: %+v", status)
	}
}

func TestPhoneNotificationTapOpensTheOnlyTabItCanMean(t *testing.T) {
	ctx := context.Background()
	bridge := &fakeNotificationBridge{answer: map[string]any{"ok": true, "scheduled": 1.0}}
	var clicks []notificationClick
	notifier := newDesktopNotifier(bridge.backend(true), "", 0, func(click notificationClick) { clicks = append(clicks, click) })
	send := func(tab string) {
		t.Helper()
		if err := notifier.Notify(ctx, production.SystemNotification{ID: "attention:" + tab, Title: "host", Body: "done", TabID: tab}); err != nil {
			t.Fatal(err)
		}
	}
	tap := func() notificationClick {
		t.Helper()
		bridge.received(map[string]any{"ok": true, "tapped": true})
		return clicks[len(clicks)-1]
	}
	send("T1")
	if bridge.posts[0]["title"] != "host" || bridge.posts[0]["body"] != "done" {
		t.Fatalf("posted = %v", bridge.posts[0])
	}
	bridge.received(map[string]any{"ok": true, "presented": true})
	if click := tap(); click.TabID != "T1" {
		t.Fatalf("tap with one tab = %+v", click)
	}
	send("T2")
	if click := tap(); click.TabID != "" {
		t.Fatalf("tap with two tabs = %+v", click)
	}
	if err := notifier.Remove(ctx, "attention:T1"); err != nil {
		t.Fatal(err)
	}
	if click := tap(); click.TabID != "T2" {
		t.Fatalf("tap after T1 was handled = %+v", click)
	}
}

func TestPhoneNotificationRefusalReachesTheCaller(t *testing.T) {
	ctx := context.Background()
	bridge := &fakeNotificationBridge{answer: map[string]any{"ok": false, "error": "not authorized"}}
	notifier := newDesktopNotifier(bridge.backend(true), "", 0, nil)
	note := production.SystemNotification{ID: "attention:T1", Title: "host", TabID: "T1"}
	if err := notifier.Notify(ctx, note); err == nil {
		t.Fatal("a refused notification was reported as sent")
	}
	if status := notifier.Status(ctx); status.Permission != production.SystemNotificationDenied {
		t.Fatalf("status after a refused notification = %+v", status)
	}
	bridge.answer = map[string]any{"ok": true, "scheduled": 1.0}
	if err := notifier.Notify(ctx, note); err != nil {
		t.Fatalf("notification after the user allowed it: %v", err)
	}
}
