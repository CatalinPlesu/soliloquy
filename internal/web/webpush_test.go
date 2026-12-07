package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skorokithakis/soliloquy/internal/config"
	"github.com/skorokithakis/soliloquy/internal/db"
	"github.com/skorokithakis/soliloquy/internal/webpush"
)

// webPushRequest is one message the fake sender was asked to send.
type webPushRequest struct {
	Endpoint string
	Message  webpush.Message
}

// fakeWebPushSender records pushes instead of sending them. It is set on the
// server so tests never contact a push service.
type fakeWebPushSender struct {
	mu       sync.Mutex
	errs     map[string]error
	sent     chan webPushRequest
	requests []webPushRequest
}

func newFakeWebPushSender() *fakeWebPushSender {
	return &fakeWebPushSender{
		errs: map[string]error{},
		sent: make(chan webPushRequest, 32),
	}
}

func (f *fakeWebPushSender) Send(_ context.Context, subscription webpush.Subscription, message webpush.Message) error {
	f.mu.Lock()
	f.requests = append(f.requests, webPushRequest{Endpoint: subscription.Endpoint, Message: message})
	f.mu.Unlock()
	f.sent <- webPushRequest{Endpoint: subscription.Endpoint, Message: message}
	return f.errs[subscription.Endpoint]
}

func (f *fakeWebPushSender) received(t *testing.T, count int) []webPushRequest {
	t.Helper()

	requests := make([]webPushRequest, 0, count)
	for len(requests) < count {
		select {
		case request := <-f.sent:
			requests = append(requests, request)
		case <-time.After(2 * time.Second):
			t.Fatalf("received %d pushes, want %d", len(requests), count)
		}
	}
	return requests
}

// subscribeBrowser stores a subscription for the member directly, the way the
// subscribe endpoint does for a browser.
func subscribeBrowser(t *testing.T, server *Server, user *db.User, endpoint string, threads bool) {
	t.Helper()

	if err := server.db.SavePushSubscription(context.Background(), user.ID, endpoint, "key-of-"+endpoint, "auth-of-"+endpoint, threads, server.now()); err != nil {
		t.Fatalf("subscribe %s: %v", endpoint, err)
	}
}

func storedEndpoints(t *testing.T, server *Server, user *db.User) []string {
	t.Helper()

	subscriptions, err := server.db.ListPushSubscriptions(context.Background(), user.ID)
	if err != nil {
		t.Fatalf("ListPushSubscriptions: %v", err)
	}
	endpoints := []string{}
	for _, subscription := range subscriptions {
		endpoints = append(endpoints, subscription.Endpoint)
	}
	return endpoints
}

