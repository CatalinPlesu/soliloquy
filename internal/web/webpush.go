package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/skorokithakis/soliloquy/internal/db"
	"github.com/skorokithakis/soliloquy/internal/ntfy"
	"github.com/skorokithakis/soliloquy/internal/webpush"
)

const (
	// maxPushRequestBytes bounds the subscribe and unsubscribe bodies. A
	// subscription is three short strings, so anything larger is not one.
	maxPushRequestBytes = 8 << 10
	// maxPushEndpointLength is the longest endpoint that is stored. Push
	// service endpoints are a few hundred characters.
	maxPushEndpointLength = 2048
	// maxPushKeyLength is the longest key that is stored. Both keys are
	// under a hundred characters.
	maxPushKeyLength = 255
)

// webPushSender sends one Web Push message to one subscription. It is an
// interface so tests can avoid the network.
type webPushSender interface {
	Send(ctx context.Context, subscription webpush.Subscription, message webpush.Message) error
}

// pushSubscriptionRequest is the body of POST /account/push/subscribe. Its
// shape is the browser's PushSubscription with the new-thread choice added.
type pushSubscriptionRequest struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	Threads bool `json:"threads"`
}

// pushEndpointRequest is the body of POST /account/push/unsubscribe.
type pushEndpointRequest struct {
	Endpoint string `json:"endpoint"`
}

// pushResponse is the success body of both push endpoints.
type pushResponse struct {
	OK bool `json:"ok"`
}

// handlePushSubscribe stores the browser's subscription for the member.
func (s *Server) handlePushSubscribe(w http.ResponseWriter, r *http.Request) {
	var request pushSubscriptionRequest
	if err := decodePushRequest(w, r, &request); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validatePushSubscription(&request); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	user := currentUser(r)
	err := s.db.SavePushSubscription(
		r.Context(), user.ID, request.Endpoint, request.Keys.P256dh, request.Keys.Auth, request.Threads, s.now(),
	)
	switch {
	case errors.Is(err, db.ErrPushSubscriberInactive):
		// The page shows push as on only when the server stored the row, so
		// an inactive member is told rather than shown a success.
		writeJSONError(w, http.StatusForbidden, "This account cannot receive pushes.")
	case err != nil:
		s.apiServerError(w, err)
	default:
		writeJSON(w, http.StatusOK, pushResponse{OK: true})
	}
}

// handlePushUnsubscribe removes the browser's subscription. Only a
// subscription of the signed-in member is removed, so a member cannot stop
// another member's pushes by sending their endpoint. The answer is a success
// whether or not a row was removed: the caller only wants to know that the
// browser is no longer subscribed, and an endpoint that was already gone
// (the push service may have expired it) satisfies that as well.
func (s *Server) handlePushUnsubscribe(w http.ResponseWriter, r *http.Request) {
	var request pushEndpointRequest
	if err := decodePushRequest(w, r, &request); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	request.Endpoint = strings.TrimSpace(request.Endpoint)
	if request.Endpoint == "" || len(request.Endpoint) > maxPushEndpointLength {
		writeJSONError(w, http.StatusBadRequest, "The subscription endpoint is missing or too long.")
		return
	}

	if _, err := s.db.DeletePushSubscription(r.Context(), currentUser(r).ID, request.Endpoint); err != nil {
		s.apiServerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pushResponse{OK: true})
}

// decodePushRequest reads a JSON body of at most maxPushRequestBytes. The
// error is a fixed message because a decoding error can quote the body, which
// holds the endpoint and keys.
func decodePushRequest(w http.ResponseWriter, r *http.Request, target any) error {
	body := http.MaxBytesReader(w, r.Body, maxPushRequestBytes)
	if err := json.NewDecoder(body).Decode(target); err != nil {
		return errors.New("Send a JSON object with the subscription.")
	}
	return nil
}

