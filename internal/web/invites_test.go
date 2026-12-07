package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/skorokithakis/soliloquy/internal/db"
)

func TestTreeRedirectsToInvites(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	response := doRequest(t, server, http.MethodGet, "/tree", nil, cookie, "")
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/invites" {
		t.Errorf("status = %d, Location = %q; want redirect to /invites", response.Code, response.Header().Get("Location"))
	}
}

func TestInvitesPageShowsTreeAndLinkStates(t *testing.T) {
	server := newTestServer(t)
	ctx := context.Background()
	now := server.now()

	admin := createTestUser(t, server, "admin", true)
	bob := createInvitedTestUser(t, server, "bob", false, admin)
	createInvitedTestUser(t, server, "anna", false, admin)

	for _, invite := range []struct {
		token string
		at    time.Time
	}{
		{token: "active-token-12345678", at: now},
		{token: "expired-token-1234567", at: now.Add(-8 * 24 * time.Hour)},
		{token: "used-carol-token-1234", at: now},
		{token: "used-dave-token-12345", at: now},
	} {
		if err := server.db.CreateInvite(ctx, invite.token, &bob.ID, false, 1, db.InviteLifetime, invite.at); err != nil {
			t.Fatalf("CreateInvite %q: %v", invite.token, err)
		}
	}

	if _, err := server.db.RedeemInvite(ctx, "used-carol-token-1234", "carol", testPasswordHash, now); err != nil {
		t.Fatalf("RedeemInvite carol: %v", err)
	}
	dave, err := server.db.RedeemInvite(ctx, "used-dave-token-12345", "dave", testPasswordHash, now)
	if err != nil {
		t.Fatalf("RedeemInvite dave: %v", err)
	}
	eve := createInvitedTestUser(t, server, "eve", false, bob)
	if _, err := server.db.DisableUser(ctx, eve.ID, now); err != nil {
		t.Fatalf("disable eve: %v", err)
	}
	if err := server.db.DeleteAccount(ctx, dave.ID, now); err != nil {
		t.Fatalf("delete dave: %v", err)
	}

	cookie := signIn(t, server, bob)
	body := doRequest(t, server, http.MethodGet, "/invites", nil, cookie, "").Body.String()

	for _, want := range []string{
		">├── </span>",
		">│   ├── </span>",
		`<a class="nm" href="/u/bob">bob</a>`,
		`<a class="nm" href="/u/carol">carol</a>`,
		"[deleted user]",
		"5 accounts, 1 deleted · 1 disabled",
		`class="flag a">admin</span>`,
		`class="flag you">you</span>`,
		`class="flag">disabled</span>`,
		"unused · 7d left",
		"expired " + now.Add(-24*time.Hour).UTC().Format("2006-01-02"),
		"used</span> by carol",
		"used</span> by [deleted user]",
		`data-copy="http://forum.test/invite/active-token-12345678"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("invites page does not contain %q", want)
		}
	}

	if strings.Contains(body, "/admin/users/") {
		t.Error("invites page contains admin controls")
	}
}

func TestInvitesPageSingleColumnOrder(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	body := doRequest(t, server, http.MethodGet, "/invites", nil, cookie, "").Body.String()

	// The invite panel sits above the tree, which sits above the links panel.
	order := []string{
		"Everyone here was invited by someone.",
		`id="invite-heading"`,
		`aria-label="Invite tree"`,
		`id="links-heading"`,
	}
	last := -1
	for _, marker := range order {
		index := strings.Index(body, marker)
		if index < 0 {
			t.Fatalf("invites page does not contain %q", marker)
		}
		if index < last {
			t.Errorf("%q appears before the previous block; want intro, invite panel, tree, links", marker)
		}
		last = index
	}

	for _, want := range []string{"invites-layout", "invites-side"} {
		if strings.Contains(body, want) {
			t.Errorf("invites page still uses the old side-by-side layout class %q", want)
		}
	}
}

func TestInvitesOlderLinksRemainReachable(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)
	ctx := context.Background()
	now := server.now()

	for _, invite := range []struct {
		token string
		at    time.Time
	}{
		{token: "older-invite-token", at: now},
		{token: "newer-invite-token", at: now.Add(time.Minute)},
	} {
		if err := server.db.CreateInvite(ctx, invite.token, &alice.ID, false, 1, db.InviteLifetime, invite.at); err != nil {
			t.Fatalf("CreateInvite %q: %v", invite.token, err)
		}
	}

	body := doRequest(t, server, http.MethodGet, "/invites", nil, cookie, "").Body.String()
	for _, token := range []string{"older-invite-token", "newer-invite-token"} {
		url := testBaseURL + "/invite/" + token
		if !strings.Contains(body, `href="`+url+`"`) {
			t.Errorf("invites page does not link unused invite %q", token)
		}
	}
}

func TestInvitesPageEmptyLinks(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	body := doRequest(t, server, http.MethodGet, "/invites", nil, cookie, "").Body.String()
	for _, want := range []string{
		"Create a link to invite someone.",
		"You have no invite links yet.",
		"1 account, 0 deleted · 0 disabled",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("empty invites page does not contain %q", want)
		}
	}
}

func TestInvitesPageLinkSummary(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	response := postForm(t, server, "/invites", url.Values{"uses": {"1"}, "days": {"7"}}, cookie)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/invites" {
		t.Fatalf("create invite status = %d, Location = %q", response.Code, response.Header().Get("Location"))
	}

	invites, err := server.db.ListInvites(context.Background(), alice.ID)
	if err != nil || len(invites) != 1 {
		t.Fatalf("ListInvites = %v, %v; want 1", invites, err)
	}
	if invites[0].UseCount != 0 || invites[0].CreatedBy == nil || *invites[0].CreatedBy != alice.ID {
		t.Errorf("created invite = %+v", invites[0])
	}

	body := doRequest(t, server, http.MethodGet, "/invites", nil, cookie, "").Body.String()
	if !strings.Contains(body, fmt.Sprintf(`data-copy="%s/invite/%s"`, testBaseURL, invites[0].Token)) {
		t.Error("newest invite URL is not shown with a copy button")
	}
}

func TestCreateInviteAcceptsOnlyOfferedLimits(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)
	ctx := context.Background()

	response := postForm(t, server, "/invites", url.Values{"uses": {"5"}, "days": {"30"}}, cookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("create 5-use 30-day link status = %d", response.Code)
	}
	invites, err := server.db.ListInvites(ctx, alice.ID)
	if err != nil || len(invites) != 1 {
		t.Fatalf("ListInvites = %v, %v; want 1", invites, err)
	}
	if invites[0].MaxUses != 5 {
		t.Errorf("max_uses = %d, want 5", invites[0].MaxUses)
	}
	if got := invites[0].ExpiresAt.Sub(invites[0].CreatedAt); got != 30*24*time.Hour {
		t.Errorf("link lasts %v, want 30 days", got)
	}

	// Anything other than the offered choices is refused, and a request that
	// sends nothing is refused too: the limits are chosen, not defaulted.
	for name, form := range map[string]url.Values{
		"no values":     nil,
		"unknown uses":  {"uses": {"2"}, "days": {"7"}},
		"unlimited":     {"uses": {"0"}, "days": {"7"}},
		"negative days": {"uses": {"5"}, "days": {"-1"}},
		"not a number":  {"uses": {"five"}, "days": {"7"}},
		"extra uses":    {"uses": {"5 5"}, "days": {"7"}},
	} {
		response := postForm(t, server, "/invites", form, cookie)
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", name, response.Code)
		}
	}

	invites, err = server.db.ListInvites(ctx, alice.ID)
	if err != nil || len(invites) != 1 {
		t.Fatalf("ListInvites after refused requests = %d invites, %v; want the one valid link", len(invites), err)
	}
}

func TestRevokeInviteStopsLinkAndKeepsHistory(t *testing.T) {
	server := newTestServer(t)
	ctx := context.Background()
	now := server.now()

	alice := createTestUser(t, server, "alice", false)
	mallory := createTestUser(t, server, "mallory", false)
	cookie := signIn(t, server, alice)

	if err := server.db.CreateInvite(ctx, "shared-token", &alice.ID, false, 5, db.InviteLifetime, now); err != nil {
		t.Fatalf("create shared link: %v", err)
	}
	if _, err := server.db.RedeemInvite(ctx, "shared-token", "bob", testPasswordHash, now); err != nil {
		t.Fatalf("first use: %v", err)
	}
	if err := server.db.CreateInvite(ctx, "fresh-token", &alice.ID, false, 1, db.InviteLifetime, now); err != nil {
		t.Fatalf("create fresh link: %v", err)
	}
	if err := server.db.CreateInvite(ctx, "stranger-token", &mallory.ID, false, 5, db.InviteLifetime, now); err != nil {
		t.Fatalf("create mallory's link: %v", err)
	}

	// Only the creator's session can revoke; the query is bound to them.
	malloryCookie := signIn(t, server, mallory)
	response := postForm(t, server, "/invites/stranger-token/revoke", nil, malloryCookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("mallory revoking own link status = %d", response.Code)
	}
	if _, err := server.db.ActiveInvite(ctx, "shared-token", now.Add(time.Second)); err != nil {
		t.Fatalf("shared link after mallory's session revoked something else: %v", err)
	}
	response = postForm(t, server, "/invites/shared-token/revoke", nil, malloryCookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("stranger revoke status = %d", response.Code)
	}
	if _, err := server.db.ActiveInvite(ctx, "shared-token", now.Add(time.Second)); err != nil {
		t.Fatalf("shared link revoked by a stranger: %v", err)
	}

	response = postForm(t, server, "/invites/shared-token/revoke", nil, cookie)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/invites" {
		t.Fatalf("revoke status = %d, Location = %q; want redirect to /invites", response.Code, response.Header().Get("Location"))
	}
	if _, err := server.db.ActiveInvite(ctx, "shared-token", now.Add(time.Second)); !errors.Is(err, db.ErrInviteInvalid) {
		t.Errorf("ActiveInvite on revoked link error = %v, want ErrInviteInvalid", err)
	}
	if _, err := server.db.RedeemInvite(ctx, "shared-token", "carol", testPasswordHash, now.Add(time.Second)); !errors.Is(err, db.ErrInviteInvalid) {
		t.Errorf("RedeemInvite on revoked link error = %v, want ErrInviteInvalid", err)
	}

	// The history stays on the page, with no way left to revoke it again.
	body := doRequest(t, server, http.MethodGet, "/invites", nil, cookie, "").Body.String()
	for _, want := range []string{
		"1/5 used · revoked",
		"by bob",
		`action="/invites/fresh-token/revoke"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("invites page after revoke does not contain %q", want)
		}
	}
	if strings.Contains(body, `action="/invites/shared-token/revoke"`) {
		t.Error("revoked link still shows a revoke button")
	}
}

