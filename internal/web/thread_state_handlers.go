package web

import (
	"context"
	"net/http"

	"github.com/skorokithakis/soliloquy/internal/auth"
	"github.com/skorokithakis/soliloquy/internal/db"
)

const threadClosedMessage = "This thread is closed."

// handleSetThreadClosed closes or reopens a thread. Only its author may.
func (s *Server) handleSetThreadClosed(closed bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		thread, ok := s.visibleThread(w, r)
		if !ok {
			return
		}
		if currentUser(r).ID != thread.AuthorID {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		if err := s.db.SetThreadClosed(r.Context(), thread.ID, closed, s.now()); err != nil {
			s.serverError(w, err)
			return
		}
		if closed && s.aiConfigured() {
			// The model takes a few seconds, so the page does not wait.
			s.goBackground(func() { s.summariseClosed(context.Background(), thread.ID) })
		}
		http.Redirect(w, r, threadPath(thread.PublicID), http.StatusSeeOther)
	}
}

// handleSetCommentPinned pins or unpins a comment. Only the thread's author
// may, whoever wrote the comment.
func (s *Server) handleSetCommentPinned(pinned bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		comment, ok := s.visibleComment(w, r)
		if !ok {
			return
		}
		thread, err := s.db.ThreadByID(r.Context(), comment.ThreadID)
		if err != nil {
			s.serverError(w, err)
			return
		}
		if thread == nil || currentUser(r).ID != thread.AuthorID {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		if err := s.db.SetCommentPinned(r.Context(), comment.ID, pinned, s.now()); err != nil {
			s.serverError(w, err)
			return
		}
		http.Redirect(w, r, commentAnchorPath(comment.ThreadPublicID, comment.PublicID), http.StatusSeeOther)
	}
}

// setThreadState fills in the comment fields that depend on the thread rather
// than on the comment.
func setThreadState(views []commentView, viewer *db.User, thread *db.Thread) {
	for i := range views {
		views[i].Closed = thread.ClosedAt != nil
		views[i].CanPin = viewer != nil && viewer.ID == thread.AuthorID && !views[i].Deleted
		setThreadState(views[i].Replies, viewer, thread)
	}
}

// handleCreateAgentToken makes a new agent token and shows it once.
func (s *Server) handleCreateAgentToken(w http.ResponseWriter, r *http.Request) {
	token, err := auth.GenerateToken()
	if err != nil {
		s.serverError(w, err)
		return
	}
	if err := s.db.SetAgentTokenHash(r.Context(), currentUser(r).ID, auth.HashToken(token)); err != nil {
		s.serverError(w, err)
		return
	}
	data, err := s.accountPageData(r)
	if err != nil {
		s.serverError(w, err)
		return
	}
	data.NewAgentToken = token
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, "account", data)
}

func (s *Server) handleRevokeAgentToken(w http.ResponseWriter, r *http.Request) {
	if err := s.db.SetAgentTokenHash(r.Context(), currentUser(r).ID, ""); err != nil {
		s.serverError(w, err)
		return
	}
	http.Redirect(w, r, "/account#agent", http.StatusSeeOther)
}
