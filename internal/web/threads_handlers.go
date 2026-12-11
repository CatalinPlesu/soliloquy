package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/skorokithakis/soliloquy/internal/db"
	"github.com/skorokithakis/soliloquy/internal/markdown"
)

const (
	threadsPerPage       = 30
	maxThreadTitleLength = 200
	maxThreadBodyLength  = 20000
	maxThreadPage        = 1_000_000
)

type threadView struct {
	PublicID       string
	Title          string
	URL            string
	Domain         string
	Author         string
	AuthorUsername string
	AuthorDeleted  bool
	Score          int64
	CommentText    string
	// Age is when the thread was posted, with the "ago" a sentence needs, and
	// CreatedAtAttrs carries its datetime and exact-time title.
	Age            string
	CreatedAtAttrs template.HTMLAttr
	// LastActivity is relative, and LastActivityAttrs carries its datetime and
	// title so the reader can see the exact moment behind it.
	LastActivity      string
	LastActivityAttrs template.HTMLAttr
	Voted             bool
	CanVote           bool
	// NewComments and Unopened describe the viewer's read state. ListThreads
	// fills them; queries without a viewer leave them zero.
	NewComments int64
	Unopened    bool
}

type indexPageData struct {
	PageData
	Threads    []threadView
	Page       int
	TotalPages int
	HasPrev    bool
	HasNext    bool
	PrevPage   int
	NextPage   int
	// SortTop is set when the page is in the top order. The active order is
	// the default and has no URL parameter, so there is no field for it.
	SortTop bool
	// Boards lists the projects found in thread titles, and Board is the one
	// the list is filtered to, or "".
	Boards []board
	Board  string
}

type threadPageData struct {
	PageData
	Thread    threadView
	Body      template.HTML
	TOC       []markdown.TOCEntry
	CreatedAt string
	// CreatedAtAttrs carries the datetime and exact-time title of CreatedAt.
	CreatedAtAttrs template.HTMLAttr
	Edited         bool
	CanEdit        bool
	CanDelete      bool
	Following      bool
	Closed         bool
	Summary        template.HTML
	CanClose       bool
	Pinned         []parentCommentView
	Voted          bool
	CanVote        bool
	Comments       []commentView
	CommentBody    string
	CommentLength  int
	CommentError   string
}

type threadFormPageData struct {
	PageData
	// Boards are the projects the title field suggests after a "[".
	Boards      []board
	Heading     string
	Action      string
	SubmitLabel string
	CancelURL   string
	FormTitle   string
	FormURL     string
	FormBody    string
	TitleLength int
	BodyLength  int
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	viewerID := int64(0)
	if user != nil {
		viewerID = user.ID
	}
	page := threadPageNumber(r)

	// Only the exact value "top" selects the top order. Anything else,
	// including a missing parameter, gives the default active order.
	sortTop := r.URL.Query().Get("sort") == "top"
	order := db.ThreadOrderActive
	if sortTop {
		order = db.ThreadOrderTop
	}

	boards, err := s.boards(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	selected := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("board")))

	var threads []db.Thread
	var total int64
	if selected == "" {
		total, err = s.db.CountThreads(r.Context())
		if err == nil {
			threads, err = s.db.ListThreads(r.Context(), viewerID, threadsPerPage+1, (page-1)*threadsPerPage, order)
		}
	} else {
		var matching []db.Thread
		matching, err = s.boardThreads(r.Context(), viewerID, selected, order)
		total = int64(len(matching))
		start := min((page-1)*threadsPerPage, len(matching))
		threads = matching[start:min(start+threadsPerPage+1, len(matching))]
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	totalPages := int((total + threadsPerPage - 1) / threadsPerPage)
	if totalPages < 1 {
		totalPages = 1
	}

	hasNext := len(threads) > threadsPerPage
	if hasNext {
		threads = threads[:threadsPerPage]
	}

	now := s.now()
	views := make([]threadView, len(threads))
	for i, thread := range threads {
		views[i] = threadViewFor(thread, now)
		views[i].Voted = thread.Voted
		views[i].CanVote = user != nil
	}

	data := indexPageData{
		PageData:   s.pageData(r, "Home"),
		Threads:    views,
		Page:       page,
		TotalPages: totalPages,
		HasPrev:    page > 1,
		HasNext:    hasNext,
		PrevPage:   page - 1,
		NextPage:   page + 1,
		SortTop:    sortTop,
		Boards:     boards,
		Board:      selected,
	}
	data.Visitor = user == nil
	s.render(w, "index", data)
}