func postJSON(t *testing.T, server *Server, path string, body any, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()

	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", testBaseURL)
	if cookie != nil {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	return response
}

func TestWebPushSubscribeAndUnsubscribe(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	bob := createTestUser(t, server, "bob", false)
	aliceCookie := signIn(t, server, alice)
	bobCookie := signIn(t, server, bob)
	endpoint := "https://push.example/subscriptions/phone"
	// A browser's keys are base64url without padding: 87 characters for the
	// 65-byte P-256 point and 22 for the 16-byte auth secret.
	keys := map[string]string{"p256dh": strings.Repeat("BFw", 29), "auth": strings.Repeat("x", 22)}

	// The account page gives the browser the key it subscribes with.
	page := doRequest(t, server, http.MethodGet, "/account", nil, aliceCookie, "").Body.String()
	if !strings.Contains(page, `data-web-push-key="`+server.webPushPublicKey+`"`) {
		t.Errorf("account page does not carry the VAPID public key in data-web-push-key")
	}

	response := postJSON(t, server, "/account/push/subscribe", map[string]any{
		"endpoint": endpoint, "keys": keys, "threads": true,
	}, aliceCookie)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"ok":true`) {
		t.Fatalf("subscribe status = %d, body %s", response.Code, response.Body.String())
	}
	subscriptions, err := server.db.ListPushSubscriptions(context.Background(), alice.ID)
	if err != nil || len(subscriptions) != 1 {
		t.Fatalf("stored subscriptions = %+v, err %v", subscriptions, err)
	}
	stored := subscriptions[0]
	if !stored.Threads || stored.P256dh != keys["p256dh"] || stored.Auth != keys["auth"] {
		t.Errorf("stored subscription = %+v", stored)
	}

	// Subscribing again updates the same row instead of adding one.
	response = postJSON(t, server, "/account/push/subscribe", map[string]any{
		"endpoint": endpoint, "keys": keys, "threads": false,
	}, aliceCookie)
	if response.Code != http.StatusOK {
		t.Fatalf("second subscribe status = %d", response.Code)
	}
	if subscriptions, err = server.db.ListPushSubscriptions(context.Background(), alice.ID); err != nil || len(subscriptions) != 1 || subscriptions[0].Threads {
		t.Errorf("subscriptions after re-subscribing = %+v, err %v", subscriptions, err)
	}

	// The same browser signed in as someone else moves the subscription.
	response = postJSON(t, server, "/account/push/subscribe", map[string]any{
		"endpoint": endpoint, "keys": keys, "threads": false,
	}, bobCookie)
	if response.Code != http.StatusOK {
		t.Fatalf("subscribe as bob status = %d", response.Code)
	}
	if got := storedEndpoints(t, server, alice); len(got) != 0 {
		t.Errorf("alice still owns %v", got)
	}

	// Only the owner can remove it.
	response = postJSON(t, server, "/account/push/unsubscribe", map[string]string{"endpoint": endpoint}, aliceCookie)
	if response.Code != http.StatusOK {
		t.Fatalf("unsubscribe as alice status = %d", response.Code)
	}
	if got := storedEndpoints(t, server, bob); len(got) != 1 {
		t.Errorf("bob's subscription was removed by alice: %v", got)
	}
	response = postJSON(t, server, "/account/push/unsubscribe", map[string]string{"endpoint": endpoint}, bobCookie)
	if response.Code != http.StatusOK {
		t.Fatalf("unsubscribe as bob status = %d", response.Code)
	}
	if got := storedEndpoints(t, server, bob); len(got) != 0 {
		t.Errorf("bob's subscription was not removed: %v", got)
	}

	// An endpoint that is not https, or a key that is not base64, is refused
	// and the refusal does not repeat the endpoint.
	for name, body := range map[string]map[string]any{
		"http endpoint": {"endpoint": "http://push.example/secret-endpoint", "keys": keys},
		"relative":      {"endpoint": "/push/secret-endpoint", "keys": keys},
		"bad key":       {"endpoint": endpoint, "keys": map[string]string{"p256dh": "not base64!", "auth": "abc"}},
		"missing keys":  {"endpoint": endpoint},
	} {
		response := postJSON(t, server, "/account/push/subscribe", body, aliceCookie)
		if response.Code != http.StatusBadRequest || !strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
			t.Errorf("%s: status = %d, Content-Type %q", name, response.Code, response.Header().Get("Content-Type"))
		}
		if body := response.Body.String(); !strings.Contains(body, `"error"`) || strings.Contains(body, "secret-endpoint") {
			t.Errorf("%s: body = %s", name, body)
		}
	}
	if got := storedEndpoints(t, server, alice); len(got) != 0 {
		t.Errorf("a refused subscription was stored: %v", got)
	}

	response = postJSON(t, server, "/account/push/subscribe", map[string]string{"endpoint": "no keys"}, aliceCookie)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"error"`) {
		t.Errorf("request without keys: status = %d, body %s", response.Code, response.Body.String())
	}

	// The same session and origin rules as every other account POST apply.
	if response := postJSON(t, server, "/account/push/subscribe", map[string]any{"endpoint": endpoint, "keys": keys}, nil); response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/login" {
		t.Errorf("signed-out subscribe status = %d, Location %q, want a redirect to /login", response.Code, response.Header().Get("Location"))
	}
	request := httptest.NewRequest(http.MethodPost, "/account/push/unsubscribe", strings.NewReader(`{"endpoint":"https://push.example/x"}`))
	request.AddCookie(aliceCookie)
	request.Header.Set("Origin", "https://attacker.example")
	response = httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Errorf("cross-origin unsubscribe status = %d, want %d", response.Code, http.StatusForbidden)
	}
}

