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

// LastUsedWriteInterval bounds how often a token's last-used time is written back.
const LastUsedWriteInterval = time.Minute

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

// TokenStore keeps the tokens of their owners. The desktop keeps the local user's tokens in a Setting row; the
// browser-mode server keeps every account's tokens in its database. Every method but Exists and Verify acts only on
// the tokens of the given owner, so one account never lists, rotates or revokes another's.
type TokenStore interface {
	List(ctx context.Context, ownerID string) ([]TokenInfo, error)
	// Create stores a new token and returns its secret, which is never shown again. A zero expiresAt never expires.
	Create(ctx context.Context, ownerID string, spec TokenSpec) (string, TokenInfo, error)
	// Rotate replaces a token's secret; the previous secret keeps working for grace.
	Rotate(ctx context.Context, ownerID, id string, grace time.Duration) (string, TokenInfo, error)
	// Revoke deletes a token; both its current and any previous secret stop working at once.
	Revoke(ctx context.Context, ownerID, id string) error
	// Exists reports whether a token is still there, so a call that waited for the user does not run after its token
	// was revoked meanwhile.
	Exists(ctx context.Context, id string) (bool, error)
	// Verify finds the token a secret belongs to and records its use. The returned time is when the secret stops
	// working: the grace deadline for a rotated secret, the expiry, or zero for a token that does not expire.
	Verify(ctx context.Context, secret string) (Token, time.Time, error)
}

// TokenSpec is what a new token is made of. ExpiresAt is in unix milliseconds; zero never expires.
type TokenSpec struct {
	Name      string
	Scope     TokenScope
	ExpiresAt int64
}

// MaxTokenNameRunes bounds a token's name.
const MaxTokenNameRunes = 64

// Normalize checks a new token's fields at now and returns them cleaned.
func (spec TokenSpec) Normalize(now time.Time) (TokenSpec, error) {
	spec.Name = strings.TrimSpace(spec.Name)
	if spec.Name == "" {
		return TokenSpec{}, msg.New("Enter a token name")
	}
	if len([]rune(spec.Name)) > MaxTokenNameRunes {
		return TokenSpec{}, msg.New("The token name is too long")
	}
	parsed, ok := ParseScope(string(spec.Scope))
	if !ok {
		return TokenSpec{}, msg.Errorf("Unknown token scope %q", string(spec.Scope))
	}
	spec.Scope = parsed
	if spec.ExpiresAt < 0 || spec.ExpiresAt != 0 && spec.ExpiresAt <= now.UnixMilli() {
		return TokenSpec{}, msg.New("The token expiry must be in the future")
	}
	return spec, nil
}

// NameKey is the case-insensitive key a token name is unique by within its owner.
func NameKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// Match reports whether the presented secret hash opens a token at now and until when: the grace deadline for a
// rotated secret, the expiry, or zero for a token that does not expire.
func (t Token) Match(presented string, now time.Time) (int64, bool) {
	nowMS := now.UnixMilli()
	var until int64
	switch {
	case subtle.ConstantTimeCompare([]byte(t.Hash), []byte(presented)) == 1:
		until = t.ExpiresAt
	case t.PreviousHash != "" && subtle.ConstantTimeCompare([]byte(t.PreviousHash), []byte(presented)) == 1:
		if nowMS >= t.PreviousUntil {
			return 0, false
		}
		until = t.PreviousUntil
		if t.ExpiresAt != 0 && t.ExpiresAt < until {
			until = t.ExpiresAt
		}
	default:
		return 0, false
	}
	if t.ExpiresAt != 0 && nowMS >= t.ExpiresAt {
		return 0, false
	}
	return until, true
}

// StopsAt turns a Match deadline into a time; zero stays zero.
func StopsAt(until int64) time.Time {
	if until == 0 {
		return time.Time{}
	}
	return time.UnixMilli(until)
}

// SecretHash returns the hash a presented secret is looked up by, or false when it cannot be a token secret.
func SecretHash(secret string) (string, bool) {
	if !strings.HasPrefix(secret, tokenPrefix) {
		return "", false
	}
	return hashSecret(secret), true
}