type previewResponse struct {
	HTML     string   `json:"html"`
	Mentions []string `json:"mentions"`
}

// handlePreview renders Markdown with the same parser used when saving and
// reports which mentioned users would receive a notification. Thread heading
// ids are added on save, not here, because a preview has no table of contents.
func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	body := r.FormValue("body")
	rendered, err := markdown.Render(body)
	if err != nil {
		s.serverError(w, err)
		return
	}

	user := currentUser(r)
	mentions := []string{}
	for _, name := range markdown.Mentions(body) {
		mentioned, err := s.db.UserByUsername(r.Context(), name)
		if err != nil {
			s.serverError(w, err)
			return
		}
		if mentioned == nil || !mentioned.Active() || mentioned.ID == user.ID {
			continue
		}
		mentions = append(mentions, name)
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(previewResponse{HTML: string(rendered), Mentions: mentions}); err != nil {
		s.serverError(w, err)
	}
}

func (s *Server) handleNewThreadPage(w http.ResponseWriter, r *http.Request) {
	s.renderThreadForm(w, r, http.StatusOK, "New thread", "/threads", "post thread", threadFormValues{}, "")
}

func (s *Server) handleCreateThread(w http.ResponseWriter, r *http.Request) {
	values, err := readThreadForm(r)
	if err != nil {
		s.renderThreadForm(w, r, http.StatusBadRequest, "New thread", "/threads", "post thread", values, err.Error())
		return
	}

	bodyHTML, err := renderThreadBody(values.Body)
	if err != nil {
		s.serverError(w, err)
		return
	}

	thread, err := s.db.CreateThread(r.Context(), currentUser(r).ID, values.Title, values.URL, values.Body, bodyHTML, s.now())
	if err != nil {
		s.serverError(w, err)
		return
	}

	s.announceThread(r.Context(), thread)

	s.setDraftPostedCookie(w, r)
	http.Redirect(w, r, threadPath(thread.PublicID), http.StatusSeeOther)
}

func (s *Server) handleThreadPage(w http.ResponseWriter, r *http.Request) {
	thread, ok := s.visibleThread(w, r)
	if !ok {
		return
	}

	// Opening the page marks the thread read. The cutoff the update returns
	// is the read state from before this visit, so the comments new to the
	// viewer are the ones created after it. Visitors have no read state and
	// must not write any.
	newSince := time.Time{}
	if user := currentUser(r); user != nil {
		cutoff, err := s.db.MarkThreadRead(r.Context(), user.ID, thread.ID, s.now())
		if err != nil {
			s.serverError(w, err)
			return
		}
		newSince = cutoff
	}

	s.renderThreadPage(w, r, thread, newSince, http.StatusOK, "", "")
}

// renderThreadPage renders a thread and its comment tree. It is shared by the
// GET handler and the comment handlers, which re-render the page with an error
// and the submitted text when a comment is invalid. Only the GET handler marks
// the thread read, so those re-renders pass a zero cutoff and show no new
// markers.
func (s *Server) renderThreadPage(w http.ResponseWriter, r *http.Request, thread *db.Thread, newSince time.Time, status int, commentBody, commentError string) {
	user := currentUser(r)
	viewerID := int64(0)
	if user != nil {
		viewerID = user.ID
	}
	now := s.now()

	comments, err := s.db.ListComments(r.Context(), thread.ID, viewerID)
	if err != nil {
		s.serverError(w, err)
		return
	}

	voted, err := s.db.ThreadVoted(r.Context(), viewerID, thread.ID)
	if err != nil {
		s.serverError(w, err)
		return
	}

	following := false
	if user != nil {
		following, err = s.db.FollowsThread(r.Context(), user.ID, thread.ID)
		if err != nil {
			s.serverError(w, err)
			return
		}
	}

	data := threadPageData{
		PageData:       s.pageData(r, thread.Title),
		Thread:         threadViewFor(*thread, now),
		Body:           template.HTML(thread.BodyHTML),
		TOC:            threadTOC(thread.BodyHTML),
		CreatedAt:      relativeTime(thread.CreatedAt, now),
		CreatedAtAttrs: timeAttrs(thread.CreatedAt, ""),
		Edited:         thread.EditedAt != nil,
		CanEdit:        user != nil && (user.ID == thread.AuthorID || user.IsAdmin),
		CanDelete:      user != nil && (user.ID == thread.AuthorID || user.IsAdmin),
		Following:      following,
		Closed:         thread.ClosedAt != nil,
		CanClose:       user != nil && user.ID == thread.AuthorID,
		Voted:          voted,
		CanVote:        user != nil,
		Comments:       commentViews(db.BuildCommentTree(comments), user, thread.AuthorID, now, newSince),
		CommentBody:    commentBody,
		CommentLength:  utf8.RuneCountInString(commentBody),
		CommentError:   commentError,
	}
	setThreadState(data.Comments, user, thread)
	if thread.Summary != "" {
		// The model's text goes through the same sanitiser as a comment.
		summary, err := markdown.Render(thread.Summary)
		if err != nil {
			s.serverError(w, err)
			return
		}
		data.Summary = template.HTML(summary)
	}
	for _, comment := range comments {
		if comment.PinnedAt != nil && comment.DeletedAt == nil {
			data.Pinned = append(data.Pinned, parentCommentViewFor(comment, user, thread.AuthorID, now))
		}
	}
	data.EventThreadID = thread.PublicID
	// The time is taken before ListComments, so a change during the load is
	// replayed and the browser skips the duplicate.
	data.EventSince = now.Unix()
	data.Visitor = user == nil
	s.renderStatus(w, status, "thread", data)
}

