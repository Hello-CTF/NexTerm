package mcpserver

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type memorySettings struct {
	mu     sync.Mutex
	values map[string]string
	writes int
}

func newMemorySettings() *memorySettings { return &memorySettings{values: map[string]string{}} }

func (s *memorySettings) SettingGet(_ context.Context, key string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.values[key]
	return value, ok, nil
}

func (s *memorySettings) SettingSet(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values[key] = value
	s.writes++
	return nil
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestTokensStoreOnlyHashesAndVerify(t *testing.T) {
	ctx := context.Background()
	settings := newMemorySettings()
	clock := &testClock{now: time.Unix(1_700_000_000, 0)}
	tokens := NewTokens(settings, clock.Now)
	secret, info, err := tokens.Create(ctx, "", TokenSpec{Name: "claude", Scope: ScopeOperate})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, tokenPrefix) || info.Name != "claude" || info.Scope != ScopeOperate {
		t.Fatalf("secret %q info %+v", secret, info)
	}
	if strings.Contains(settings.values[TokensSettingKey], secret) {
		t.Fatal("the stored tokens contain the secret")
	}
	if _, _, err := tokens.Create(ctx, "", TokenSpec{Name: "Claude", Scope: ScopeOperate}); err == nil {
		t.Fatal("a second token with the same name was accepted")
	}
	token, stops, err := tokens.Verify(ctx, secret)
	if err != nil || token.ID != info.ID || !stops.IsZero() {
		t.Fatalf("verify = %+v, %v, %v", token, stops, err)
	}
	for _, wrong := range []string{"", "nxm_wrong", secret + "x", strings.TrimPrefix(secret, tokenPrefix)} {
		if _, _, err := tokens.Verify(ctx, wrong); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("verify(%q) = %v, want invalid", wrong, err)
		}
	}
	// A fresh store reads the same tokens back.
	if _, _, err := NewTokens(settings, clock.Now).Verify(ctx, secret); err != nil {
		t.Fatalf("reloaded verify: %v", err)
	}
}

func TestTokensRotateKeepsPreviousSecretForGraceOnly(t *testing.T) {
	ctx := context.Background()
	clock := &testClock{now: time.Unix(1_700_000_000, 0)}
	tokens := NewTokens(newMemorySettings(), clock.Now)
	old, info, err := tokens.Create(ctx, "", TokenSpec{Name: "cursor", Scope: ScopeReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	fresh, rotated, err := tokens.Rotate(ctx, "", info.ID, RotationGrace)
	if err != nil {
		t.Fatal(err)
	}
	if fresh == old || rotated.PreviousUntil != clock.Now().Add(RotationGrace).UnixMilli() {
		t.Fatalf("rotated = %+v", rotated)
	}
	if _, stops, err := tokens.Verify(ctx, old); err != nil || !stops.Equal(clock.Now().Add(RotationGrace)) {
		t.Fatalf("old secret within grace = %v, stops %v", err, stops)
	}
	if _, _, err := tokens.Verify(ctx, fresh); err != nil {
		t.Fatalf("new secret: %v", err)
	}
	clock.advance(RotationGrace)
	if _, _, err := tokens.Verify(ctx, old); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("old secret after grace = %v, want invalid", err)
	}
	if _, _, err := tokens.Verify(ctx, fresh); err != nil {
		t.Fatalf("new secret after grace: %v", err)
	}
	listed, err := tokens.List(ctx, "")
	if err != nil || len(listed) != 1 || listed[0].PreviousUntil != 0 {
		t.Fatalf("list after grace = %+v, %v", listed, err)
	}
}

func TestTokensRevokeStopsBothSecrets(t *testing.T) {
	ctx := context.Background()
	clock := &testClock{now: time.Unix(1_700_000_000, 0)}
	tokens := NewTokens(newMemorySettings(), clock.Now)
	old, info, err := tokens.Create(ctx, "", TokenSpec{Name: "desktop", Scope: ScopeFull})
	if err != nil {
		t.Fatal(err)
	}
	fresh, _, err := tokens.Rotate(ctx, "", info.ID, RotationGrace)
	if err != nil {
		t.Fatal(err)
	}
	if err := tokens.Revoke(ctx, "", info.ID); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{old, fresh} {
		if _, _, err := tokens.Verify(ctx, secret); !errors.Is(err, ErrInvalidToken) {
			t.Fatalf("revoked secret verify = %v", err)
		}
	}
	if err := tokens.Revoke(ctx, "", info.ID); err == nil {
		t.Fatal("revoking a missing token succeeded")
	}
}

func TestTokensLastUsedIsWrittenAtMostOncePerInterval(t *testing.T) {
	ctx := context.Background()
	settings := newMemorySettings()
	clock := &testClock{now: time.Unix(1_700_000_000, 0)}
	tokens := NewTokens(settings, clock.Now)
	secret, _, err := tokens.Create(ctx, "", TokenSpec{Name: "claude", Scope: ScopeOperate})
	if err != nil {
		t.Fatal(err)
	}
	created := settings.writes
	for range 5 {
		if _, _, err := tokens.Verify(ctx, secret); err != nil {
			t.Fatal(err)
		}
	}
	if settings.writes != created+1 {
		t.Fatalf("writes = %d, want one more than %d", settings.writes, created)
	}
	clock.advance(LastUsedWriteInterval)
	if _, _, err := tokens.Verify(ctx, secret); err != nil {
		t.Fatal(err)
	}
	if settings.writes != created+2 {
		t.Fatalf("writes after the interval = %d", settings.writes)
	}
	listed, err := NewTokens(settings, clock.Now).List(ctx, "")
	if err != nil || len(listed) != 1 || listed[0].LastUsedAt != clock.Now().UnixMilli() {
		t.Fatalf("stored last used = %+v, %v", listed, err)
	}
}

func TestParseScope(t *testing.T) {
	for input, want := range map[string]TokenScope{"": ScopeOperate, "operate": ScopeOperate, "read_only": ScopeReadOnly, "full": ScopeFull} {
		if got, ok := ParseScope(input); !ok || got != want {
			t.Errorf("ParseScope(%q) = %q, %v", input, got, ok)
		}
	}
	if _, ok := ParseScope("admin"); ok {
		t.Error("unknown scope accepted")
	}
}
