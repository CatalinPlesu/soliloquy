package web

import (
	"context"

	"github.com/skorokithakis/soliloquy/internal/db"
)

// Posting is shared by the web forms and /mcp, so that agents trigger the same
// notifications, pushes and live updates as people do.

// announceThread sends everything that follows a new thread.
func (s *Server) announceThread(ctx context.Context, thread *db.Thread) {
	recipients, err := s.notifyMentions(ctx, thread.AuthorID, thread.ID, nil, thread.Body, "", nil)
	s.logNotificationError(err)
	s.publishBadgeCounts(ctx, recipients)

	// Posting to Discord, ntfy and Web Push must never delay or fail thread
	// creation.
	s.goBackground(func() { s.notifyDiscordThread(thread) })
	s.goBackground(func() { s.notifyNtfyThread(thread) })
	s.goBackground(func() { s.notifyWebPushThread(thread) })
}

// announceComment sends everything that follows a new comment. parent is nil
// for a top-level comment.
func (s *Server) announceComment(ctx context.Context, threadID, threadAuthorID int64, comment, parent *db.Comment) {
	if parent != nil {
		// A reply notifies the parent's author, not the thread's.
		threadAuthorID = 0
	}
	recipients, err := s.notifyNewComment(ctx, threadID, threadAuthorID, comment, parent)
	s.logNotificationError(err)
	s.publishBadgeCounts(ctx, recipients)
	s.publishNewComment(ctx, threadID, comment)
}
