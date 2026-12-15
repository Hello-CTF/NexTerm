package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// DBTokens keeps the browser-mode server's tokens in its database, each owned by one account. Every request looks its
// secret up again, so a revoked, expired or deleted token stops working at once on every server process.
type DBTokens struct {
	db  *gorm.DB
	q   *query.Query
	now func() time.Time
}

var _ TokenStore = (*DBTokens)(nil)

func NewDBTokens(db *gorm.DB, now func() time.Time) *DBTokens {
	if now == nil {
		now = time.Now
	}
	return &DBTokens{db: db, q: query.Use(db), now: now}
}

// OwnedToken is a token with its owner, for the administrator's list; it carries no hash.
type OwnedToken struct {
	TokenInfo
	OwnerID string `json:"ownerId"`
}

func tokenFromModel(row *model.MCPToken) Token {
	return Token{
		ID: row.ID, OwnerID: row.OwnerID, Name: row.Name, Scope: TokenScope(row.Scope), Hash: row.Hash, PreviousHash: row.PreviousHash,
		PreviousUntil: row.PreviousUntil, CreatedAt: row.CreatedAt, RotatedAt: row.RotatedAt, ExpiresAt: row.ExpiresAt, LastUsedAt: row.LastUsedAt,
	}
}

func (s *DBTokens) List(ctx context.Context, ownerID string) ([]TokenInfo, error) {
	if ownerID == "" {
		return nil, errNoOwner
	}
	token := s.q.MCPToken
	rows, err := token.WithContext(ctx).Where(token.OwnerID.Eq(ownerID)).Order(token.CreatedAt, token.ID).Find()
	if err != nil {
		return nil, err
	}
	now := s.now()
	result := make([]TokenInfo, 0, len(rows))
	for _, row := range rows {
		result = append(result, tokenFromModel(row).Info(now))
	}
	return result, nil
}

// ListAll lists every account's tokens, for an administrator; it never returns a hash.
func (s *DBTokens) ListAll(ctx context.Context) ([]OwnedToken, error) {
	token := s.q.MCPToken
	rows, err := token.WithContext(ctx).Order(token.OwnerID, token.CreatedAt, token.ID).Find()
	if err != nil {
		return nil, err
	}
	now := s.now()
	result := make([]OwnedToken, 0, len(rows))
	for _, row := range rows {
		result = append(result, OwnedToken{TokenInfo: tokenFromModel(row).Info(now), OwnerID: row.OwnerID})
	}
	return result, nil
}

// errNoOwner refuses token operations without an account: on the server every token belongs to one.
var errNoOwner = msg.New("MCP tokens need a signed-in account")

// MaxTokensPerOwner bounds how many tokens one account keeps on the server.
const MaxTokensPerOwner = 20

func errTooManyTokens() error {
	return msg.Errorf("An account can have at most %d MCP tokens; revoke one first", MaxTokensPerOwner)
}

// dbNameKey is the column a token name is unique by within its owner: the SHA-256 of its case-folded name, so the
// uniqueness is the same on every backend whatever its collation (MySQL's default one would take "Café" and "Cafe"
// for the same name).
func dbNameKey(name string) string {
	sum := sha256.Sum256([]byte(NameKey(name)))
	return hex.EncodeToString(sum[:])
}

func errTokenNameTaken(name string) error { return msg.Errorf("A token named %s already exists", name) }

