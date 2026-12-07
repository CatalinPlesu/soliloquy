package db

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

// InviteLifetime is how long password reset links and the bootstrap admin
// invite stay valid. Members choose the lifetime of the links they create.
const InviteLifetime = 7 * 24 * time.Hour

// Invite is an account creation link. It admits MaxUses signups before it
// expires and counts them in UseCount. CreatedBy is nil for the bootstrap
// admin invite that is printed when the database has no users.
type Invite struct {
	Token     string
	CreatedBy *int64
	IsAdmin   bool
	CreatedAt time.Time
	ExpiresAt time.Time
	MaxUses   int
	UseCount  int

	// RevokedAt is set when the link was closed before it ran out of uses,
	// by a revoke or because its creator was disabled or deleted. Its uses
	// and the people who joined through it stay on record.
	RevokedAt *time.Time

	// Uses lists who signed up with the link, oldest first. Only ListInvites
	// fills it.
	Uses []InviteUse
}

// InviteUse is one signup through an invite link.
type InviteUse struct {
	UserID   int64
	Username string
	Deleted  bool
}

const inviteColumns = `token, created_by, is_admin, created_at, expires_at, max_uses, use_count, revoked_at`

func scanInvite(row rowScanner) (*Invite, error) {
	var (
		invite    Invite
		createdBy sql.NullInt64
		isAdmin   int64
		createdAt int64
		expiresAt int64
		revokedAt sql.NullInt64
	)
	if err := row.Scan(
		&invite.Token,
		&createdBy,
		&isAdmin,
		&createdAt,
		&expiresAt,
		&invite.MaxUses,
		&invite.UseCount,
		&revokedAt,
	); err != nil {
		return nil, err
	}

	invite.CreatedBy = nullInt64Ptr(createdBy)
	invite.IsAdmin = isAdmin != 0
	invite.CreatedAt = timeFromUnix(createdAt)
	invite.ExpiresAt = timeFromUnix(expiresAt)
	invite.RevokedAt = nullTimePtr(revokedAt)
	return &invite, nil
}

// Active returns whether the link can still admit a signup at now.
func (invite *Invite) Active(now time.Time) bool {
	return invite.RevokedAt == nil && invite.UseCount < invite.MaxUses && now.Before(invite.ExpiresAt)
}

// CreateInvite inserts an invite that admits maxUses signups and expires
// after lifetime.
func (db *DB) CreateInvite(ctx context.Context, token string, createdBy *int64, isAdmin bool, maxUses int, lifetime time.Duration, now time.Time) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO invites (token, created_by, is_admin, created_at, expires_at, max_uses)
		VALUES (?, ?, ?, ?, ?, ?)`,
		token, nullableInt64(createdBy), boolInt(isAdmin), now.Unix(), now.Add(lifetime).Unix(), maxUses,
	)
	return err
}

// ActiveInvite returns an invite that can still be used. It returns
// ErrInviteInvalid for missing, exhausted, expired and revoked tokens.
func (db *DB) ActiveInvite(ctx context.Context, token string, now time.Time) (*Invite, error) {
	invite, err := scanInvite(db.QueryRowContext(ctx, `
		SELECT `+inviteColumns+` FROM invites
		WHERE token = ? AND use_count < max_uses AND expires_at > ? AND revoked_at IS NULL`,
		token, now.Unix()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInviteInvalid
	}
	if err != nil {
		return nil, err
	}
	return invite, nil
}

// ListActiveInvites returns a user's invites that can still be used, newest
// first.
func (db *DB) ListActiveInvites(ctx context.Context, userID int64, now time.Time) ([]Invite, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT `+inviteColumns+` FROM invites
		WHERE created_by = ? AND use_count < max_uses AND expires_at > ? AND revoked_at IS NULL
		ORDER BY created_at DESC, token`, userID, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	invites := []Invite{}
	for rows.Next() {
		invite, err := scanInvite(rows)
		if err != nil {
			return nil, err
		}
		invites = append(invites, *invite)
	}
	return invites, rows.Err()
}

