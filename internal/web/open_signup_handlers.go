package web

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/skorokithakis/soliloquy/internal/db"
)

// openSignupMessage is shown when a visitor has used up their open sign-ups
// for now. It is deliberately vague about the exact limit and the wait, so the
// page does not advertise the numbers to someone probing them.
const openSignupMessage = "Too many sign-ups from your address. Try again later."

// handleOpenSignupPage shows the sign-up form for a forum that lets anyone
// join. Without the admin setting the route does not exist, so a forum that
// never turned it on looks exactly as it did before the feature existed.
func (s *Server) handleOpenSignupPage(w http.ResponseWriter, r *http.Request) {
	if !s.openSignupEnabled(w, r) {
		return
	}
	if currentUser(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	s.render(w, "signup", signupPageData{
		PageData: s.pageData(r, "Sign up"),
		Valid:    true,
		Open:     true,
	})
}

func (s *Server) handleOpenSignup(w http.ResponseWriter, r *http.Request) {
	if !s.openSignupEnabled(w, r) {
		return
	}
	if currentUser(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	// Read the body before reserving a limiter slot, so a client that trickles
	// the form cannot hold a reservation open. The limit still comes before
	// the password is hashed, because a blocked request must stay cheap.
	if err := r.ParseForm(); err != nil {
		s.renderOpenSignup(w, r, http.StatusBadRequest, "", "The form could not be read. Please try again.")
		return
	}

	key := s.clientAddressKey(r)
	now := s.now()

	if allowed, wait := s.signupLimit.Allow(key, now); !allowed {
		seconds := int((wait + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		s.renderOpenSignup(w, r, http.StatusTooManyRequests, "", openSignupMessage)
		return
	}

	// Every path from here to the account being created has to give the slot
	// back, or a visitor's typos would use up their sign-ups.
	reserved := true
	defer func() {
		if reserved {
			s.signupLimit.Release(key)
		}
	}()

	form, message := readSignupForm(r)
	if message != "" {
		s.renderOpenSignup(w, r, http.StatusBadRequest, form.RawUsername, message)
		return
	}

	// An open sign-up has no inviter: created with a nil invitedBy, the
	// account appears at the top level of the invite tree like the first
	// admin does.
	user, err := s.db.CreateUser(r.Context(), form.Username, form.PasswordHash, false, nil, now)
	if errors.Is(err, db.ErrUsernameTaken) {
		s.renderOpenSignup(w, r, http.StatusBadRequest, form.Username, "That username is already taken.")
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}

	// The account exists now, so the slot is used up even if the session
	// cannot be created. The success is stamped when the account was made,
	// not when the request arrived, so Retry-After counts the right hour.
	signupAt := s.now()
	s.signupLimit.Success(key, signupAt)
	reserved = false

	if err := s.startSession(w, r, user.ID, signupAt); err != nil {
		s.serverError(w, err)
		return
	}

	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// handleOpenUsernameCheck is the live username check for the open sign-up
// page. It lets anyone learn whether a username exists while open sign-up is
// on. The owner accepted this (SYM-364): submitting the form reveals the same
// thing, and a limit loose enough for typing would not stop probing anyway.
func (s *Server) handleOpenUsernameCheck(w http.ResponseWriter, r *http.Request) {
	if !s.openSignupEnabled(w, r) {
		return
	}
	s.writeUsernameCheck(w, r)
}

// openSignupEnabled returns false, after handling the response, when open
// sign-ups are off. Both routes are 404 rather than a "sign-ups are closed"
// page, so the site does not show a dead end to a visitor who found the URL.
func (s *Server) openSignupEnabled(w http.ResponseWriter, r *http.Request) bool {
	settings, err := s.db.Settings(r.Context())
	if err != nil {
		s.serverError(w, err)
		return false
	}
	if !settings.OpenSignup {
		http.NotFound(w, r)
		return false
	}
	return true
}

// renderOpenSignup re-renders the sign-up form with a message. It is the open
// counterpart of renderSignup, which has to look up the invite to describe it.
func (s *Server) renderOpenSignup(w http.ResponseWriter, r *http.Request, status int, username, message string) {
	s.renderStatus(w, status, "signup", signupPageData{
		PageData: s.pageDataWithError(r, "Sign up", message),
		Valid:    true,
		Open:     true,
		Username: username,
	})
}