func (s *DBTokens) Create(ctx context.Context, ownerID string, spec TokenSpec) (string, TokenInfo, error) {
	if ownerID == "" {
		return "", TokenInfo{}, errNoOwner
	}
	now := s.now()
	spec, err := spec.Normalize(now)
	if err != nil {
		return "", TokenInfo{}, err
	}
	secret, hash, err := newSecret()
	if err != nil {
		return "", TokenInfo{}, err
	}
	row := &model.MCPToken{
		ID: ids.New(), OwnerID: ownerID, Name: spec.Name, NameKey: dbNameKey(spec.Name), Scope: string(spec.Scope), Hash: hash,
		CreatedAt: now.UnixMilli(), ExpiresAt: spec.ExpiresAt,
	}
	token := s.q.MCPToken
	taken := func() (bool, error) {
		count, err := token.WithContext(ctx).Where(token.OwnerID.Eq(ownerID), token.NameKey.Eq(row.NameKey)).Count()
		return count > 0, err
	}
	err = s.q.Transaction(func(tx *query.Query) error {
		// The owner's row is locked, so two creations at once count each other's token: the cap holds. SQLite
		// serializes writers through its immediate transactions instead.
		user := tx.AppUser.WithContext(ctx).Where(tx.AppUser.ID.Eq(ownerID))
		if s.db.Dialector.Name() != "sqlite" {
			user = user.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if _, err := user.First(); errors.Is(err, gorm.ErrRecordNotFound) {
			return errNoOwner
		} else if err != nil {
			return err
		}
		tokens := tx.MCPToken
		if count, err := tokens.WithContext(ctx).Where(tokens.OwnerID.Eq(ownerID), tokens.NameKey.Eq(row.NameKey)).Count(); err != nil {
			return err
		} else if count > 0 {
			return errTokenNameTaken(spec.Name)
		}
		if count, err := tokens.WithContext(ctx).Where(tokens.OwnerID.Eq(ownerID)).Count(); err != nil {
			return err
		} else if count >= MaxTokensPerOwner {
			return errTooManyTokens()
		}
		return tokens.WithContext(ctx).Omit(tokens.Owner.Field()).Create(row)
	})
	if err != nil {
		// Another request may have taken the name between the check and the insert; the unique index refused it.
		if exists, checkErr := taken(); checkErr == nil && exists {
			return "", TokenInfo{}, errTokenNameTaken(spec.Name)
		}
		return "", TokenInfo{}, err
	}
	return secret, tokenFromModel(row).Info(now), nil
}

func (s *DBTokens) Rotate(ctx context.Context, ownerID, id string, grace time.Duration) (string, TokenInfo, error) {
	if ownerID == "" {
		return "", TokenInfo{}, errNoOwner
	}
	secret, hash, err := newSecret()
	if err != nil {
		return "", TokenInfo{}, err
	}
	now := s.now()
	var info TokenInfo
	err = s.q.Transaction(func(tx *query.Query) error {
		token := tx.MCPToken
		row, err := token.WithContext(ctx).Where(token.ID.Eq(id), token.OwnerID.Eq(ownerID)).First()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrTokenNotFound
		}
		if err != nil {
			return err
		}
		// The row is matched on its current hash too, so two rotations at once cannot both keep their secret.
		result, err := token.WithContext(ctx).Where(token.ID.Eq(id), token.Hash.Eq(row.Hash)).UpdateSimple(
			token.PreviousHash.Value(row.Hash), token.PreviousUntil.Value(now.Add(grace).UnixMilli()),
			token.Hash.Value(hash), token.RotatedAt.Value(now.UnixMilli()),
		)
		if err != nil {
			return err
		}
		if result.RowsAffected != 1 {
			return msg.New("The token was changed meanwhile; try again")
		}
		row.PreviousHash, row.PreviousUntil, row.Hash, row.RotatedAt = row.Hash, now.Add(grace).UnixMilli(), hash, now.UnixMilli()
		info = tokenFromModel(row).Info(now)
		return nil
	})
	if err != nil {
		return "", TokenInfo{}, err
	}
	return secret, info, nil
}

func (s *DBTokens) Revoke(ctx context.Context, ownerID, id string) error {
	if ownerID == "" {
		return errNoOwner
	}
	token := s.q.MCPToken
	result, err := token.WithContext(ctx).Where(token.ID.Eq(id), token.OwnerID.Eq(ownerID)).Delete()
	if err != nil {
		return err
	}
	if result.RowsAffected == 0 {
		return ErrTokenNotFound
	}
	return nil
}

// RevokeAny deletes any account's token, for an administrator, and returns what it was.
func (s *DBTokens) RevokeAny(ctx context.Context, id string) (OwnedToken, error) {
	token := s.q.MCPToken
	row, err := token.WithContext(ctx).Where(token.ID.Eq(id)).First()
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return OwnedToken{}, ErrTokenNotFound
	}
	if err != nil {
		return OwnedToken{}, err
	}
	result, err := token.WithContext(ctx).Where(token.ID.Eq(id)).Delete()
	if err != nil {
		return OwnedToken{}, err
	}
	if result.RowsAffected == 0 {
		return OwnedToken{}, ErrTokenNotFound
	}
	return OwnedToken{TokenInfo: tokenFromModel(row).Info(s.now()), OwnerID: row.OwnerID}, nil
}

// RevokeOwner deletes every token of an account, current and rotated-out secrets alike, and returns how many.
func (s *DBTokens) RevokeOwner(ctx context.Context, ownerID string) (int, error) {
	if ownerID == "" {
		return 0, errNoOwner
	}
	token := s.q.MCPToken
	result, err := token.WithContext(ctx).Where(token.OwnerID.Eq(ownerID)).Delete()
	if err != nil {
		return 0, err
	}
	return int(result.RowsAffected), nil
}

func (s *DBTokens) Exists(ctx context.Context, id string) (bool, error) {
	token := s.q.MCPToken
	count, err := token.WithContext(ctx).Where(token.ID.Eq(id)).Count()
	return count > 0, err
}

func (s *DBTokens) Verify(ctx context.Context, secret string) (Token, time.Time, error) {
	presented, ok := SecretHash(secret)
	if !ok {
		return Token{}, time.Time{}, ErrInvalidToken
	}
	token := s.q.MCPToken
	rows, err := token.WithContext(ctx).Where(token.Hash.Eq(presented)).Or(token.PreviousHash.Eq(presented)).Limit(2).Find()
	if err != nil {
		return Token{}, time.Time{}, err
	}
	now := s.now()
	for _, row := range rows {
		found := tokenFromModel(row)
		until, matched := found.Match(presented, now)
		if !matched || found.OwnerID == "" {
			continue
		}
		nowMS := now.UnixMilli()
		if nowMS-found.LastUsedAt >= LastUsedWriteInterval.Milliseconds() {
			// Written at most once per interval, by whichever request gets there first; a failed write only loses
			// the last-used time.
			_, _ = token.WithContext(ctx).Where(token.ID.Eq(found.ID), token.LastUsedAt.Lte(nowMS-LastUsedWriteInterval.Milliseconds())).
				UpdateSimple(token.LastUsedAt.Value(nowMS))
		}
		found.LastUsedAt = nowMS
		return found, StopsAt(until), nil
	}
	return Token{}, time.Time{}, ErrInvalidToken
}
