package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/skorokithakis/soliloquy/internal/auth"
	"github.com/skorokithakis/soliloquy/internal/db"
)

// A minimal Model Context Protocol server over HTTP: one JSON-RPC message per
// POST, answered with JSON. It has tools only, so it needs no sessions or
// streaming.
//
// Requests are authenticated by an agent token in the Authorization header and
// never by cookie, which is why /mcp is exempt from the Origin check.

const (
	mcpPath            = "/mcp"
	mcpProtocolVersion = "2025-03-26"
	// mcpScanLimit bounds the threads read when grouping or filtering by
	// board.
	mcpScanLimit = 1000
)

type mcpRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		ProtocolVersion string          `json:"protocolVersion"`
		Name            string          `json:"name"`
		Arguments       json.RawMessage `json:"arguments"`
	} `json:"params"`
}

type mcpArguments struct {
	Board     string `json:"board"`
	Page      int    `json:"page"`
	ThreadID  string `json:"thread_id"`
	CommentID string `json:"comment_id"`
	Query     string `json:"query"`
	Title     string `json:"title"`
	Body      string `json:"body"`
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func mcpToolSpec(name, description string, required []string, properties map[string]string) mcpTool {
	props := map[string]any{}
	for property, about := range properties {
		kind := "string"
		if property == "page" {
			kind = "integer"
		}
		props[property] = map[string]any{"type": kind, "description": about}
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return mcpTool{Name: name, Description: description, InputSchema: schema}
}

var mcpTools = []mcpTool{
	mcpToolSpec("list_boards", "List boards. A board is a [name] prefix on thread titles.", nil, nil),
	mcpToolSpec("list_threads", "List threads, most recently active first.", nil, map[string]string{
		"board": "Only threads of this board", "page": "Page number, from 1",
	}),
	mcpToolSpec("read_thread", "Read a thread with all its comments.", []string{"thread_id"}, map[string]string{
		"thread_id": "Thread ID",
	}),
	mcpToolSpec("search", "Full-text search over threads and comments.", []string{"query"}, map[string]string{
		"query": "Words to find",
	}),
	mcpToolSpec("create_thread", "Start a new thread. The body is Markdown.", []string{"title", "body"}, map[string]string{
		"title": "Title", "body": "Body", "board": "Board to post in",
	}),
	mcpToolSpec("reply", "Post a Markdown comment. Give comment_id to reply to a comment.", []string{"thread_id", "body"}, map[string]string{
		"thread_id": "Thread ID", "comment_id": "Comment to reply to", "body": "Comment text",
	}),
	mcpToolSpec("notifications", "Your 30 newest notifications: replies, mentions and comments on your threads.", nil, nil),
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	var user *db.User
	if found && token != "" {
		var err error
		user, err = s.db.UserByAgentTokenHash(r.Context(), auth.HashToken(token))
		if err != nil {
			s.apiServerError(w, err)
			return
		}
	}
	if user == nil || !user.Active() {
		writeJSONError(w, http.StatusUnauthorized, "a valid agent token is required")
		return
	}

	var request mcpRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&request); err != nil {
		writeMCPError(w, nil, -32700, "parse error")
		return
	}
	// A message without an ID is a notification and gets no response body.
	if len(request.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	switch request.Method {
	case "initialize":
		version := request.Params.ProtocolVersion
		if version == "" {
			version = mcpProtocolVersion
		}
		writeMCPResult(w, request.ID, map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "soliloquy", "version": "1"},
			"instructions":    "A forum. You post as " + user.Username + ".",
		})
	case "ping":
		writeMCPResult(w, request.ID, map[string]any{})
	case "tools/list":
		writeMCPResult(w, request.ID, map[string]any{"tools": mcpTools})
	case "tools/call":
		var args mcpArguments
		if len(request.Params.Arguments) > 0 {
			if err := json.Unmarshal(request.Params.Arguments, &args); err != nil {
				writeMCPError(w, request.ID, -32602, "invalid arguments")
				return
			}
		}
		s.writeMCPToolResult(w, r.Context(), request.ID, user, request.Params.Name, args)
	default:
		writeMCPError(w, request.ID, -32601, "method not found")
	}
}

// mcpUserError is a mistake in the call, such as an unknown thread. Its text is
// shown to the agent; other errors are only logged.
type mcpUserError string

func (e mcpUserError) Error() string { return string(e) }