func (s *Server) handleEditThreadPage(w http.ResponseWriter, r *http.Request) {
	thread, ok := s.visibleThread(w, r)
	if !ok {
		return
	}
	user := currentUser(r)
	if user.ID != thread.AuthorID && !user.IsAdmin {
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}

	s.renderThreadForm(w, r, http.StatusOK, "Edit thread", threadPath(thread.PublicID)+"/edit", "save changes", threadFormValues{
		Title: thread.Title,
		URL:   thread.URL,
		Body:  thread.Body,
	}, "")
}

func (s *Server) handleUpdateThread(w http.ResponseWriter, r *http.Request) {
	thread, ok := s.visibleThread(w, r)
	if !ok {
		return
	}

	action := threadPath(thread.PublicID) + "/edit"
	user := currentUser(r)
	if user.ID != thread.AuthorID && !user.IsAdmin {
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}

	values, err := readThreadForm(r)
	if err != nil {
		s.renderThreadForm(w, r, http.StatusBadRequest, "Edit thread", action, "save changes", values, err.Error())
		return
	}

	bodyHTML, err := renderThreadBody(values.Body)
	if err != nil {
		s.serverError(w, err)
		return
	}

	updated, err := s.db.UpdateThread(r.Context(), thread.ID, thread.AuthorID, values.Title, values.URL, values.Body, bodyHTML, s.now())
	if err != nil {
		s.serverError(w, err)
		return
	}
	if !updated {
		http.NotFound(w, r)
		return
	}

	recipients, err := s.notifyMentions(r.Context(), thread.AuthorID, thread.ID, nil, values.Body, thread.Body, nil)
	s.logNotificationError(err)
	s.publishBadgeCounts(r.Context(), recipients)
	s.publishThreadEdit(thread, values.Title, values.URL, bodyHTML)

	s.setDraftPostedCookie(w, r)
	http.Redirect(w, r, threadPath(thread.PublicID), http.StatusSeeOther)
}

