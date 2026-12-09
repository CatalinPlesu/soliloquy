package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/skorokithakis/soliloquy/internal/db"
)

func enableOpenSignup(t *testing.T, server *Server) {
	t.Helper()

	settings := db.Settings{ForumName: db.DefaultForumName, OpenSignup: true}
	if err := server.db.SetSettings(context.Background(), settings); err != nil {
		t.Fatalf("enable open sign-up: %v", err)
	}
}

func TestOpenSignupIsHiddenWhenOff(t *testing.T) {
	server := newTestServer(t)
	ctx := context.Background()

	if response := doRequest(t, server, http.MethodGet, "/signup", nil, nil, ""); response.Code != http.StatusNotFound {
		t.Errorf("GET /signup status = %d, want %d", response.Code, http.StatusNotFound)
	}
	// The check tells strangers whether a username exists, so it must not
	// answer on a forum that never opened sign-up.
	if response := doRequest(t, server, http.MethodGet, "/signup/check?username=eve", nil, nil, ""); response.Code != http.StatusNotFound {
		t.Errorf("GET /signup/check status = %d, want %d", response.Code, http.StatusNotFound)
	}

	response := postForm(t, server, "/signup", url.Values{
		"username":         {"eve"},
		"password":         {testPassword},
		"confirm_password": {testPassword},
	}, nil)
	if response.Code != http.StatusNotFound {
		t.Errorf("POST /signup status = %d, want %d", response.Code, http.StatusNotFound)
	}

	user, err := server.db.UserByUsername(ctx, "eve")
	if err != nil {
		t.Fatalf("load user: %v", err)
	}
	if user != nil {
		t.Error("a sign-up created an account while the setting was off")
	}
}

func TestOpenSignupCreatesAccountWithoutInviter(t *testing.T) {
	server := newTestServer(t)
	enableOpenSignup(t, server)

	page := doRequest(t, server, http.MethodGet, "/signup", nil, nil, "")
	if page.Code != http.StatusOK {
		t.Fatalf("sign-up page status = %d, want %d", page.Code, http.StatusOK)
	}
	body := page.Body.String()
	for _, want := range []string{
		`class="card auth-card"`,
		`action="/signup"`,
		`name="username"`,
		`name="confirm_password"`,
		"3 to 20 characters",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("sign-up page does not contain %q", want)
		}
	}
	// There is no invite, so there is no inviter or chain to show.
	for _, unwanted := range []string{"invited you", "expires in"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("sign-up page contains %q without an invite", unwanted)
		}
	}

	response := postForm(t, server, "/signup", url.Values{
		"username":         {"Eve"},
		"password":         {testPassword},
		"confirm_password": {testPassword},
	}, nil)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/" {
		t.Fatalf("sign-up status = %d, Location = %q; want redirect to /", response.Code, response.Header().Get("Location"))
	}
	cookie := sessionCookie(t, response)

	user, err := server.db.UserByUsername(context.Background(), "eve")
	if err != nil || user == nil {
		t.Fatalf("load user: user = %v, err = %v", user, err)
	}
	if user.InvitedBy != nil {
		t.Errorf("InvitedBy = %v, want nil", user.InvitedBy)
	}
	if user.IsAdmin {
		t.Error("open sign-up created an admin")
	}

	home := doRequest(t, server, http.MethodGet, "/", nil, cookie, "")
	if home.Code != http.StatusOK || !strings.Contains(home.Body.String(), "eve") {
		t.Errorf("signed-in home: status = %d, body = %q", home.Code, home.Body.String())
	}

	// A signed-in visitor who opens the form is sent home, as the invite page
	// does.
	form := doRequest(t, server, http.MethodGet, "/signup", nil, cookie, "")
	if form.Code != http.StatusSeeOther || form.Header().Get("Location") != "/" {
		t.Errorf("signed-in sign-up page: status = %d, Location = %q; want redirect to /", form.Code, form.Header().Get("Location"))
	}
}

