package web

import (
	"sync"
	"time"
)

const (
	// openSignupLimit is how many open sign-ups one client key may complete in
	// openSignupWindow. Three is enough for a household that shares an address
	// without letting one script fill the forum with accounts.
	openSignupLimit = 3
	// openSignupWindow is the sliding period the limit is measured over.
	openSignupWindow = time.Hour
	// signupInFlightWait is the Retry-After hint for a request turned away only
	// because other sign-ups from the same key are already running. It is a
	// short wait: one of them will finish and free the slot or fill it.
	signupInFlightWait = time.Second
)

// signupLimiter bounds open sign-ups per client key in memory. It counts
// successes over a sliding window rather than on a fixed boundary, so a visitor
// cannot sign up three times just before the hour and three more just after.
//
// An attempt reserves a slot when it starts, and releases it if it fails, so
// concurrent requests cannot all pass the check and then create more accounts
// than the limit allows. Failed attempts do not count against the limit:
// sign-up validation is deliberately strict, and a typo should not lock a
// visitor out of the site for an hour.
//
// The map is not persisted. A restart forgets the window, which is acceptable
// for a speed bump on a self-hosted forum; the alternative would tie sign-up
// to the database for no gain.
type signupLimiter struct {
	mu      sync.Mutex
	entries map[string]*signupWindow
}

// signupWindow is one key's memory: the sign-ups it completed inside the
// window and the attempts it has running right now.
type signupWindow struct {
	successes []time.Time
	inFlight  int
}

func newSignupLimiter() *signupLimiter {
	return &signupLimiter{entries: make(map[string]*signupWindow)}
}

// Allow reserves one open sign-up slot for key. It returns false and how long
// the caller should wait when the key has no slot free. A reservation must be
// finished with Success or Release.
func (l *signupLimiter) Allow(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.pruneLocked(now)

	entry, ok := l.entries[key]
	if !ok {
		entry = &signupWindow{}
		l.entries[key] = entry
	}

	if len(entry.successes) >= openSignupLimit {
		// The oldest success is the first one to leave the window, so it sets
		// the retry time. The window is pruned already, so the duration is
		// positive.
		return false, entry.successes[0].Add(openSignupWindow).Sub(now)
	}
	if len(entry.successes)+entry.inFlight >= openSignupLimit {
		return false, signupInFlightWait
	}

	entry.inFlight++
	return true, 0
}

// Success finishes a reserved slot and records the sign-up at now.
func (l *signupLimiter) Success(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()

	entry, ok := l.entries[key]
	if !ok {
		// Nothing reserves a slot without going through Allow, so this only
		// happens if a caller gets the pairing wrong. Record the sign-up
		// anyway so it still counts.
		entry = &signupWindow{}
		l.entries[key] = entry
	}
	if entry.inFlight > 0 {
		entry.inFlight--
	}
	entry.successes = append(entry.successes, now)
}

// Release finishes a reserved slot without recording a sign-up, for an attempt
// that was rejected or failed before creating an account.
func (l *signupLimiter) Release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	entry, ok := l.entries[key]
	if !ok {
		return
	}
	if entry.inFlight > 0 {
		entry.inFlight--
	}
	if entry.inFlight == 0 && len(entry.successes) == 0 {
		delete(l.entries, key)
	}
}

// pruneLocked drops successes that have fallen out of the window and forgets
// keys that have nothing left to remember. Every Allow call prunes, so the map
// only ever holds keys that signed up or are signing up within the last hour.
func (l *signupLimiter) pruneLocked(now time.Time) {
	cutoff := now.Add(-openSignupWindow)
	for key, entry := range l.entries {
		kept := entry.successes[:0]
		for _, at := range entry.successes {
			if at.After(cutoff) {
				kept = append(kept, at)
			}
		}
		entry.successes = kept

		if len(entry.successes) == 0 && entry.inFlight == 0 {
			delete(l.entries, key)
		}
	}
}