func (s *Server) handleDeleteThread(w http.ResponseWriter, r *http.Request) {
	thread, ok := s.visibleThread(w, r)
	if !ok {
		return
	}

	user := currentUser(r)
	if user.ID != thread.AuthorID && !user.IsAdmin {
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}

	if _, err := s.db.DeleteThread(r.Context(), thread.ID, s.now()); err != nil {
		s.serverError(w, err)
		return
	}

	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// followResponse is the JSON reply to app.js. ButtonText and Action are the
// button's new label and the form's new target, so the script need not build
// them.
type followResponse struct {
	Following  bool   `json:"following"`
	ButtonText string `json:"button_text"`
	Action     string `json:"action"`
}

func (s *Server) handleFollowThread(w http.ResponseWriter, r *http.Request) {
	s.setThreadFollow(w, r, true)
}

func (s *Server) handleUnfollowThread(w http.ResponseWriter, r *http.Request) {
	s.setThreadFollow(w, r, false)
}

// setThreadFollow follows or unfollows the thread named in the path. Both
// endpoints are idempotent: following twice keeps the first follow and
// unfollowing twice does nothing, so a double submit cannot flip the state.
func (s *Server) setThreadFollow(w http.ResponseWriter, r *http.Request, follow bool) {
	thread, ok := s.visibleThread(w, r)
	if !ok {
		return
	}

	user := currentUser(r)
	var err error
	if follow {
		err = s.db.FollowThread(r.Context(), user.ID, thread.ID, s.now())
	} else {
		err = s.db.UnfollowThread(r.Context(), user.ID, thread.ID)
	}
	if err != nil {
		s.serverError(w, err)
		return
	}

	if !wantsJSON(r) {
		http.Redirect(w, r, threadPath(thread.PublicID), http.StatusSeeOther)
		return
	}

	buttonText := "follow"
	action := threadPath(thread.PublicID) + "/follow"
	if follow {
		buttonText = "unfollow"
		action = threadPath(thread.PublicID) + "/unfollow"
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(followResponse{
		Following:  follow,
		ButtonText: buttonText,
		Action:     action,
	}); err != nil {
		s.serverError(w, err)
	}
}

// visibleThread loads the thread named in the path and sends 404s for missing,
// invalid and deleted threads. It returns false when it has already written a
// response.
func (s *Server) visibleThread(w http.ResponseWriter, r *http.Request) (*db.Thread, bool) {
	publicID := r.PathValue("id")
	if !validPublicID(publicID) {
		http.NotFound(w, r)
		return nil, false
	}

	thread, err := s.db.ThreadByPublicID(r.Context(), publicID)
	if err != nil {
		s.serverError(w, err)
		return nil, false
	}
	if thread == nil || thread.DeletedAt != nil {
		http.NotFound(w, r)
		return nil, false
	}
	return thread, true
}

func (s *Server) renderThreadForm(w http.ResponseWriter, r *http.Request, status int, heading, action, submitLabel string, values threadFormValues, message string) {
	cancelURL := "/"
	if strings.HasSuffix(action, "/edit") {
		cancelURL = strings.TrimSuffix(action, "/edit")
	}

	data := threadFormPageData{
		PageData:    s.pageData(r, heading),
		Heading:     heading,
		Action:      action,
		SubmitLabel: submitLabel,
		CancelURL:   cancelURL,
		FormTitle:   values.Title,
		FormURL:     values.URL,
		FormBody:    values.Body,
		TitleLength: utf8.RuneCountInString(values.Title),
		BodyLength:  utf8.RuneCountInString(values.Body),
	}
	data.Error = message
	// Suggestions are a convenience, so the form still works without them.
	boards, err := s.boards(r.Context())
	if err != nil {
		slog.Error("list projects", "error", err)
	}
	data.Boards = boards
	s.renderStatus(w, status, "thread_form", data)
}

type threadFormValues struct {
	Title string
	URL   string
	Body  string
}

func readThreadForm(r *http.Request) (threadFormValues, error) {
	return validateThreadForm(r.FormValue)
}

// validateThreadForm checks a new or edited thread's fields, read through
// field.
func validateThreadForm(field func(string) string) (threadFormValues, error) {
	values := threadFormValues{
		Title: strings.TrimSpace(field("title")),
		URL:   strings.TrimSpace(field("url")),
		// Keep the body as written: leading whitespace can be meaningful in
		// Markdown (for example an indented code block).
		Body: field("body"),
	}

	if values.Title == "" {
		return values, errors.New("Title is required.")
	}
	if utf8.RuneCountInString(values.Title) > maxThreadTitleLength {
		return values, fmt.Errorf("Title must be %d characters or fewer.", maxThreadTitleLength)
	}

	normalizedURL, err := validateThreadURL(values.URL)
	if err != nil {
		return values, err
	}
	values.URL = normalizedURL

	if utf8.RuneCountInString(values.Body) > maxThreadBodyLength {
		return values, fmt.Errorf("Body must be %d characters or fewer.", maxThreadBodyLength)
	}
	if values.URL == "" && strings.TrimSpace(values.Body) == "" {
		return values, errors.New("Add a URL, a body, or both.")
	}

	return values, nil
}

// validateThreadURL accepts an empty URL or an absolute http(s) URL. In
// particular it rejects javascript:, data: and other schemes that would be
// dangerous even though html/template also escapes them.
func validateThreadURL(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("Enter a valid URL.")
	}

	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Hostname() == "" {
		return "", errors.New("URL must start with http:// or https://.")
	}

	return raw, nil
}

func renderThreadBody(body string) (string, error) {
	if body == "" {
		return "", nil
	}

	rendered, err := markdown.RenderThread(body)
	if err != nil {
		return "", err
	}
	return string(rendered), nil
}

// threadTOC builds the contents list from stored body_html. The list is only
// worth showing when it has at least three headings.
func threadTOC(bodyHTML string) []markdown.TOCEntry {
	entries := markdown.TableOfContents(bodyHTML)
	headings := 0
	for _, entry := range entries {
		headings += 1 + len(entry.Children)
	}
	if headings < 3 {
		return nil
	}
	return entries
}

func threadViewFor(thread db.Thread, now time.Time) threadView {
	domain := ""
	if thread.URL != "" {
		if parsed, err := url.Parse(thread.URL); err == nil {
			domain = parsed.Hostname()
		}
	}

	return threadView{
		PublicID:          thread.PublicID,
		Title:             thread.Title,
		URL:               thread.URL,
		Domain:            domain,
		Author:            thread.AuthorName(),
		AuthorUsername:    thread.AuthorUsername,
		AuthorDeleted:     thread.AuthorDeletedAt != nil,
		Score:             thread.Score,
		CommentText:       commentsText(thread.CommentCount),
		Age:               ageText(thread.CreatedAt, now),
		CreatedAtAttrs:    timeAttrs(thread.CreatedAt, ""),
		LastActivity:      relativeTime(thread.LastActivityAt, now),
		LastActivityAttrs: timeAttrs(thread.LastActivityAt, "latest activity"),
		NewComments:       thread.NewComments,
		Unopened:          thread.Unopened,
	}
}

// renderThreadTitleHTML renders the title markup the thread page shows. The
// live thread edit event sends it so the page and the event use one
// definition.
func (s *Server) renderThreadTitleHTML(view threadView) (template.HTML, error) {
	var buf bytes.Buffer
	if err := s.commentTemplate.ExecuteTemplate(&buf, "thread-title", view); err != nil {
		return "", err
	}
	return template.HTML(buf.String()), nil
}

func threadPath(publicID string) string {
	return "/threads/" + publicID
}

func threadPageNumber(r *http.Request) int {
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		return 1
	}
	if page > maxThreadPage {
		return maxThreadPage
	}
	return page
}