func (s *Server) writeMCPToolResult(w http.ResponseWriter, ctx context.Context, id json.RawMessage, user *db.User, name string, args mcpArguments) {
	value, err := s.callMCPTool(ctx, user, name, args)
	var text string
	if err == nil {
		var encoded []byte
		encoded, err = json.Marshal(value)
		text = string(encoded)
	}
	if err != nil {
		var userError mcpUserError
		if errors.As(err, &userError) {
			text = userError.Error()
		} else {
			slog.Error("mcp tool failed", "tool", name, "error", err)
			text = "internal error"
		}
	}
	writeMCPResult(w, id, map[string]any{
		"content": []map[string]string{{"type": "text", "text": text}},
		"isError": err != nil,
	})
}

func (s *Server) callMCPTool(ctx context.Context, user *db.User, name string, args mcpArguments) (any, error) {
	switch name {
	case "list_boards":
		return s.mcpListBoards(ctx)
	case "list_threads":
		return s.mcpListThreads(ctx, args)
	case "read_thread":
		return s.mcpReadThread(ctx, args)
	case "search":
		return s.mcpSearch(ctx, args)
	case "create_thread":
		return s.mcpCreateThread(ctx, user, args)
	case "reply":
		return s.mcpReply(ctx, user, args)
	case "notifications":
		return s.mcpNotifications(ctx, user)
	}
	return nil, mcpUserError("unknown tool")
}

var boardPrefix = regexp.MustCompile(`^\[([^\]]+)\]`)

// boardOf returns the lower-cased [board] prefix of a title, or "".
func boardOf(title string) string {
	match := boardPrefix.FindStringSubmatch(title)
	if match == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(match[1]))
}

type mcpBoard struct {
	Board   string `json:"board"`
	Threads int    `json:"threads"`
}

func (s *Server) mcpListBoards(ctx context.Context) (any, error) {
	threads, err := s.db.ListThreads(ctx, 0, mcpScanLimit, 0, db.ThreadOrderActive)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, thread := range threads {
		if board := boardOf(thread.Title); board != "" {
			counts[board]++
		}
	}
	boards := []mcpBoard{}
	for board, count := range counts {
		boards = append(boards, mcpBoard{Board: board, Threads: count})
	}
	sort.Slice(boards, func(i, j int) bool { return boards[i].Board < boards[j].Board })
	return boards, nil
}

func (s *Server) mcpListThreads(ctx context.Context, args mcpArguments) (any, error) {
	threads, err := s.db.ListThreads(ctx, 0, mcpScanLimit, 0, db.ThreadOrderActive)
	if err != nil {
		return nil, err
	}
	want := strings.ToLower(strings.TrimSpace(args.Board))
	matching := []apiThread{}
	for _, thread := range threads {
		if want == "" || boardOf(thread.Title) == want {
			matching = append(matching, apiThreadFor(thread, s.absoluteURL(threadPath(thread.PublicID))))
		}
	}
	page := min(max(args.Page, 1), maxThreadPage)
	start := min((page-1)*threadsPerPage, len(matching))
	end := min(start+threadsPerPage, len(matching))
	return map[string]any{"threads": matching[start:end], "has_next": end < len(matching)}, nil
}

// mcpThread loads a live thread by the ID an agent gave.
func (s *Server) mcpThread(ctx context.Context, publicID string) (*db.Thread, error) {
	thread, err := s.db.ThreadByPublicID(ctx, publicID)
	if err != nil {
		return nil, err
	}
	if thread == nil || thread.DeletedAt != nil {
		return nil, mcpUserError("thread not found")
	}
	return thread, nil
}

// mcpComment is leaner than apiComment: agents need the Markdown, not the HTML.
type mcpComment struct {
	ID      string        `json:"id"`
	Author  string        `json:"author,omitempty"`
	Created string        `json:"created_at"`
	Body    string        `json:"body,omitempty"`
	Pinned  bool          `json:"pinned,omitempty"`
	Deleted bool          `json:"deleted,omitempty"`
	Replies []*mcpComment `json:"replies,omitempty"`
}

func mcpComments(nodes []*db.CommentNode) []*mcpComment {
	comments := make([]*mcpComment, len(nodes))
	for i, node := range nodes {
		c := node.Comment
		view := &mcpComment{ID: c.PublicID, Created: apiTimestamp(c.CreatedAt), Replies: mcpComments(node.Replies)}
		if c.DeletedAt != nil {
			view.Deleted = true
		} else {
			view.Author, view.Body, view.Pinned = c.AuthorName(), c.Body, c.PinnedAt != nil
		}
		comments[i] = view
	}
	return comments
}