func TestInvitesPageShowsMultiUseProgress(t *testing.T) {
	server := newTestServer(t)
	ctx := context.Background()
	now := server.now()

	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	for _, invite := range []struct {
		token string
		uses  int
	}{
		{token: "partial-token", uses: 5},
		{token: "full-token", uses: 1},
	} {
		if err := server.db.CreateInvite(ctx, invite.token, &alice.ID, false, invite.uses, db.InviteLifetime, now); err != nil {
			t.Fatalf("create %q: %v", invite.token, err)
		}
	}
	if _, err := server.db.RedeemInvite(ctx, "partial-token", "bob", testPasswordHash, now); err != nil {
		t.Fatalf("first use: %v", err)
	}
	carol, err := server.db.RedeemInvite(ctx, "partial-token", "carol", testPasswordHash, now)
	if err != nil {
		t.Fatalf("second use: %v", err)
	}
	if err := server.db.DeleteAccount(ctx, carol.ID, now); err != nil {
		t.Fatalf("delete carol: %v", err)
	}
	if _, err := server.db.RedeemInvite(ctx, "full-token", "dave", testPasswordHash, now); err != nil {
		t.Fatalf("use single link: %v", err)
	}

	body := doRequest(t, server, http.MethodGet, "/invites", nil, cookie, "").Body.String()
	for _, want := range []string{
		"Works up to 5 times. Expires in 7 days. You show as their inviter in the tree.",
		"2/5 used · 7d left · by bob, [deleted user]",
		`<span class="ok">used</span> by dave`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("invites page does not contain %q", want)
		}
	}

	// A fresh single-use link still gets the original wording.
	postForm(t, server, "/invites", url.Values{"uses": {"1"}, "days": {"7"}}, cookie)
	body = doRequest(t, server, http.MethodGet, "/invites", nil, cookie, "").Body.String()
	for _, want := range []string{
		"Works once. Expires in 7 days.",
		"1 use",
		"7 days",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("invites page does not contain %q", want)
		}
	}
}