func pointsText(points int64) string {
	if points == 1 {
		return "1 point"
	}
	return fmt.Sprintf("%d points", points)
}

func commentsText(comments int64) string {
	if comments == 1 {
		return "1 comment"
	}
	return fmt.Sprintf("%d comments", comments)
}

// ageText is relativeTime with the "ago" that a sentence needs. The front page
// reads "author · 2h ago · 10 comments", so "2h" alone would look unfinished
// there, while "now" is already complete.
func ageText(t, now time.Time) string {
	relative := relativeTime(t, now)
	if relative == "now" {
		return relative
	}
	return relative + " ago"
}

// exactTime is the full date and time of a moment in UTC, for the title of a
// relative time. The title is the fallback without JavaScript; with it,
// app.js replaces the title with the same moment in the reader's zone.
func exactTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04") + " UTC"
}

// timeAttrs returns the attributes that let a relative time explain itself:
// the machine-readable datetime, which app.js reads to write the local title,
// and the UTC title. A label such as "latest activity" says which moment of a
// thread the time shows, and is repeated in data-time-label for app.js because
// it rewrites the title.
func timeAttrs(t time.Time, label string) template.HTMLAttr {
	attrs := `datetime="` + t.UTC().Format(time.RFC3339) + `" title="`
	if label != "" {
		attrs += label + " "
	}
	attrs += exactTime(t) + `"`
	if label != "" {
		attrs += ` data-time-label="` + label + `"`
	}
	return template.HTMLAttr(attrs)
}

func relativeTime(t, now time.Time) string {
	elapsed := now.Sub(t)
	if elapsed < time.Minute {
		return "now"
	}

	switch {
	case elapsed < time.Hour:
		return fmt.Sprintf("%dm", int(elapsed/time.Minute))
	case elapsed < 24*time.Hour:
		return fmt.Sprintf("%dh", int(elapsed/time.Hour))
	case elapsed < 30*24*time.Hour:
		return fmt.Sprintf("%dd", int(elapsed/(24*time.Hour)))
	case elapsed < 365*24*time.Hour:
		return fmt.Sprintf("%dmo", int(elapsed/(30*24*time.Hour)))
	default:
		return fmt.Sprintf("%dy", int(elapsed/(365*24*time.Hour)))
	}
}