// NewSecret returns a new secret and its hash.
func NewSecret() (string, string, error) { return newSecret() }

// SettingStore is the slice of the local Setting table the tokens and the server configuration live in.
type SettingStore interface {
	SettingGet(ctx context.Context, key string) (string, bool, error)
	SettingSet(ctx context.Context, key, value string) error
}

// TokensSettingKey is the local-only Setting row holding the tokens. Like the release channel it sits outside every
// synced key family, so tokens never leave this machine.
const TokensSettingKey = "mcp.tokens"

var ErrInvalidToken = errors.New("invalid token")

// ErrTokenNotFound refuses an operation on a token its owner does not have.
var ErrTokenNotFound = msg.New("The token does not exist")

// Tokens keeps the desktop's tokens in a local Setting row; the local user owns them with an empty owner ID.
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

var _ TokenStore = (*Tokens)(nil)

func (s *Tokens) List(ctx context.Context, ownerID string) ([]TokenInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(ctx); err != nil {
		return nil, err
	}
	now := s.now()
	result := make([]TokenInfo, 0, len(s.tokens))
	for _, token := range s.tokens {
		if token.OwnerID == ownerID {
			result = append(result, token.Info(now))
		}
	}
	return result, nil
}

func (s *Tokens) Create(ctx context.Context, ownerID string, spec TokenSpec) (string, TokenInfo, error) {
	spec, err := spec.Normalize(s.now())
	if err != nil {
		return "", TokenInfo{}, err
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
		if existing.OwnerID == ownerID && NameKey(existing.Name) == NameKey(spec.Name) {
			return "", TokenInfo{}, msg.Errorf("A token named %s already exists", spec.Name)
		}
	}
	now := s.now()
	token := Token{ID: ids.New(), OwnerID: ownerID, Name: spec.Name, Scope: spec.Scope, Hash: hash, CreatedAt: now.UnixMilli(), ExpiresAt: spec.ExpiresAt}
	if err := s.saveLocked(ctx, append(slices.Clone(s.tokens), token)); err != nil {
		return "", TokenInfo{}, err
	}
	return secret, token.Info(now), nil
}

func (s *Tokens) Rotate(ctx context.Context, ownerID, id string, grace time.Duration) (string, TokenInfo, error) {
	secret, hash, err := newSecret()
	if err != nil {
		return "", TokenInfo{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(ctx); err != nil {
		return "", TokenInfo{}, err
	}
	index := slices.IndexFunc(s.tokens, func(token Token) bool { return token.ID == id && token.OwnerID == ownerID })
	if index < 0 {
		return "", TokenInfo{}, ErrTokenNotFound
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

func (s *Tokens) Revoke(ctx context.Context, ownerID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(ctx); err != nil {
		return err
	}
	tokens := slices.DeleteFunc(slices.Clone(s.tokens), func(token Token) bool { return token.ID == id && token.OwnerID == ownerID })
	if len(tokens) == len(s.tokens) {
		return ErrTokenNotFound
	}
	delete(s.written, id)
	return s.saveLocked(ctx, tokens)
}

func (s *Tokens) Exists(ctx context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(ctx); err != nil {
		return false, err
	}
	return slices.ContainsFunc(s.tokens, func(token Token) bool { return token.ID == id }), nil
}

func (s *Tokens) Verify(ctx context.Context, secret string) (Token, time.Time, error) {
	presented, ok := SecretHash(secret)
	if !ok {
		return Token{}, time.Time{}, ErrInvalidToken
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(ctx); err != nil {
		return Token{}, time.Time{}, err
	}
	now := s.now()
	nowMS := now.UnixMilli()
	for index := range s.tokens {
		token := &s.tokens[index]
		until, matched := token.Match(presented, now)
		if !matched {
			continue
		}
		token.LastUsedAt = nowMS
		if nowMS-s.written[token.ID] >= LastUsedWriteInterval.Milliseconds() {
			// A failed write only loses the last-used time; the request itself is valid.
			_ = s.saveLocked(ctx, slices.Clone(s.tokens))
		}
		return *token, StopsAt(until), nil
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