// validatePushSubscription checks the shape of a subscription. The endpoint
// and the auth key are secrets, so no error repeats a value from the request.
func validatePushSubscription(request *pushSubscriptionRequest) error {
	request.Endpoint = strings.TrimSpace(request.Endpoint)
	if request.Endpoint == "" || len(request.Endpoint) > maxPushEndpointLength {
		return errors.New("The subscription endpoint is missing or too long.")
	}
	parsed, err := url.Parse(request.Endpoint)
	// Push services are only reachable over https, and requiring it also
	// keeps the server from posting to the plain http services of a local
	// network.
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Hostname() == "" {
		return errors.New("The subscription endpoint must be an absolute https URL.")
	}

	for name, key := range map[string]string{"p256dh": request.Keys.P256dh, "auth": request.Keys.Auth} {
		if key == "" || len(key) > maxPushKeyLength || !isBase64(key) {
			return errors.New("The subscription is missing a valid " + name + " key.")
		}
	}
	return nil
}

// isBase64 reports whether value decodes as base64. Browsers encode the keys
// with either the standard or the URL alphabet, with or without padding.
func isBase64(value string) bool {
	value = strings.TrimRight(value, "=")
	if value == "" {
		return false
	}
	if _, err := base64.RawStdEncoding.DecodeString(value); err == nil {
		return true
	}
	_, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil
}

// pushWebNotification sends a personal notification to every browser the
// recipient subscribed. Like the ntfy push it runs in the background with a
// background context, so a slow or failing push neither delays nor fails the
// request that caused the notification.
func (s *Server) pushWebNotification(notification *db.Notification) {
	ctx := context.Background()
	subscriptions, err := s.db.ListPushSubscriptions(ctx, notification.RecipientID)
	if err != nil {
		slog.Error("load web push subscriptions", "user_id", notification.RecipientID, "error", err)
		return
	}

	message := webpush.Message{
		Title: s.pushTitle(ctx),
		Text:  notificationText(notification),
		URL:   s.absoluteURL(notificationPath(notification.ThreadPublicID, notification.CommentPublicID)),
	}
	s.sendWebPushes(subscriptions, message)
}

// notifyWebPushThread sends a push for a new thread to every browser that
// asked for them. The query leaves out the thread's author and inactive
// members. Like the ntfy notification it runs in the background, so it must
// not use the request context.
func (s *Server) notifyWebPushThread(thread *db.Thread) {
	ctx := context.Background()
	subscriptions, err := s.db.ListThreadPushSubscriptions(ctx, thread.AuthorID)
	if err != nil {
		slog.Error("load new thread web push subscriptions", "error", err)
		return
	}

	message := webpush.Message{
		Title: s.pushTitle(ctx),
		Text:  ntfy.NewThreadText(thread.Title, thread.AuthorName()),
		URL:   s.absoluteURL(threadPath(thread.PublicID)),
	}
	s.sendWebPushes(subscriptions, message)
}

// sendWebPushes delivers message to every subscription, each in its own
// goroutine so one slow push service does not hold up the others. A 404 or
// 410 means the push service no longer knows the subscription, because the
// browser unsubscribed or the service expired it, so that row is deleted;
// pushing to it again could only fail the same way.
func (s *Server) sendWebPushes(subscriptions []db.PushSubscription, message webpush.Message) {
	for _, subscription := range subscriptions {
		s.goBackground(func() {
			err := s.webPushes.Send(context.Background(), webPushSubscription(subscription), message)
			s.countDelivery(metricsTargetWebPush, err)
			if gone(err) {
				if err := s.db.DeletePushSubscriptionByEndpoint(context.Background(), subscription.Endpoint); err != nil {
					slog.Error("delete expired web push subscription", "user_id", subscription.UserID, "error", err)
				}
				return
			}
			if err != nil {
				slog.Error("send web push", "user_id", subscription.UserID, "error", err)
			}
		})
	}
}

// webPushSubscription converts a stored row into what the sender takes.
func webPushSubscription(subscription db.PushSubscription) webpush.Subscription {
	return webpush.Subscription{
		Endpoint: subscription.Endpoint,
		P256dh:   subscription.P256dh,
		Auth:     subscription.Auth,
	}
}

// gone reports whether err says the push service no longer knows the
// subscription.
func gone(err error) bool {
	var statusErr *webpush.StatusError
	return errors.As(err, &statusErr) && (statusErr.Code == http.StatusNotFound || statusErr.Code == http.StatusGone)
}
