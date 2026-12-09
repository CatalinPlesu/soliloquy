package web

import (
	"testing"
	"time"
)

func TestSignupLimiterReservesInFlightSlots(t *testing.T) {
	limiter := newSignupLimiter()
	now := time.Unix(1_700_000_000, 0).UTC()

	for range openSignupLimit {
		if allowed, _ := limiter.Allow("address", now); !allowed {
			t.Fatal("a slot was refused before the limit was reached")
		}
	}

	// Three attempts are running, so a fourth is turned away before any of
	// them has finished. Counting only successes would let all of them
	// through and create too many accounts.
	if allowed, wait := limiter.Allow("address", now); allowed || wait <= 0 {
		t.Errorf("fourth in-flight attempt: allowed = %v, wait = %v; want refused with a wait", allowed, wait)
	}

	// Releasing the unfinished attempts frees the slots again, because none
	// of them created an account.
	for range openSignupLimit {
		limiter.Release("address")
	}
	if allowed, _ := limiter.Allow("address", now); !allowed {
		t.Error("released attempts still count against the limit")
	}
}

func TestSignupLimiterForgetsOldKeys(t *testing.T) {
	limiter := newSignupLimiter()
	now := time.Unix(1_700_000_000, 0).UTC()

	if allowed, _ := limiter.Allow("address", now); !allowed {
		t.Fatal("first sign-up was refused")
	}
	limiter.Release("address")
	if len(limiter.entries) != 0 {
		t.Errorf("an abandoned attempt left %d keys behind", len(limiter.entries))
	}

	for range openSignupLimit {
		if allowed, _ := limiter.Allow("address", now); !allowed {
			t.Fatal("sign-up was refused before the limit was reached")
		}
		limiter.Success("address", now)
	}

	// A later attempt prunes the successes that have fallen out of the window
	// and the key itself, so the map does not keep growing.
	if allowed, _ := limiter.Allow("address", now.Add(openSignupWindow+time.Second)); !allowed {
		t.Error("a key whose sign-ups left the window was still limited")
	}
	if len(limiter.entries) != 1 {
		t.Errorf("entries = %d after pruning, want just the new in-flight attempt", len(limiter.entries))
	}
}
