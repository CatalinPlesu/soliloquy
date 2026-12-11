package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// SetAgentTokenHash replaces the user's agent token. An empty hash revokes it.
func (db *DB) SetAgentTokenHash(ctx context.Context, userID int64, hash string) error {
	_, err := db.ExecContext(ctx, `UPDATE users SET agent_token_hash = ? WHERE id = ?`,
		sql.NullString{String: hash, Valid: hash != ""}, userID)
	return err
}

// HasAgentToken reports whether the user has an agent token.
func (db *DB) HasAgentToken(ctx context.Context, userID int64) (bool, error) {
	var has bool
	err := db.QueryRowContext(ctx, `SELECT agent_token_hash IS NOT NULL FROM users WHERE id = ?`, userID).Scan(&has)
	return has, err
}

// UserByAgentTokenHash returns the user who owns the token, or nil.
func (db *DB) UserByAgentTokenHash(ctx context.Context, hash string) (*User, error) {
	user, err := scanUser(db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE agent_token_hash = ?`, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return user, err
}

// SetThreadClosed closes or reopens a thread. Handlers check that the caller
// is the thread's author.
func (db *DB) SetThreadClosed(ctx context.Context, threadID int64, closed bool, now time.Time) error {
	_, err := db.ExecContext(ctx, `UPDATE threads SET closed_at = ? WHERE id = ?`,
		sql.NullInt64{Int64: now.Unix(), Valid: closed}, threadID)
	return err
}

// SetCommentPinned pins or unpins a comment. Handlers check that the caller is
// the thread's author.
func (db *DB) SetCommentPinned(ctx context.Context, commentID int64, pinned bool, now time.Time) error {
	_, err := db.ExecContext(ctx, `UPDATE comments SET pinned_at = ? WHERE id = ?`,
		sql.NullInt64{Int64: now.Unix(), Valid: pinned}, commentID)
	return err
}
