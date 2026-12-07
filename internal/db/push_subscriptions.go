package db

import (
	"context"
	"errors"
	"time"
)

const pushSubscriptionColumns = `
	s.id, s.user_id, s.endpoint, s.p256dh, s.auth, s.threads, s.created_at`

// activePushSubscriber is the join that keeps pushes from reaching members who
// cannot use the forum. The check runs at send time rather than at
// subscribe time, so disabling a member stops pushes to their browsers without
// deleting the subscriptions, which then resume when the member is enabled.
const activePushSubscriber = `
	FROM push_subscriptions s
	JOIN users u ON u.id = s.user_id
	WHERE u.disabled_at IS NULL AND u.deleted_at IS NULL`

// PushSubscription is one browser's Web Push subscription.
type PushSubscription struct {
	ID     int64
	UserID int64
	// Endpoint is the push service URL that receives the browser's pushes.
	// It is a secret: anyone who knows it can send pushes to that browser,
	// so it must not appear in errors or logs.
	Endpoint string
	// P256dh and Auth are the browser's encryption keys, base64 encoded as the
	// browser sent them. Auth is a secret like the endpoint.
	P256dh string
	Auth   string
	// Threads turns pushes for every new thread on or off. Personal
	// notifications are always pushed; subscribing is the opt-in for them.
	Threads   bool
	CreatedAt time.Time
}

// ErrPushSubscriberInactive is returned by SavePushSubscription when the
// member is deleted or disabled. No row is written for them: a deleted
// account's subscriptions are removed with the account, and a disabled one
// must not collect new subscriptions it cannot use.
var ErrPushSubscriberInactive = errors.New("the account is not active")

// SavePushSubscription stores a browser's subscription for the member. An
// endpoint that is already stored is updated instead of inserted: the
// subscription is moved to userID (a browser that signed in as someone else
// keeps its endpoint, so the old owner must not keep receiving pushes), and
// the keys and the new-thread choice are replaced with the values sent now,
// because a browser that re-subscribes can end up with new keys.
//
// The row is only inserted or moved when the member is active, and that is
// decided in the same statement as the write. The session of a request can
// outlive the member's state (the member is disabled while a page is open),
// so checking beforehand would leave a window in which an inactive member
// gains a subscription. An inactive member gets ErrPushSubscriberInactive.
func (db *DB) SavePushSubscription(ctx context.Context, userID int64, endpoint, p256dh, auth string, threads bool, now time.Time) error {
	result, err := db.ExecContext(ctx, `
		INSERT INTO push_subscriptions (user_id, endpoint, p256dh, auth, threads, created_at)
		SELECT ?, ?, ?, ?, ?, ?
		WHERE EXISTS (
			SELECT 1 FROM users
			WHERE id = ? AND disabled_at IS NULL AND deleted_at IS NULL
		)
		ON CONFLICT (endpoint) DO UPDATE SET
			user_id = excluded.user_id,
			p256dh = excluded.p256dh,
			auth = excluded.auth,
			threads = excluded.threads`,
		userID, endpoint, p256dh, auth, boolInt(threads), now.Unix(), userID,
	)
	if err != nil {
		return err
	}
	// SQLite runs the upsert only for rows the SELECT produced, so an
	// inactive member changes nothing and no row is affected.
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		return ErrPushSubscriberInactive
	}
	return nil
}

// DeletePushSubscription removes the subscription with this endpoint only if
// it belongs to userID, and reports whether a row was removed. A browser may
// only remove its own subscription, so an endpoint that another member owns
// is left alone.
func (db *DB) DeletePushSubscription(ctx context.Context, userID int64, endpoint string) (bool, error) {
	result, err := db.ExecContext(ctx, `
		DELETE FROM push_subscriptions WHERE user_id = ? AND endpoint = ?`,
		userID, endpoint,
	)
	if err != nil {
		return false, err
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return removed > 0, nil
}

// DeletePushSubscriptionByEndpoint removes a subscription whoever owns it. It
// is used when a push service answers that the subscription is gone, which
// makes the row useless whichever member it belongs to.
func (db *DB) DeletePushSubscriptionByEndpoint(ctx context.Context, endpoint string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ?`, endpoint)
	return err
}

// ListPushSubscriptions returns the subscriptions of one active member.
func (db *DB) ListPushSubscriptions(ctx context.Context, userID int64) ([]PushSubscription, error) {
	return db.listPushSubscriptions(ctx, activePushSubscriber+`
		AND s.user_id = ?
		ORDER BY s.id`, userID)
}

// ListThreadPushSubscriptions returns the subscriptions that asked to hear
// about every new thread. Only active members are included, and the thread's
// author is left out: they already know about their own thread.
func (db *DB) ListThreadPushSubscriptions(ctx context.Context, authorID int64) ([]PushSubscription, error) {
	return db.listPushSubscriptions(ctx, activePushSubscriber+`
		AND s.threads = 1 AND s.user_id <> ?
		ORDER BY s.id`, authorID)
}

func (db *DB) listPushSubscriptions(ctx context.Context, query string, arg int64) ([]PushSubscription, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+pushSubscriptionColumns+query, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	subscriptions := []PushSubscription{}
	for rows.Next() {
		var subscription PushSubscription
		var threads int
		var createdAt int64
		if err := rows.Scan(
			&subscription.ID, &subscription.UserID, &subscription.Endpoint,
			&subscription.P256dh, &subscription.Auth, &threads, &createdAt,
		); err != nil {
			return nil, err
		}
		subscription.Threads = threads != 0
		subscription.CreatedAt = timeFromUnix(createdAt)
		subscriptions = append(subscriptions, subscription)
	}
	return subscriptions, rows.Err()
}