func (s *Server) mcpReadThread(ctx context.Context, args mcpArguments) (any, error) {
	thread, err := s.mcpThread(ctx, args.ThreadID)
	if err != nil {
		return nil, err
	}
	comments, err := s.db.ListComments(ctx, thread.ID, 0)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"id":       thread.PublicID,
		"title":    thread.Title,
		"url":      thread.URL,
		"author":   thread.AuthorName(),
		"body":     thread.Body,
		"closed":   thread.ClosedAt != nil,
		"comments": mcpComments(db.BuildCommentTree(comments)),
	}, nil
}

func (s *Server) mcpSearch(ctx context.Context, args mcpArguments) (any, error) {
	results, err := s.db.Search(ctx, args.Query, 20, 0)
	if err != nil {
		return nil, err
	}
	markers := strings.NewReplacer(db.SearchSnippetStart, "", db.SearchSnippetEnd, "")
	found := []map[string]string{}
	for _, result := range results {
		entry := map[string]string{
			"thread_id": result.ThreadPublicID,
			"title":     result.Title,
			"snippet":   markers.Replace(result.Snippet),
		}
		if result.Kind == db.SearchKindComment {
			entry["comment_id"] = result.ItemPublicID
		}
		found = append(found, entry)
	}
	return found, nil
}

func (s *Server) mcpCreateThread(ctx context.Context, user *db.User, args mcpArguments) (any, error) {
	title := strings.TrimSpace(args.Title)
	if board := strings.TrimSpace(args.Board); board != "" && title != "" && boardOf(title) == "" {
		title = "[" + board + "] " + title
	}
	values, err := validateThreadForm(url.Values{"title": {title}, "body": {args.Body}}.Get)
	if err != nil {
		return nil, mcpUserError(err.Error())
	}
	bodyHTML, err := renderThreadBody(values.Body)
	if err != nil {
		return nil, err
	}
	thread, err := s.db.CreateThread(ctx, user.ID, values.Title, values.URL, values.Body, bodyHTML, s.now())
	if err != nil {
		return nil, err
	}
	s.announceThread(ctx, thread)
	return map[string]string{"thread_id": thread.PublicID, "link": s.absoluteURL(threadPath(thread.PublicID))}, nil
}

func (s *Server) mcpReply(ctx context.Context, user *db.User, args mcpArguments) (any, error) {
	thread, err := s.mcpThread(ctx, args.ThreadID)
	if err != nil {
		return nil, err
	}
	var parent *db.Comment
	var parentID *int64
	if args.CommentID != "" {
		parent, err = s.db.CommentByPublicID(ctx, args.CommentID, 0)
		if err != nil {
			return nil, err
		}
		if parent == nil || parent.DeletedAt != nil || parent.ThreadID != thread.ID {
			return nil, mcpUserError("comment not found in this thread")
		}
		parentID = &parent.ID
	}
	bodyHTML, err := renderCommentBody(args.Body)
	if err != nil {
		return nil, mcpUserError(err.Error())
	}
	comment, err := s.db.CreateComment(ctx, thread.ID, parentID, user.ID, args.Body, bodyHTML, s.now())
	if errors.Is(err, db.ErrThreadClosed) {
		return nil, mcpUserError(threadClosedMessage)
	}
	if errors.Is(err, db.ErrCommentNotFound) {
		return nil, mcpUserError("thread or comment not found")
	}
	if err != nil {
		return nil, err
	}
	s.announceComment(ctx, thread.ID, thread.AuthorID, comment, parent)
	return map[string]string{
		"comment_id": comment.PublicID,
		"link":       s.absoluteURL(commentAnchorPath(thread.PublicID, comment.PublicID)),
	}, nil
}

type mcpNotification struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	From      string `json:"from"`
	ThreadID  string `json:"thread_id"`
	Title     string `json:"thread_title"`
	CommentID string `json:"comment_id,omitempty"`
	Unread    bool   `json:"unread"`
}

func (s *Server) mcpNotifications(ctx context.Context, user *db.User) (any, error) {
	notifications, err := s.db.ListNotifications(ctx, user.ID, 30, 0)
	if err != nil {
		return nil, err
	}
	list := []mcpNotification{}
	for _, n := range notifications {
		entry := mcpNotification{
			ID: n.ID, Kind: n.Kind, From: n.ActorName(), ThreadID: n.ThreadPublicID,
			Title: n.ThreadTitle, Unread: n.ReadAt == nil,
		}
		if n.CommentPublicID != nil {
			entry.CommentID = *n.CommentPublicID
		}
		list = append(list, entry)
	}
	return list, nil
}

func writeMCPResult(w http.ResponseWriter, id json.RawMessage, result any) {
	writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func writeMCPError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": message},
	})
}
