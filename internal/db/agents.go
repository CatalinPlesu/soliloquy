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
// is the thread's author. Reopening drops the summary, which would go stale,
// and counts as activity so the thread is not closed again at once.
func (db *DB) SetThreadClosed(ctx context.Context, threadID int64, closed bool, now time.Time) error {
	query := `UPDATE threads SET closed_at = ? WHERE id = ?`
	if !closed {
		query = `UPDATE threads SET closed_at = NULL, summary = '', last_activity_at = ? WHERE id = ?`
	}
	_, err := db.ExecContext(ctx, query, now.Unix(), threadID)
	return err
}

// IdleThreadIDs returns open threads with no activity since before, the longest
// idle first.
func (db *DB) IdleThreadIDs(ctx context.Context, before time.Time, limit int) ([]int64, error) {
	return db.threadIDs(ctx, `
		SELECT id FROM threads
		WHERE deleted_at IS NULL AND closed_at IS NULL AND last_activity_at < ?
		ORDER BY last_activity_at, id
		LIMIT ?`, before.Unix(), limit)
}

func (db *DB) threadIDs(ctx context.Context, query string, args ...any) ([]int64, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// UnsummarisedThreadIDs returns closed threads that have no summary yet.
func (db *DB) UnsummarisedThreadIDs(ctx context.Context, limit int) ([]int64, error) {
	return db.threadIDs(ctx, `
		SELECT id FROM threads
		WHERE deleted_at IS NULL AND closed_at IS NOT NULL AND summary = ''
		ORDER BY closed_at, id
		LIMIT ?`, limit)
}

// SetSummary stores the summary of a thread, if it is still closed.
func (db *DB) SetSummary(ctx context.Context, threadID int64, summary string) error {
	_, err := db.ExecContext(ctx, `UPDATE threads SET summary = ? WHERE id = ? AND closed_at IS NOT NULL`, summary, threadID)
	return err
}

// CloseWithSummary closes a thread and stores its summary, only if the thread
// is still open and idle since before.
func (db *DB) CloseWithSummary(ctx context.Context, threadID int64, summary string, before, now time.Time) error {
	_, err := db.ExecContext(ctx, `
		UPDATE threads SET closed_at = ?, summary = ?
		WHERE id = ? AND deleted_at IS NULL AND closed_at IS NULL AND last_activity_at < ?`,
		now.Unix(), summary, threadID, before.Unix())
	return err
}

// SetCommentPinned pins or unpins a comment. Handlers check that the caller is
// the thread's author.
func (db *DB) SetCommentPinned(ctx context.Context, commentID int64, pinned bool, now time.Time) error {
	_, err := db.ExecContext(ctx, `UPDATE comments SET pinned_at = ? WHERE id = ?`,
		sql.NullInt64{Int64: now.Unix(), Valid: pinned}, commentID)
	return err
}
