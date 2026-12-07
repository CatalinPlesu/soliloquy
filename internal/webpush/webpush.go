// Package webpush sends Web Push notifications to browser push services.
package webpush

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"syscall"
	"time"

	webpushgo "github.com/SherClockHolmes/webpush-go"
)

const (
	requestTimeout = 10 * time.Second
	// messageTTL is how many seconds a push service keeps a message for a
	// device that is offline. A day covers a phone that is off overnight but
	// still delivers a reply the next morning; a longer time would deliver
	// notifications long after the conversation has moved on.
	messageTTL = 24 * 60 * 60
)

// ErrPrivateAddress is the cause of a delivery that was refused because the
// subscription's endpoint resolves to a loopback, private, shared or
// link-local address.
var ErrPrivateAddress = errors.New("refusing to connect to a private address")

// sharedAddressSpace is 100.64.0.0/10 (RFC 6598), used for carrier-grade NAT
// and by many cloud networks for internal traffic. Go's IsPrivate does not
// cover it, so it is checked separately.
var sharedAddressSpace = &net.IPNet{IP: net.IP{100, 64, 0, 0}, Mask: net.CIDRMask(10, 32)}

// HTTPClient sends the notification request. webpush-go accepts any type with
// this method, which lets tests answer without a network.
type HTTPClient interface {
	Do(*http.Request) (*http.Response, error)
}

// Client sends messages signed with one VAPID key pair. A subscription only
// accepts messages signed by the key it was created with, so one client
// serves the whole server.
type Client struct {
	// HTTP sends the requests. nil uses the client built by NewClient,
	// which has the request timeout and the private-address guard.
	HTTP HTTPClient
	// AllowPrivateAddresses disables the guard that refuses endpoints on
	// loopback, private and link-local addresses. It exists for tests, which
	// use local servers.
	AllowPrivateAddresses bool

	publicKey  string
	privateKey string
	subscriber string
}

// NewClient returns a Client that signs pushes with the VAPID key pair. The
// subscriber is the URL identifying the application server in the signature.
// The HTTP client is built once here, so every send shares one connection
// pool and one private-address guard.
func NewClient(publicKey, privateKey, subscriber string) *Client {
	client := &Client{publicKey: publicKey, privateKey: privateKey, subscriber: subscriber}
	client.HTTP = client.guardedClient()
	return client
}

// Subscription is what a browser's PushManager.subscribe() returned.
type Subscription struct {
	// Endpoint is the push service URL for this browser. It is a secret:
	// anyone who knows it can send pushes to the browser.
	Endpoint string
	// P256dh and Auth are the browser's keys, base64 encoded as the browser
	// sent them.
	P256dh string
	Auth   string
}

// Message is the JSON payload of a push. The service worker reads it from
// notification.data: Title and Text are shown, and URL is the absolute address
// the notification opens.
type Message struct {
	Title string `json:"title"`
	Text  string `json:"text"`
	URL   string `json:"url"`
}

// StatusError reports a push response that was not a success. It deliberately
// keeps only the numeric code: the status text is controlled by the push
// service and could repeat the endpoint.
type StatusError struct {
	// Code is the HTTP status code. 404 and 410 mean the subscription no
	// longer exists.
	Code int
}

func (e *StatusError) Error() string {
	return "push service returned HTTP " + strconv.Itoa(e.Code)
}

// RequestError wraps a failure that produced no response, such as a transport
// error, an endpoint that cannot be parsed or a key that cannot be used. Its
// message is a fixed description, because the cause's text can repeat the
// endpoint: Go puts the request URL into its transport errors.
type RequestError struct {
	Err error
}

func (e *RequestError) Error() string {
	return failureReason(e.Err)
}

func (e *RequestError) Unwrap() error { return e.Err }

// failureReason returns an allowlisted description of a failed request. It
// never returns the cause's text because that text may contain the endpoint.
func failureReason(err error) string {
	if err == nil {
		return "request failed"
	}
	if errors.Is(err, ErrPrivateAddress) {
		return ErrPrivateAddress.Error()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timed out"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return "connection failed"
	}
	return "request failed"
}

// Send encrypts message for one subscription, signs it and posts it to the
// push service. The returned error never contains the endpoint.
func (c *Client) Send(ctx context.Context, subscription Subscription, message Message) error {
	payload, err := json.Marshal(message)
	if err != nil {
		return err
	}

	// webpush-go returns the raw response and the raw transport error, which
	// names the endpoint URL, so its results are converted here into errors
	// that are safe to log.
	response, err := webpushgo.SendNotificationWithContext(ctx, payload,
		&webpushgo.Subscription{
			Endpoint: subscription.Endpoint,
			Keys: webpushgo.Keys{
				P256dh: subscription.P256dh,
				Auth:   subscription.Auth,
			},
		},
		&webpushgo.Options{
			HTTPClient:      c.HTTP,
			Subscriber:      c.subscriber,
			VAPIDPublicKey:  c.publicKey,
			VAPIDPrivateKey: c.privateKey,
			TTL:             messageTTL,
		},
	)
	if err != nil {
		return &RequestError{Err: err}
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))

	if response.StatusCode < 200 || response.StatusCode > 299 {
		return &StatusError{Code: response.StatusCode}
	}
	return nil
}

// guardedClient returns the HTTP client the server sends with. It does not
// follow redirects, because a push service answers a delivery with 2xx and
// anything else is a failure; a 3xx is reported as one instead of chasing a
// Location that the server controls. Sends go to a few push services from
// many goroutines, so connections are pooled and reused, but the pool is
// bounded and drops connections that have been idle a while, so a push
// service that is no longer used does not keep sockets open forever.
func (c *Client) guardedClient() *http.Client {
	return &http.Client{
		Timeout: requestTimeout,
		Transport: &http.Transport{
			DialContext:           c.dialContext,
			TLSHandshakeTimeout:   requestTimeout,
			ResponseHeaderTimeout: requestTimeout,
			MaxIdleConns:          16,
			IdleConnTimeout:       30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// dialContext dials address, refusing the addresses the private-address
// guard blocks. The subscription endpoint is chosen by the member, so without
// the guard a member could make the server post to hosts that only it can
// reach. The check runs at connect time on the resolved address, so it
// covers DNS answers that change between requests.
func (c *Client) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: requestTimeout, Control: c.control}
	return dialer.DialContext(ctx, network, address)
}

// control is the net.Dialer.Control hook. It sees the address after DNS
// resolution, so it checks the IP the endpoint's host actually points at.
func (c *Client) control(_ string, address string, _ syscall.RawConn) error {
	if c.AllowPrivateAddresses {
		return nil
	}

	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("parse dial address: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("unparseable dial address")
	}
	if blockedIP(ip) {
		return fmt.Errorf("%w %s", ErrPrivateAddress, host)
	}
	return nil
}

// blockedIP reports whether ip must not be connected to. IPv4-mapped IPv6
// addresses are reduced to IPv4 first, so the loopback, private and link-local
// checks cover them too. 169.254.169.254, the cloud metadata service, is
// link-local and therefore blocked.
func blockedIP(ip net.IP) bool {
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		sharedAddressSpace.Contains(ip) ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() ||
		ip.Equal(net.IPv4bcast)
}
