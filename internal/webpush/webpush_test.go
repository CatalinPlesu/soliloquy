package webpush

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	webpushgo "github.com/SherClockHolmes/webpush-go"
)

const testEndpoint = "https://push.example/subscriptions/a-secret-endpoint"

// testSubscription returns a subscription whose p256dh key is a real P-256
// point, so that the encryption succeeds the way it does for a browser's key.
func testSubscription(t *testing.T) Subscription {
	t.Helper()

	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return Subscription{
		Endpoint: testEndpoint,
		P256dh:   base64.RawURLEncoding.EncodeToString(elliptic.Marshal(elliptic.P256(), private.X, private.Y)),
		Auth:     base64.RawURLEncoding.EncodeToString([]byte("sixteen byte key")),
	}
}

func testClient() *Client {
	privateKey, publicKey, err := webpushgo.GenerateVAPIDKeys()
	if err != nil {
		panic(err)
	}
	return NewClient(publicKey, privateKey, "https://forum.example")
}

// fakeHTTPClient answers every request with one status and can fail like a
// transport does.
type fakeHTTPClient struct {
	status  int
	err     error
	request *http.Request
}

func (f *fakeHTTPClient) Do(request *http.Request) (*http.Response, error) {
	f.request = request
	if f.err != nil {
		return nil, f.err
	}
	return &http.Response{
		StatusCode: f.status,
		Body:       http.NoBody,
		Header:     make(http.Header),
		Request:    request,
	}, nil
}

func TestSendReportsStatusWithoutTheEndpoint(t *testing.T) {
	for _, status := range []int{http.StatusCreated, http.StatusNotFound, http.StatusGone, http.StatusForbidden, http.StatusMovedPermanently} {
		client := testClient()
		client.HTTP = &fakeHTTPClient{status: status}

		err := client.Send(context.Background(), testSubscription(t), Message{Title: "Forum", Text: "hello", URL: "https://forum.example/t"})
		switch {
		case status == http.StatusCreated:
			if err != nil {
				t.Errorf("HTTP %d: Send = %v, want success", status, err)
			}
		default:
			var statusErr *StatusError
			if !errors.As(err, &statusErr) || statusErr.Code != status {
				t.Errorf("HTTP %d: Send = %v, want a %d status error", status, err, status)
			}
		}
		if strings.Contains(errText(err), testEndpoint) {
			t.Errorf("HTTP %d: error %q repeats the endpoint", status, errText(err))
		}
	}
}

func TestSendHidesTheEndpointOfATransportFailure(t *testing.T) {
	client := testClient()
	// Go's transport errors name the request URL, as this one does.
	client.HTTP = &fakeHTTPClient{err: &url.Error{Op: "Post", URL: testEndpoint, Err: errors.New("connection refused")}}

	err := client.Send(context.Background(), testSubscription(t), Message{})
	if err == nil {
		t.Fatal("a failed request returned no error")
	}
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || err.Error() != "request failed" {
		t.Errorf("Send = %v, want a request error described as request failed", err)
	}
	if strings.Contains(err.Error(), testEndpoint) {
		t.Errorf("error %q repeats the endpoint", err)
	}
}

func TestSendRefusesPrivateAddresses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	subscription := testSubscription(t)
	subscription.Endpoint = server.URL
	if !strings.HasPrefix(subscription.Endpoint, "http://127.0.0.1:") {
		t.Fatalf("test server URL %q is not on loopback", subscription.Endpoint)
	}

	client := testClient()
	err := client.Send(context.Background(), subscription, Message{})
	if !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("Send to a loopback endpoint = %v, want a refused private address", err)
	}
	if strings.Contains(err.Error(), subscription.Endpoint) {
		t.Errorf("error %q repeats the endpoint", err)
	}

	// With the guard off the request reaches the server, and its headers show
	// what the push service receives.
	client.AllowPrivateAddresses = true
	if err := client.Send(context.Background(), subscription, Message{}); err != nil {
		t.Fatalf("Send with the guard off: %v", err)
	}
}

func TestBlockedIP(t *testing.T) {
	tests := []struct {
		ip      string
		blocked bool
	}{
		{ip: "127.0.0.1", blocked: true},
		{ip: "10.0.0.1", blocked: true},
		{ip: "169.254.169.254", blocked: true},
		// Shared address space (RFC 6598), which IsPrivate does not cover.
		{ip: "100.64.0.1", blocked: true},
		{ip: "100.127.255.254", blocked: true},
		{ip: "100.128.0.1", blocked: false},
		{ip: "100.63.255.255", blocked: false},
		{ip: "8.8.8.8", blocked: false},
	}

	for _, test := range tests {
		if got := blockedIP(net.ParseIP(test.ip)); got != test.blocked {
			t.Errorf("blockedIP(%s) = %t, want %t", test.ip, got, test.blocked)
		}
	}
}

func TestSendSignsWithVapidAndSetsTTL(t *testing.T) {
	client := testClient()
	sender := &fakeHTTPClient{status: http.StatusCreated}
	client.HTTP = sender

	if err := client.Send(context.Background(), testSubscription(t), Message{Title: "Forum", Text: "hello", URL: "https://forum.example/t"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	request := sender.request
	if request.Method != http.MethodPost || request.URL.String() != testEndpoint {
		t.Errorf("request = %s %s, want POST to the endpoint", request.Method, request.URL)
	}
	if authorization := request.Header.Get("Authorization"); !strings.HasPrefix(authorization, "vapid t=") {
		t.Errorf("Authorization = %q, want the vapid scheme", authorization)
	}
	if ttl := request.Header.Get("TTL"); ttl != "86400" {
		t.Errorf("TTL = %q, want a day in seconds", ttl)
	}
	if encoding := request.Header.Get("Content-Encoding"); encoding != "aes128gcm" {
		t.Errorf("Content-Encoding = %q", encoding)
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