// ListInvites returns all of a user's invites, newest first, including used
// and expired ones. Each invite's Uses lists who signed up with it. Links
// made in the same second are ordered by insertion, so the one made last comes
// first; the invites page shows the first usable link as the newest one.
func (db *DB) ListInvites(ctx context.Context, userID int64) ([]Invite, error) {
	// One query keeps use_count and the names in the same snapshot. A signup
	// between two queries would otherwise show a count without a name.
	rows, err := db.QueryContext(ctx, `
		SELECT i.token, i.created_by, i.is_admin, i.created_at, i.expires_at, i.max_uses, i.use_count, i.revoked_at,
			iu.user_id, u.username, u.deleted_at
		FROM invites i
		LEFT JOIN invite_uses iu ON iu.token = i.token
		LEFT JOIN users u ON u.id = iu.user_id
		WHERE i.created_by = ?
		ORDER BY i.created_at DESC, i.rowid DESC, iu.used_at, iu.user_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	invites := []Invite{}
	for rows.Next() {
		var (
			invite    Invite
			createdBy sql.NullInt64
			isAdmin   int64
			createdAt int64
			expiresAt int64
			userID    sql.NullInt64
			username  sql.NullString
			deletedAt sql.NullInt64
			revokedAt sql.NullInt64
		)
		if err := rows.Scan(
			&invite.Token,
			&createdBy,
			&isAdmin,
			&createdAt,
			&expiresAt,
			&invite.MaxUses,
			&invite.UseCount,
			&revokedAt,
			&userID,
			&username,
			&deletedAt,
		); err != nil {
			return nil, err
		}

		if len(invites) == 0 || invites[len(invites)-1].Token != invite.Token {
			invite.CreatedBy = nullInt64Ptr(createdBy)
			invite.IsAdmin = isAdmin != 0
			invite.CreatedAt = timeFromUnix(createdAt)
			invite.ExpiresAt = timeFromUnix(expiresAt)
			invite.RevokedAt = nullTimePtr(revokedAt)
			invites = append(invites, invite)
		}

		if userID.Valid {
			last := &invites[len(invites)-1]
			last.Uses = append(last.Uses, InviteUse{
				UserID:   userID.Int64,
				Username: username.String,
				Deleted:  deletedAt.Valid,
			})
		}
	}
	return invites, rows.Err()
}

// RedeemInvite atomically claims one use of an invite and creates a user with
// it. The claim is the first statement of the transaction, so it takes the
// database's write lock before anything is read; concurrent signups with the
// same link then wait for each other instead of failing on a stale snapshot.
// Its WHERE clause only matches a link that is not revoked and still has a
// use left, and the affected-row guard turns a lost race into
// ErrInviteInvalid. When the username is taken, the rolled-back transaction
// gives the use back.
func (db *DB) RedeemInvite(ctx context.Context, token, username, passwordHash string, now time.Time) (*User, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `
		UPDATE invites SET use_count = use_count + 1
		WHERE token = ? AND use_count < max_uses AND expires_at > ? AND revoked_at IS NULL`, token, now.Unix())
	if err != nil {
		return nil, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected != 1 {
		return nil, ErrInviteInvalid
	}

	invite, err := scanInvite(tx.QueryRowContext(ctx, `
		SELECT `+inviteColumns+` FROM invites WHERE token = ?`, token))
	if err != nil {
		return nil, err
	}

	user, err := createUser(ctx, tx, username, passwordHash, invite.IsAdmin, invite.CreatedBy, now)
	if err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO invite_uses (token, user_id, used_at) VALUES (?, ?, ?)`,
		token, user.ID, now.Unix(),
	); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return user, nil
}

// RevokeInvite stops one of a user's invite links; see closeInvites. It only
// acts on links that can still be used, so an expired or exhausted link keeps
// its record as it is. Links created by someone else are left alone.
func (db *DB) RevokeInvite(ctx context.Context, token string, creatorID int64, now time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := closeInvites(ctx, tx, "token = ? AND created_by = ?", []any{token, creatorID}, now.Unix(), true); err != nil {
		return err
	}

	return tx.Commit()
}

// closeInvites stops every invite that matches the condition, a WHERE clause
// over invites with args for its placeholders. A link that nobody has used is
// deleted, as unused links always were. A link with uses is revoked at now
// instead, so the members it brought in stay in the history.
//
// With activeOnly, a link that has already expired is out of scope: that is
// the revoke button, which closes links that work and has nothing to add to
// one that has already lapsed. Without it, a link is in scope however long ago
// it expired, which is what disabling or deleting an account needs: a signup
// that took its clock before the expiry must still be refused afterwards, and
// the claim only looks at revoked_at, never at the caller's clock.
func closeInvites(ctx context.Context, q execQueryer, condition string, args []any, now int64, activeOnly bool) error {
	// The same active rule as ActiveInvite, so a link closed here stops
	// admitting signups at once.
	var expiryFilter string
	var expiryArgs []any
	if activeOnly {
		expiryFilter = ` AND expires_at > ?`
		expiryArgs = []any{now}
	}

	if _, err := q.ExecContext(ctx,
		`DELETE FROM invites WHERE use_count = 0 AND revoked_at IS NULL AND (`+condition+`)`+expiryFilter,
		append(slices.Clone(args), expiryArgs...)...,
	); err != nil {
		return err
	}

	_, err := q.ExecContext(ctx,
		`UPDATE invites SET revoked_at = ?
		WHERE use_count < max_uses AND revoked_at IS NULL AND (`+condition+`)`+expiryFilter,
		append([]any{now}, append(slices.Clone(args), expiryArgs...)...)...)
	return err
}

// EnsureBootstrapInvite creates the first admin invite when the database has
// no users. It reports whether a new invite was created. Any older unused
// bootstrap invite is removed so only the URL just printed to the log works.
func (db *DB) EnsureBootstrapInvite(ctx context.Context, token string, now time.Time) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var users int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&users); err != nil {
		return false, err
	}
	if users > 0 {
		return false, nil
	}

	// The bootstrap invite admits one signup, so use_count = 0 means unused.
	if _, err := tx.ExecContext(ctx, `DELETE FROM invites WHERE created_by IS NULL AND use_count = 0`); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO invites (token, created_by, is_admin, created_at, expires_at)
		VALUES (?, NULL, 1, ?, ?)`,
		token, now.Unix(), now.Add(InviteLifetime).Unix(),
	); err != nil {
		return false, err
	}

	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
