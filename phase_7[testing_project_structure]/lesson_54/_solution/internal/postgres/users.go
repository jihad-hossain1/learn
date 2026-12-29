package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"example.com/shop/internal/auth"
	"example.com/shop/internal/postgres/db"
)

func (s *Store) CreateUser(ctx context.Context, u auth.User, passwordHash []byte) error {
	err := s.q.CreateUser(ctx, db.CreateUserParams{ID: u.ID, Email: u.Email, Role: u.Role, PasswordHash: passwordHash})
	if isUniqueViolation(err) { // don't ask first: just try (Lesson 41)
		return auth.ErrEmailTaken
	}
	return clean(err)
}

func (s *Store) UserByEmail(ctx context.Context, email string) (auth.User, []byte, error) {
	u, err := s.q.UserByEmail(ctx, email)
	if errors.Is(err, sql.ErrNoRows) {
		return auth.User{}, nil, auth.ErrNoUser
	}
	return toUser(u), u.PasswordHash, clean(err)
}

func (s *Store) CreateSession(ctx context.Context, tokenHash []byte, userID string, expires time.Time) error {
	return clean(s.q.CreateSession(ctx, db.CreateSessionParams{TokenHash: tokenHash, UserID: userID, ExpiresAt: expires}))
}

func (s *Store) UserBySession(ctx context.Context, tokenHash []byte, now time.Time) (auth.User, error) {
	u, err := s.q.UserBySession(ctx, db.UserBySessionParams{TokenHash: tokenHash, Now: now})
	if errors.Is(err, sql.ErrNoRows) {
		return auth.User{}, auth.ErrNoSession
	}
	return toUser(u), clean(err)
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash []byte) error {
	return clean(s.q.DeleteSession(ctx, tokenHash))
}

func (s *Store) DeleteOldSessions(ctx context.Context, now time.Time) error {
	return clean(s.q.DeleteOldSessions(ctx, now))
}

func toUser(u db.User) auth.User { return auth.User{ID: u.ID, Email: u.Email, Role: u.Role} }
