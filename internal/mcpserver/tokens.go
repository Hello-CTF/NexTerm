// Package mcpserver serves NexTerm's assistant tools to external MCP clients over the Streamable HTTP transport.
package mcpserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// TokenScope limits what a token's client may do. Read-only runs every call in the read-only permission mode;
// operate keeps the user's mode but always asks where an operation needs confirmation, even where the mode, a rule
// or a device grant would let the assistant run it silently; full follows the user's AI permission settings.
type TokenScope string

const (
	ScopeReadOnly TokenScope = "read_only"
	ScopeOperate  TokenScope = "operate"
	ScopeFull     TokenScope = "full"
)

// ParseScope accepts the three known scopes; an empty value means operate.
func ParseScope(value string) (TokenScope, bool) {
	switch TokenScope(strings.TrimSpace(value)) {
	case "", ScopeOperate:
		return ScopeOperate, true
	case ScopeReadOnly:
		return ScopeReadOnly, true
	case ScopeFull:
		return ScopeFull, true
	}
	return "", false
}

// RotationGrace is how long a rotated token's previous secret keeps working.
const RotationGrace = 10 * time.Minute

// lastUsedWriteInterval bounds how often a token's last-used time is written back.
const lastUsedWriteInterval = time.Minute

const tokenPrefix = "nxm_"

// Token is one stored client token. Only the SHA-256 of a secret is kept. OwnerID is empty on the desktop, where
// the local user owns every token; a multi-user server sets it per account. Times are unix milliseconds, and a zero
// ExpiresAt never expires.
type Token struct {
	ID            string     `json:"id"`
	OwnerID       string     `json:"ownerId,omitempty"`
	Name          string     `json:"name"`
	Scope         TokenScope `json:"scope"`
	Hash          string     `json:"hash"`
	PreviousHash  string     `json:"previousHash,omitempty"`
	PreviousUntil int64      `json:"previousUntil,omitempty"`
	CreatedAt     int64      `json:"createdAt"`
	RotatedAt     int64      `json:"rotatedAt,omitempty"`
	ExpiresAt     int64      `json:"expiresAt,omitempty"`
	LastUsedAt    int64      `json:"lastUsedAt,omitempty"`
}

// TokenInfo is a token without its hashes, for display.
type TokenInfo struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Scope         TokenScope `json:"scope"`
	CreatedAt     int64      `json:"createdAt"`
	RotatedAt     int64      `json:"rotatedAt,omitempty"`
	PreviousUntil int64      `json:"previousUntil,omitempty"`
	ExpiresAt     int64      `json:"expiresAt,omitempty"`
	LastUsedAt    int64      `json:"lastUsedAt,omitempty"`
}

func (t Token) Info(now time.Time) TokenInfo {
	info := TokenInfo{ID: t.ID, Name: t.Name, Scope: t.Scope, CreatedAt: t.CreatedAt, RotatedAt: t.RotatedAt, ExpiresAt: t.ExpiresAt, LastUsedAt: t.LastUsedAt}
	if t.PreviousHash != "" && now.UnixMilli() < t.PreviousUntil {
		info.PreviousUntil = t.PreviousUntil
	}
	return info
}

// SettingStore is the slice of the local Setting table the tokens and the server configuration live in.
type SettingStore interface {
	SettingGet(ctx context.Context, key string) (string, bool, error)
	SettingSet(ctx context.Context, key, value string) error
}

// TokensSettingKey is the local-only Setting row holding the tokens. Like the release channel it sits outside every
// synced key family, so tokens never leave this machine.
const TokensSettingKey = "mcp.tokens"

var ErrInvalidToken = errors.New("invalid token")

// Tokens keeps the tokens of one owner in a Setting row.
type Tokens struct {
	settings SettingStore
	key      string
	now      func() time.Time

	mu      sync.Mutex
	loaded  bool
	tokens  []Token
	written map[string]int64
}

func NewTokens(settings SettingStore, now func() time.Time) *Tokens {
	if now == nil {
		now = time.Now
	}
	return &Tokens{settings: settings, key: TokensSettingKey, now: now, written: map[string]int64{}}
}

func (s *Tokens) loadLocked(ctx context.Context) error {
	if s.loaded {
		return nil
	}
	raw, found, err := s.settings.SettingGet(ctx, s.key)
	if err != nil {
		return err
	}
	var tokens []Token
	if found && strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &tokens); err != nil {
			return msg.Errorf("The stored MCP tokens are not valid JSON: %w", err)
		}
	}
	s.tokens = tokens
	s.loaded = true
	for _, token := range tokens {
		s.written[token.ID] = token.LastUsedAt
	}
	return nil
}

func (s *Tokens) saveLocked(ctx context.Context, tokens []Token) error {
	encoded, err := json.Marshal(tokens)
	if err != nil {
		return err
	}
	if err := s.settings.SettingSet(ctx, s.key, string(encoded)); err != nil {
		return err
	}
	s.tokens = tokens
	for _, token := range tokens {
		s.written[token.ID] = token.LastUsedAt
	}
	return nil
}

