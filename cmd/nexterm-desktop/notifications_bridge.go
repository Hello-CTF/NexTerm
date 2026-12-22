package main

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	production "github.com/Hello-CTF/NexTerm/internal/app/production"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// notificationBridgeEvent is what the iOS and Android bridges emit after a post, a presentation or a tap.
const notificationBridgeEvent = "common:notification"

// notificationBridgeTimeout covers the system permission dialog, which waits for the user.
const notificationBridgeTimeout = 60 * time.Second

// bridgeNotifications is the notification service of the phone apps. The Wails bridges only post: iOS asks for the
// permission with the first post and reports a refusal, Android asks too but reports success either way. Neither
// says which notification was tapped nor takes one back.
type bridgeNotifications struct {
	post      func(payload string)
	subscribe func(func(data map[string]any)) (unsubscribe func())
	// reportsRefusal: a successful result proves the permission (iOS).
	reportsRefusal bool
	timeout        time.Duration

	mu          sync.Mutex
	unsubscribe func()
	permission  string
	click       func(notificationClick)
	waiters     []chan bool
	// sent holds the tab of every notification that may still be on screen, by notification id.
	sent map[string]string
}

func (b *bridgeNotifications) Start(context.Context) error {
	unsubscribe := b.subscribe(b.received)
	b.mu.Lock()
	b.unsubscribe = unsubscribe
	b.mu.Unlock()
	return nil
}

func (b *bridgeNotifications) Stop() error {
	b.mu.Lock()
	unsubscribe := b.unsubscribe
	b.unsubscribe = nil
	b.mu.Unlock()
	if unsubscribe != nil {
		unsubscribe()
	}
	return nil
}

func (b *bridgeNotifications) OnClick(click func(notificationClick)) {
	b.mu.Lock()
	b.click = click
	b.mu.Unlock()
}

// Permission reports what the last result proved, with the text for the settings.
func (b *bridgeNotifications) Permission() (string, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.permission {
	case production.SystemNotificationDenied:
		return b.permission, msg.T("System settings do not allow NexTerm to send notifications")
	case production.SystemNotificationGranted:
		if !b.reportsRefusal {
			return b.permission, msg.T("NexTerm sent a notification. If it did not appear, allow notifications for NexTerm in the system settings")
		}
		return b.permission, ""
	default:
		return production.SystemNotificationPrompt, msg.T("The system asks for the permission with the first notification. Use the button to send a test notification now")
	}
}

// Authorized with ask posts a visible test notification, the only way the bridges ask for the permission.
func (b *bridgeNotifications) Authorized(ctx context.Context, ask bool) (bool, error) {
	if ask {
		if _, err := b.postAndWait(ctx, "NexTerm", msg.T("System notifications are on")); err != nil {
			return false, err
		}
	}
	permission, _ := b.Permission()
	return permission == production.SystemNotificationGranted, nil
}

func (b *bridgeNotifications) Send(notification production.SystemNotification) error {
	b.mu.Lock()
	if b.sent == nil {
		b.sent = map[string]string{}
	}
	b.sent[notification.ID] = notification.TabID
	unproven := b.reportsRefusal && b.permission != production.SystemNotificationGranted
	b.mu.Unlock()
	if !unproven {
		return b.postText(notification.Title, notification.Body)
	}
	// A refusal has to reach the caller, which then shows the message inside the app instead.
	granted, err := b.postAndWait(context.Background(), notification.Title, notification.Body)
	if err == nil && !granted {
		err = errors.New(msg.T("System settings do not allow NexTerm to send notifications"))
	}
	if err != nil {
		_ = b.Remove(notification.ID)
	}
	return err
}

// postAndWait posts and returns whether the system accepted it, waiting for the permission dialog if one opens.
func (b *bridgeNotifications) postAndWait(ctx context.Context, title, body string) (bool, error) {
	waiter := make(chan bool, 1)
	b.mu.Lock()
	b.waiters = append(b.waiters, waiter)
	b.mu.Unlock()
	if err := b.postText(title, body); err != nil {
		return false, err
	}
	timer := time.NewTimer(b.timeout)
	defer timer.Stop()
	select {
	case granted := <-waiter:
		return granted, nil
	case <-ctx.Done():
		return false, ctx.Err()
	case <-timer.C:
		return false, errors.New(msg.T("The system did not answer the notification request"))
	}
}

// Remove only forgets the notification for the next tap: the bridges cannot take a shown one away.
func (b *bridgeNotifications) Remove(id string) error {
	b.mu.Lock()
	delete(b.sent, id)
	b.mu.Unlock()
	return nil
}

func (b *bridgeNotifications) postText(title, body string) error {
	payload, err := json.Marshal(map[string]any{"title": title, "body": body, "delay": 1})
	if err != nil {
		return err
	}
	b.post(string(payload))
	return nil
}

func (b *bridgeNotifications) received(data map[string]any) {
	if tapped, _ := data["tapped"].(bool); tapped {
		b.mu.Lock()
		target := b.tapTargetLocked()
		click := b.click
		b.mu.Unlock()
		if click != nil {
			click(target)
		}
		return
	}
	if presented, _ := data["presented"].(bool); presented {
		return
	}
	granted, _ := data["ok"].(bool)
	b.mu.Lock()
	if granted {
		b.permission = production.SystemNotificationGranted
	} else {
		b.permission = production.SystemNotificationDenied
	}
	waiters := b.waiters
	b.waiters = nil
	b.mu.Unlock()
	for _, waiter := range waiters {
		waiter <- granted
	}
}

// tapTargetLocked names the tab a tap is about when only one can be meant; otherwise the app just opens.
func (b *bridgeNotifications) tapTargetLocked() notificationClick {
	var target notificationClick
	for id, tab := range b.sent {
		if target.ID != "" && target.TabID != tab {
			return notificationClick{}
		}
		target = notificationClick{ID: id, TabID: tab}
	}
	return target
}