func TestWebPushPersonalNotification(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	bob := createTestUser(t, server, "bob", false)
	bobCookie := signIn(t, server, bob)
	sender := newFakeWebPushSender()
	server.webPushes = sender

	// One member, two browsers. Bob's browser only gets the pushes for his
	// own notifications.
	subscribeBrowser(t, server, alice, "https://push.example/alice-phone", false)
	subscribeBrowser(t, server, alice, "https://push.example/alice-desktop", false)
	subscribeBrowser(t, server, bob, "https://push.example/bob", false)

	thread := createThreadDirect(t, server, alice, "Thread", "", "body", server.now())
	response := postForm(t, server, threadPath(thread.PublicID)+"/comments", url.Values{"body": {"hello"}}, bobCookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("comment status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	commentID := anchorPublicID(t, response.Header().Get("Location"))

	pushes := sender.received(t, 2)
	want := webpush.Message{
		Title: db.DefaultForumName,
		Text:  "bob commented on your thread Thread",
		URL:   testBaseURL + commentPagePath(commentID),
	}
	seen := map[string]bool{}
	for _, push := range pushes {
		seen[push.Endpoint] = true
		if push.Message != want {
			t.Errorf("push to %s = %+v, want %+v", push.Endpoint, push.Message, want)
		}
	}
	if len(seen) != 2 || !seen["https://push.example/alice-phone"] || !seen["https://push.example/alice-desktop"] {
		t.Errorf("pushes went to %v, want alice's two browsers only", seen)
	}
	server.waitBackground()
	if got := len(sender.requests); got != 2 {
		t.Errorf("bob's browser got a push for his own comment: %d pushes in total", got)
	}
}

func TestWebPushNewThread(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	bob := createTestUser(t, server, "bob", false)
	carol := createTestUser(t, server, "carol", false)
	dave := createTestUser(t, server, "dave", false)
	aliceCookie := signIn(t, server, alice)
	sender := newFakeWebPushSender()
	server.webPushes = sender

	subscribeBrowser(t, server, alice, "https://push.example/alice", true)
	subscribeBrowser(t, server, bob, "https://push.example/bob", true)
	subscribeBrowser(t, server, carol, "https://push.example/carol", false)
	subscribeBrowser(t, server, dave, "https://push.example/dave", true)
	if _, err := server.db.DisableUser(context.Background(), dave.ID, server.now()); err != nil {
		t.Fatalf("DisableUser: %v", err)
	}

	response := postForm(t, server, "/threads", url.Values{"title": {"A new thread"}, "body": {"body"}}, aliceCookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("create status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	location := response.Header().Get("Location")

	pushes := sender.received(t, 1)
	want := webpush.Message{
		Title: db.DefaultForumName,
		Text:  "New thread: A new thread\nby alice",
		URL:   testBaseURL + location,
	}
	if pushes[0].Endpoint != "https://push.example/bob" || pushes[0].Message != want {
		t.Errorf("push = %+v, want %+v to bob's browser", pushes[0], want)
	}
	server.waitBackground()
	// Alice is the author, Carol did not opt in and Dave is disabled.
	if got := len(sender.requests); got != 1 {
		t.Errorf("%d new-thread pushes were sent, want bob's only", got)
	}
}

func TestWebPushGoneSubscriptionIsDeleted(t *testing.T) {
	server := newMetricsServer(t, config.Config{MetricsToken: testMetricsToken})
	alice := createTestUser(t, server, "alice", false)
	sender := newFakeWebPushSender()
	server.webPushes = sender
	sender.errs["https://push.example/not-found"] = &webpush.StatusError{Code: http.StatusNotFound}
	sender.errs["https://push.example/gone"] = &webpush.StatusError{Code: http.StatusGone}
	sender.errs["https://push.example/refused"] = &webpush.StatusError{Code: http.StatusForbidden}

	subscribeBrowser(t, server, alice, "https://push.example/not-found", false)
	subscribeBrowser(t, server, alice, "https://push.example/gone", false)
	subscribeBrowser(t, server, alice, "https://push.example/refused", false)
	subscribeBrowser(t, server, alice, "https://push.example/fine", false)

	server.pushWebNotification(&db.Notification{RecipientID: alice.ID, Kind: db.NotificationReply, ActorUsername: "bob", ThreadTitle: "Thread", ThreadPublicID: "abc"})
	server.waitBackground()

	// The push service forgot two subscriptions and refused one; only the
	// refused one is worth another try.
	if got := storedEndpoints(t, server, alice); len(got) != 2 || got[0] != "https://push.example/refused" || got[1] != "https://push.example/fine" {
		t.Errorf("subscriptions after pushing = %v", got)
	}
	body := scrapeMetrics(t, server)
	for _, want := range []string{
		`soliloquy_outbound_deliveries_total{result="failure",target="webpush"} 3`,
		`soliloquy_outbound_deliveries_total{result="success",target="webpush"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics missing %q", want)
		}
	}
}
