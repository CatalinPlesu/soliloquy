package db

import (
	"context"
	"database/sql"
	"errors"

	webpush "github.com/SherClockHolmes/webpush-go"
)

const (
	settingVAPIDPublicKey  = "vapid_public_key"
	settingVAPIDPrivateKey = "vapid_private_key"
)

// VAPIDKeys are the server's Web Push signing keys, base64url encoded without
// padding as the browser's applicationServerKey option expects.
type VAPIDKeys struct {
	PublicKey  string
	PrivateKey string
}

// EnsureVAPIDKeys returns the server's VAPID key pair, creating and storing it
// on the first call. The keys live in the settings table rather than in the
// configuration so a deploy needs no extra setup, and every push service
// requires the same pair for as long as subscriptions exist: a browser only
// accepts pushes that are signed by the key it subscribed with, so a lost
// pair invalidates every stored subscription.
//
// Both keys are replaced when either is missing. A half-stored pair cannot be
// completed, because a new private key would not match the public key that
// browsers already subscribed with.
func (db *DB) EnsureVAPIDKeys(ctx context.Context) (VAPIDKeys, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return VAPIDKeys{}, err
	}
	defer tx.Rollback()

	keys, err := storedVAPIDKeys(ctx, tx)
	if err != nil {
		return VAPIDKeys{}, err
	}
	if keys.PublicKey != "" && keys.PrivateKey != "" {
		return keys, nil
	}

	// GenerateVAPIDKeys returns the private key first.
	privateKey, publicKey, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		return VAPIDKeys{}, err
	}
	keys = VAPIDKeys{PublicKey: publicKey, PrivateKey: privateKey}
	for key, value := range map[string]string{
		settingVAPIDPublicKey:  keys.PublicKey,
		settingVAPIDPrivateKey: keys.PrivateKey,
	} {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value,
		); err != nil {
			return VAPIDKeys{}, err
		}
	}
	return keys, tx.Commit()
}

// storedVAPIDKeys reads the pair that is stored, if any. A key that was never
// stored is empty, and the settings table only ever holds non-empty values
// for the pair.
func storedVAPIDKeys(ctx context.Context, q execQueryer) (VAPIDKeys, error) {
	var (
		publicKey  sql.NullString
		privateKey sql.NullString
	)
	err := q.QueryRowContext(ctx, `
		SELECT
			MAX(CASE WHEN key = ? THEN value END),
			MAX(CASE WHEN key = ? THEN value END)
		FROM settings`, settingVAPIDPublicKey, settingVAPIDPrivateKey,
	).Scan(&publicKey, &privateKey)
	if errors.Is(err, sql.ErrNoRows) {
		return VAPIDKeys{}, nil
	}
	if err != nil {
		return VAPIDKeys{}, err
	}
	return VAPIDKeys{PublicKey: publicKey.String, PrivateKey: privateKey.String}, nil
}