func (s *Tokens) List(ctx context.Context) ([]TokenInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(ctx); err != nil {
		return nil, err
	}
	now := s.now()
	result := make([]TokenInfo, 0, len(s.tokens))
	for _, token := range s.tokens {
		result = append(result, token.Info(now))
	}
	return result, nil
}

// Create stores a new token and returns its secret, which is never shown again.
func (s *Tokens) Create(ctx context.Context, name string, scope TokenScope) (string, TokenInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", TokenInfo{}, msg.New("Enter a token name")
	}
	if len([]rune(name)) > 64 {
		return "", TokenInfo{}, msg.New("The token name is too long")
	}
	parsed, ok := ParseScope(string(scope))
	if !ok {
		return "", TokenInfo{}, msg.Errorf("Unknown token scope %q", string(scope))
	}
	secret, hash, err := newSecret()
	if err != nil {
		return "", TokenInfo{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(ctx); err != nil {
		return "", TokenInfo{}, err
	}
	for _, existing := range s.tokens {
		if strings.EqualFold(existing.Name, name) {
			return "", TokenInfo{}, msg.Errorf("A token named %s already exists", name)
		}
	}
	now := s.now()
	token := Token{ID: ids.New(), Name: name, Scope: parsed, Hash: hash, CreatedAt: now.UnixMilli()}
	if err := s.saveLocked(ctx, append(slices.Clone(s.tokens), token)); err != nil {
		return "", TokenInfo{}, err
	}
	return secret, token.Info(now), nil
}

// Rotate replaces a token's secret; the previous secret keeps working for grace.
func (s *Tokens) Rotate(ctx context.Context, id string, grace time.Duration) (string, TokenInfo, error) {
	secret, hash, err := newSecret()
	if err != nil {
		return "", TokenInfo{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(ctx); err != nil {
		return "", TokenInfo{}, err
	}
	index := slices.IndexFunc(s.tokens, func(token Token) bool { return token.ID == id })
	if index < 0 {
		return "", TokenInfo{}, msg.New("The token does not exist")
	}
	now := s.now()
	tokens := slices.Clone(s.tokens)
	token := tokens[index]
	token.PreviousHash, token.PreviousUntil = token.Hash, now.Add(grace).UnixMilli()
	token.Hash, token.RotatedAt = hash, now.UnixMilli()
	tokens[index] = token
	if err := s.saveLocked(ctx, tokens); err != nil {
		return "", TokenInfo{}, err
	}
	return secret, token.Info(now), nil
}

// Revoke deletes a token; both its current and any previous secret stop working at once.
func (s *Tokens) Revoke(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(ctx); err != nil {
		return err
	}
	tokens := slices.DeleteFunc(slices.Clone(s.tokens), func(token Token) bool { return token.ID == id })
	if len(tokens) == len(s.tokens) {
		return msg.New("The token does not exist")
	}
	delete(s.written, id)
	return s.saveLocked(ctx, tokens)
}

// Exists reports whether a token is still there, so a call that waited for the user does not run after its token was
// revoked meanwhile.
func (s *Tokens) Exists(ctx context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(ctx); err != nil {
		return false, err
	}
	return slices.ContainsFunc(s.tokens, func(token Token) bool { return token.ID == id }), nil
}

// Verify finds the token a secret belongs to and records its use. The returned time is when the secret stops
// working: the grace deadline for a rotated secret, the expiry, or zero for a token that does not expire.
func (s *Tokens) Verify(ctx context.Context, secret string) (Token, time.Time, error) {
	if !strings.HasPrefix(secret, tokenPrefix) {
		return Token{}, time.Time{}, ErrInvalidToken
	}
	presented := hashSecret(secret)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(ctx); err != nil {
		return Token{}, time.Time{}, err
	}
	now := s.now()
	nowMS := now.UnixMilli()
	for index := range s.tokens {
		token := &s.tokens[index]
		var until int64
		switch {
		case subtle.ConstantTimeCompare([]byte(token.Hash), []byte(presented)) == 1:
			until = token.ExpiresAt
		case token.PreviousHash != "" && subtle.ConstantTimeCompare([]byte(token.PreviousHash), []byte(presented)) == 1:
			if nowMS >= token.PreviousUntil {
				return Token{}, time.Time{}, ErrInvalidToken
			}
			until = token.PreviousUntil
			if token.ExpiresAt != 0 && token.ExpiresAt < until {
				until = token.ExpiresAt
			}
		default:
			continue
		}
		if token.ExpiresAt != 0 && nowMS >= token.ExpiresAt {
			return Token{}, time.Time{}, ErrInvalidToken
		}
		token.LastUsedAt = nowMS
		if nowMS-s.written[token.ID] >= lastUsedWriteInterval.Milliseconds() {
			// A failed write only loses the last-used time; the request itself is valid.
			_ = s.saveLocked(ctx, slices.Clone(s.tokens))
		}
		var stops time.Time
		if until != 0 {
			stops = time.UnixMilli(until)
		}
		return *token, stops, nil
	}
	return Token{}, time.Time{}, ErrInvalidToken
}

func newSecret() (string, string, error) {
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", "", err
	}
	secret := tokenPrefix + base64.RawURLEncoding.EncodeToString(random)
	return secret, hashSecret(secret), nil
}

func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}
