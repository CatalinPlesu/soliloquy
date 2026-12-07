-- Web Push subscriptions, one row per browser.
--
-- A subscription is per browser rather than per member because a browser only
-- ever has one PushSubscription per application server key, and the choice to
-- hear about every new thread belongs to the device: a phone may want new
-- threads while a work desktop does not.
--
-- The endpoint and the auth key are secrets: anyone who knows them can send
-- pushes to that browser, so the server never includes them in errors or logs.
-- The endpoint is unique, and it is the key of the upsert, because a browser
-- keeps the same endpoint until it unsubscribes or the push service expires it.
--
-- Rows are kept while a member is disabled, so pushes resume when they are
-- enabled again, and deleted when the account is.

CREATE TABLE push_subscriptions (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    endpoint   TEXT NOT NULL UNIQUE,
    p256dh     TEXT NOT NULL,
    auth       TEXT NOT NULL,
    threads    INTEGER NOT NULL DEFAULT 0 CHECK (threads IN (0, 1)),
    created_at INTEGER NOT NULL
);

-- A member's subscriptions are listed together whenever a personal
-- notification is sent.

CREATE INDEX push_subscriptions_user_idx ON push_subscriptions(user_id);