func TestOpenSignupLimitedPerAddress(t *testing.T) {
	server := newTestServer(t)
	enableOpenSignup(t, server)

	base := time.Unix(1_700_000_000, 0).UTC()
	server.now = func() time.Time { return base }

	signUp := func(username string) *httptest.ResponseRecorder {
		return postForm(t, server, "/signup", url.Values{
			"username":         {username},
			"password":         {testPassword},
			"confirm_password": {testPassword},
		}, nil)
	}

	for _, username := range []string{"alice", "bob", "carol"} {
		if response := signUp(username); response.Code != http.StatusSeeOther {
			t.Fatalf("sign-up %q status = %d, want %d", username, response.Code, http.StatusSeeOther)
		}
	}

	response := signUp("dave")
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("fourth sign-up status = %d, want %d", response.Code, http.StatusTooManyRequests)
	}
	if response.Header().Get("Retry-After") == "" {
		t.Error("throttled sign-up has no Retry-After header")
	}
	if !strings.Contains(response.Body.String(), openSignupMessage) {
		t.Errorf("throttled sign-up page does not contain %q", openSignupMessage)
	}

	dave, err := server.db.UserByUsername(context.Background(), "dave")
	if err != nil {
		t.Fatalf("load dave: %v", err)
	}
	if dave != nil {
		t.Error("a throttled sign-up created an account")
	}

	// The window slides: once the earlier sign-ups are more than an hour old,
	// the same address can sign up again.
	server.now = func() time.Time { return base.Add(time.Hour + time.Second) }
	if response := signUp("dave"); response.Code != http.StatusSeeOther {
		t.Errorf("sign-up after the window status = %d, want %d", response.Code, http.StatusSeeOther)
	}
}

func TestOpenSignupCountsOnlyCreatedAccounts(t *testing.T) {
	server := newTestServer(t)
	enableOpenSignup(t, server)

	// A visitor who mistypes the password several times has not used up a
	// sign-up, so the rejection must give the reservation back.
	for range openSignupLimit + 1 {
		response := postForm(t, server, "/signup", url.Values{
			"username":         {"alice"},
			"password":         {testPassword},
			"confirm_password": {"not" + testPassword},
		}, nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("mismatched password status = %d, want %d", response.Code, http.StatusBadRequest)
		}
	}

	response := postForm(t, server, "/signup", url.Values{
		"username":         {"alice"},
		"password":         {testPassword},
		"confirm_password": {testPassword},
	}, nil)
	if response.Code != http.StatusSeeOther {
		t.Errorf("sign-up after failed attempts status = %d, want %d", response.Code, http.StatusSeeOther)
	}
}

func TestLoginPageLinksToOpenSignup(t *testing.T) {
	server := newTestServer(t)

	body := doRequest(t, server, http.MethodGet, "/login", nil, nil, "").Body.String()
	if strings.Contains(body, `href="/signup"`) {
		t.Error("login page links to sign-up while open sign-up is off")
	}
	if !strings.Contains(body, "You need an invite link from a member.") {
		t.Error("login page no longer explains that an invite is needed")
	}

	enableOpenSignup(t, server)

	body = doRequest(t, server, http.MethodGet, "/login", nil, nil, "").Body.String()
	if !strings.Contains(body, `href="/signup">Sign up</a>`) {
		t.Error("login page does not link to sign-up while open sign-up is on")
	}
	if strings.Contains(body, "You need an invite link from a member.") {
		t.Error("login page still says an invite is needed while open sign-up is on")
	}
}

func TestAdminSettingsOpenSignup(t *testing.T) {
	server := newTestServer(t)
	admin := createTestUser(t, server, "admin", true)
	cookie := signIn(t, server, admin)

	page := doRequest(t, server, http.MethodGet, "/admin/settings", nil, cookie, "").Body.String()
	for _, want := range []string{
		`name="open_signup"`,
		"without an invite",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("settings page does not contain %q", want)
		}
	}

	response := postForm(t, server, "/admin/settings", url.Values{
		"forum_name":  {db.DefaultForumName},
		"open_signup": {"on"},
	}, cookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("save status = %d, want %d", response.Code, http.StatusSeeOther)
	}

	stored, err := server.db.Settings(context.Background())
	if err != nil {
		t.Fatalf("Settings: %v", err)
	}
	if !stored.OpenSignup {
		t.Error("open sign-up setting was not saved")
	}

	page = doRequest(t, server, http.MethodGet, "/admin/settings", nil, cookie, "").Body.String()
	if !strings.Contains(page, `name="open_signup" checked`) {
		t.Error("settings page does not show the saved open sign-up flag")
	}
}
