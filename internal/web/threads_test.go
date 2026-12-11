package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/skorokithakis/soliloquy/internal/db"
	"github.com/skorokithakis/soliloquy/internal/markdown"
)

func TestThreadPreview(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	createTestUser(t, server, "bob", false)
	disabled := createTestUser(t, server, "disabled", false)
	cookie := signIn(t, server, alice)
	if _, err := server.db.Exec("UPDATE users SET disabled_at = ? WHERE id = ?", server.now().Unix(), disabled.ID); err != nil {
		t.Fatalf("disable user: %v", err)
	}

	response := doRequest(t, server, http.MethodPost, "/preview", url.Values{
		"body": {"**bold** @bob @alice @nobody @disabled"},
	}, cookie, testBaseURL)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if contentType := response.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}

	var preview previewResponse
	if err := json.Unmarshal(response.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v (body %q)", err, response.Body.String())
	}
	if !strings.Contains(preview.HTML, "<strong>bold</strong>") {
		t.Errorf("preview HTML = %q, want rendered Markdown", preview.HTML)
	}
	if !strings.Contains(preview.HTML, `<span class="mention">@bob</span>`) {
		t.Errorf("preview HTML = %q, want highlighted mention", preview.HTML)
	}
	if len(preview.Mentions) != 1 || preview.Mentions[0] != "bob" {
		t.Errorf("preview mentions = %v, want [bob]", preview.Mentions)
	}
}

func TestThreadFormKeepsPreviewHiddenWithoutJS(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	body := doRequest(t, server, http.MethodGet, "/threads/new", nil, cookie, "").Body.String()
	for _, want := range []string{
		`role="tablist" hidden data-tabs`,
		`class="preview md" hidden data-preview`,
		`data-counter="title">0 / 200`,
		`data-counter="body">0 / 20000`,
		`href="/" data-draft-cancel>cancel</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("thread form does not contain %q", want)
		}
	}
}

func TestThreadFormPutsURLBeforeTitle(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	body := doRequest(t, server, http.MethodGet, "/threads/new", nil, cookie, "").Body.String()
	urlIndex := strings.Index(body, `id="thread-url"`)
	titleIndex := strings.Index(body, `id="thread-title"`)
	if urlIndex < 0 || titleIndex < 0 || urlIndex > titleIndex {
		t.Fatalf("thread form does not put the url field above the title field")
	}

	urlTag := body[urlIndex:]
	urlTag = urlTag[:strings.Index(urlTag, ">")+1]
	if !strings.Contains(urlTag, "autofocus") {
		t.Errorf("url input does not have autofocus: %s", urlTag)
	}
	titleTag := body[titleIndex:]
	titleTag = titleTag[:strings.Index(titleTag, ">")+1]
	if strings.Contains(titleTag, "autofocus") {
		t.Errorf("title input still has autofocus: %s", titleTag)
	}
}

func TestCreateThreadWithURL(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	response := postForm(t, server, "/threads", url.Values{
		"title": {"A link"},
		"url":   {"https://example.com/path"},
	}, cookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("create status = %d, want %d", response.Code, http.StatusSeeOther)
	}

	location := response.Header().Get("Location")
	if !strings.HasPrefix(location, "/threads/") {
		t.Fatalf("Location = %q, want a thread path", location)
	}

	page := doRequest(t, server, http.MethodGet, location, nil, cookie, "")
	if page.Code != http.StatusOK {
		t.Fatalf("thread page status = %d, want %d", page.Code, http.StatusOK)
	}
	for _, want := range []string{`href="https://example.com/path"`, "example.com", "alice", `data-score-format="number">1</span>`} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("thread page does not contain %q", want)
		}
	}

	index := doRequest(t, server, http.MethodGet, "/", nil, cookie, "")
	body := index.Body.String()
	for _, want := range []string{"A link", `href="https://example.com/path"`, "example.com", "alice", `class="sc on">1</span>`, "0 comments"} {
		if !strings.Contains(body, want) {
			t.Errorf("front page does not contain %q", want)
		}
	}
}

func TestCreateThreadRendersAndStoresBody(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	body := "**bold** text\n\n<script>alert('x')</script>"
	response := postForm(t, server, "/threads", url.Values{
		"title": {"Body thread"},
		"body":  {body},
	}, cookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("create status = %d, want %d", response.Code, http.StatusSeeOther)
	}

	threads, err := server.db.ListThreads(context.Background(), alice.ID, 10, 0, db.ThreadOrderActive)
	if err != nil || len(threads) != 1 {
		t.Fatalf("ListThreads: threads = %v, err = %v", threads, err)
	}
	thread := threads[0]
	if thread.Body != body {
		t.Errorf("stored body = %q, want source", thread.Body)
	}
	if !strings.Contains(thread.BodyHTML, "<strong>bold</strong>") {
		t.Errorf("stored HTML = %q, want rendered Markdown", thread.BodyHTML)
	}
	if strings.Contains(thread.BodyHTML, "<script") {
		t.Errorf("stored HTML is not sanitized: %q", thread.BodyHTML)
	}

	page := doRequest(t, server, http.MethodGet, threadPath(thread.PublicID), nil, cookie, "")
	if page.Code != http.StatusOK {
		t.Fatalf("thread page status = %d, want %d", page.Code, http.StatusOK)
	}
	if !strings.Contains(page.Body.String(), "<strong>bold</strong>") {
		t.Error("thread page did not render the Markdown body")
	}
	if strings.Contains(page.Body.String(), "alert('x')") {
		t.Error("thread page contains unsanitized script content")
	}

	index := doRequest(t, server, http.MethodGet, "/", nil, cookie, "")
	if !strings.Contains(index.Body.String(), `href="`+threadPath(thread.PublicID)+`"`) {
		t.Error("a thread without a URL should link to its thread page")
	}
}

func TestThreadValidation(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	tests := []struct {
		name  string
		title string
		url   string
		body  string
		want  string
	}{
		{name: "missing title", title: "", url: "https://example.com/", want: "Title is required"},
		{name: "long title", title: strings.Repeat("a", maxThreadTitleLength+1), body: "body", want: "200 characters"},
		{name: "javascript URL", title: "Thread", url: "javascript:alert(1)", want: "http:// or https://"},
		{name: "data URL", title: "Thread", url: "data:text/html,hello", want: "http:// or https://"},
		{name: "ftp URL", title: "Thread", url: "ftp://example.com/", want: "http:// or https://"},
		{name: "protocol-relative URL", title: "Thread", url: "//example.com/", want: "http:// or https://"},
		{name: "URL without host", title: "Thread", url: "https://", want: "http:// or https://"},
		{name: "no URL or body", title: "Thread", want: "URL, a body, or both"},
		{name: "whitespace-only body", title: "Thread", body: "  \n\t", want: "URL, a body, or both"},
		{name: "long body", title: "Thread", body: strings.Repeat("x", maxThreadBodyLength+1), want: "20000 characters"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			form := url.Values{"title": {test.title}}
			if test.url != "" {
				form.Set("url", test.url)
			}
			if test.body != "" {
				form.Set("body", test.body)
			}

			response := postForm(t, server, "/threads", form, cookie)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
			}
			if !strings.Contains(response.Body.String(), test.want) {
				t.Errorf("body does not contain %q: %q", test.want, response.Body.String())
			}
		})
	}

	var count int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM threads").Scan(&count); err != nil {
		t.Fatalf("count threads: %v", err)
	}
	if count != 0 {
		t.Errorf("invalid submissions stored %d threads", count)
	}
}

func TestThreadTitleLengthCountsCharacters(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	response := postForm(t, server, "/threads", url.Values{
		"title": {strings.Repeat("é", maxThreadTitleLength)},
		"body":  {"body"},
	}, cookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("title at the limit: status = %d, want %d", response.Code, http.StatusSeeOther)
	}

	response = postForm(t, server, "/threads", url.Values{
		"title": {strings.Repeat("é", maxThreadTitleLength+1)},
		"body":  {"body"},
	}, cookie)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("title over the limit: status = %d, want %d", response.Code, http.StatusBadRequest)
	}
}

func TestAuthorEditsThread(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)
	createdAt := server.now()
	thread := createThreadDirect(t, server, alice, "Original", "", "old body", createdAt)

	response := doRequest(t, server, http.MethodGet, threadPath(thread.PublicID)+"/edit", nil, cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("edit page status = %d, want %d", response.Code, http.StatusOK)
	}
	for _, want := range []string{"threads/" + thread.PublicID + "/edit", "Original", "old body", `action="` + threadPath(thread.PublicID) + `/edit"`} {
		if !strings.Contains(response.Body.String(), want) {
			t.Errorf("edit page does not contain %q", want)
		}
	}

	response = postForm(t, server, threadPath(thread.PublicID)+"/edit", url.Values{
		"title": {"Edited"},
		"url":   {"https://example.com/"},
		"body":  {"new **body**"},
	}, cookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("edit status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	if location := response.Header().Get("Location"); location != threadPath(thread.PublicID) {
		t.Errorf("Location = %q, want %q", location, threadPath(thread.PublicID))
	}

	page := doRequest(t, server, http.MethodGet, threadPath(thread.PublicID), nil, cookie, "")
	if page.Code != http.StatusOK {
		t.Fatalf("thread page status = %d, want %d", page.Code, http.StatusOK)
	}
	for _, want := range []string{"Edited", "<strong>body</strong>", "edited", `href="https://example.com/"`} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("thread page does not contain %q", want)
		}
	}

	updated, err := server.db.ThreadByID(context.Background(), thread.ID)
	if err != nil || updated == nil {
		t.Fatalf("ThreadByID: thread = %v, err = %v", updated, err)
	}
	if updated.EditedAt == nil {
		t.Error("edited_at was not set")
	}
	if updated.LastActivityAt.Unix() != createdAt.Unix() {
		t.Errorf("LastActivityAt = %v, want editing not to change it (%v)", updated.LastActivityAt, createdAt)
	}
}

func TestAdminEditsThread(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	bob := createTestUser(t, server, "bob", false)
	admin := createTestUser(t, server, "admin", true)
	adminCookie := signIn(t, server, admin)
	bobCookie := signIn(t, server, bob)
	thread := createThreadDirect(t, server, alice, "Original", "", "old body", server.now())
	editPath := threadPath(thread.PublicID) + "/edit"

	response := doRequest(t, server, http.MethodGet, editPath, nil, adminCookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("admin edit page status = %d, want %d", response.Code, http.StatusOK)
	}
	for _, want := range []string{"Original", "old body", `action="` + editPath + `"`} {
		if !strings.Contains(response.Body.String(), want) {
			t.Errorf("admin edit page does not contain %q", want)
		}
	}

	response = postForm(t, server, editPath, url.Values{
		"title": {"Admin edit"},
		"body":  {"new **body**"},
	}, adminCookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("admin edit status = %d, want %d", response.Code, http.StatusSeeOther)
	}

	stored, err := server.db.ThreadByID(context.Background(), thread.ID)
	if err != nil || stored == nil {
		t.Fatalf("ThreadByID: thread = %v, err = %v", stored, err)
	}
	if stored.Title != "Admin edit" || stored.Body != "new **body**" || stored.EditedAt == nil {
		t.Errorf("admin edit not stored: %+v", stored)
	}
	if stored.AuthorID != alice.ID {
		t.Errorf("admin edit changed the author: got %d, want %d", stored.AuthorID, alice.ID)
	}

	page := doRequest(t, server, http.MethodGet, threadPath(thread.PublicID), nil, adminCookie, "")
	if page.Code != http.StatusOK {
		t.Fatalf("thread page as admin: status = %d, want %d", page.Code, http.StatusOK)
	}
	body := page.Body.String()
	meta := metaLine(t, body)
	for _, want := range []string{
		`href="` + editPath + `">edit</a>`,
		`action="/threads/` + thread.PublicID + `/delete"`,
		`data-confirm="Delete this thread and all its comments? This cannot be undone."`,
		"edited",
	} {
		if !strings.Contains(meta, want) {
			t.Errorf("admin meta line does not contain %q: %q", want, meta)
		}
	}
	editedAt, editAt, deleteAt := strings.Index(meta, "edited"), strings.Index(meta, `>edit</a>`), strings.Index(meta, "delete")
	if !(editedAt < editAt && editAt < deleteAt) {
		t.Errorf("admin meta line is not ordered 'edited · edit · delete': %q", meta)
	}
	if strings.Contains(body, "thread-actions") {
		t.Error("thread page still has a thread-actions row")
	}

	bobMeta := metaLine(t, doRequest(t, server, http.MethodGet, threadPath(thread.PublicID), nil, bobCookie, "").Body.String())
	if strings.Contains(bobMeta, editPath) || strings.Contains(bobMeta, "/delete") {
		t.Errorf("non-author sees thread controls: %q", bobMeta)
	}
}

// metaLine returns the contents of a thread page's meta line.
func metaLine(t *testing.T, body string) string {
	t.Helper()

	start := strings.Index(body, `<div class="meta">`)
	if start == -1 {
		t.Fatal("thread page has no meta line")
	}
	meta := body[start:]
	end := strings.Index(meta, "</div>")
	if end == -1 {
		t.Fatal("thread page meta line is not closed")
	}
	return meta[:end]
}

func TestThreadWritesRequireAuthor(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	bob := createTestUser(t, server, "bob", false)
	bobCookie := signIn(t, server, bob)
	thread := createThreadDirect(t, server, alice, "Original", "", "body", server.now())

	response := doRequest(t, server, http.MethodGet, threadPath(thread.PublicID)+"/edit", nil, bobCookie, "")
	if response.Code != http.StatusForbidden {
		t.Errorf("edit page as another user: status = %d, want %d", response.Code, http.StatusForbidden)
	}

	response = postForm(t, server, threadPath(thread.PublicID)+"/edit", url.Values{
		"title": {"Hijacked"},
		"body":  {"changed"},
	}, bobCookie)
	if response.Code != http.StatusForbidden {
		t.Errorf("edit as another user: status = %d, want %d", response.Code, http.StatusForbidden)
	}

	response = postForm(t, server, threadPath(thread.PublicID)+"/delete", nil, bobCookie)
	if response.Code != http.StatusForbidden {
		t.Errorf("delete as another user: status = %d, want %d", response.Code, http.StatusForbidden)
	}

	stored, err := server.db.ThreadByID(context.Background(), thread.ID)
	if err != nil || stored == nil {
		t.Fatalf("ThreadByID: thread = %v, err = %v", stored, err)
	}
	if stored.Title != "Original" || stored.Body != "body" || stored.DeletedAt != nil {
		t.Errorf("another user changed the thread: %+v", stored)
	}

	response = doRequest(t, server, http.MethodGet, threadPath(thread.PublicID), nil, bobCookie, "")
	if response.Code != http.StatusOK {
		t.Errorf("signed-in user cannot view a thread: status = %d", response.Code)
	}
}

func TestAuthorDeletesThread(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)
	thread := createThreadDirect(t, server, alice, "Delete me", "", "body", server.now())

	response := postForm(t, server, threadPath(thread.PublicID)+"/delete", nil, cookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("delete status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	if location := response.Header().Get("Location"); location != "/" {
		t.Errorf("Location = %q, want /", location)
	}

	index := doRequest(t, server, http.MethodGet, "/", nil, cookie, "")
	if strings.Contains(index.Body.String(), "Delete me") {
		t.Error("deleted thread still shows on the front page")
	}

	page := doRequest(t, server, http.MethodGet, threadPath(thread.PublicID), nil, cookie, "")
	if page.Code != http.StatusNotFound {
		t.Errorf("deleted thread page status = %d, want %d", page.Code, http.StatusNotFound)
	}

	stored, err := server.db.ThreadByID(context.Background(), thread.ID)
	if err != nil || stored == nil {
		t.Fatalf("ThreadByID: thread = %v, err = %v", stored, err)
	}
	if stored.DeletedAt == nil {
		t.Error("delete did not set deleted_at; the row should stay")
	}
}

func TestFrontPageVotesAndOwnThreads(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	bob := createTestUser(t, server, "bob", false)
	aliceCookie := signIn(t, server, alice)
	bobCookie := signIn(t, server, bob)
	thread := createThreadDirect(t, server, alice, "Vote me", "", "body", server.now())

	response := postForm(t, server, threadPath(thread.PublicID)+"/vote", nil, bobCookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("vote status = %d, want %d", response.Code, http.StatusSeeOther)
	}

	bobBody := doRequest(t, server, http.MethodGet, "/", nil, bobCookie, "").Body.String()
	for _, want := range []string{`class="vote on"`, `class="sc on">2</span>`} {
		if !strings.Contains(bobBody, want) {
			t.Errorf("front page for voter does not contain %q", want)
		}
	}

	aliceBody := doRequest(t, server, http.MethodGet, "/", nil, aliceCookie, "").Body.String()
	if !strings.Contains(aliceBody, `action="/threads/`+thread.PublicID+`/vote"`) {
		t.Error("front page has no vote form on the author's own thread")
	}
	if !strings.Contains(aliceBody, `class="vote on" type="submit" aria-label="Remove upvote"`) {
		t.Error("front page does not show the author's own vote as voted")
	}
	if !strings.Contains(aliceBody, `class="sc on">2</span>`) {
		t.Error("front page does not show the score on the author's own thread")
	}
}

func TestFrontPagePagination(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)
	base := time.Unix(1_700_000_000, 0).UTC()

	for i := 0; i < threadsPerPage+1; i++ {
		createThreadDirect(t, server, alice, fmt.Sprintf("Thread %02d", i), "", "body", base.Add(time.Duration(i)*time.Minute))
	}

	first := doRequest(t, server, http.MethodGet, "/", nil, cookie, "")
	if first.Code != http.StatusOK {
		t.Fatalf("first page status = %d", first.Code)
	}
	body := first.Body.String()
	if count := strings.Count(body, `class="row"`); count != threadsPerPage {
		t.Errorf("first page rows = %d, want %d", count, threadsPerPage)
	}
	if !strings.Contains(body, "Thread 30") || strings.Contains(body, "Thread 00") {
		t.Error("first page does not show the newest threads only")
	}
	if !strings.Contains(body, `href="/?page=2"`) {
		t.Error("first page has no older-page link")
	}
	if !strings.Contains(body, "page 1 of 2 · 30 per page") {
		t.Error("first page does not show the page count")
	}

	second := doRequest(t, server, http.MethodGet, "/?page=2", nil, cookie, "")
	if second.Code != http.StatusOK {
		t.Fatalf("second page status = %d", second.Code)
	}
	body = second.Body.String()
	if count := strings.Count(body, `class="row"`); count != 1 {
		t.Errorf("second page rows = %d, want 1", count)
	}
	if !strings.Contains(body, "Thread 00") || strings.Contains(body, "Thread 30") {
		t.Error("second page does not show the oldest thread only")
	}
	if !strings.Contains(body, `href="/?page=1"`) {
		t.Error("second page has no newer-page link")
	}
	if !strings.Contains(body, "page 2 of 2 · 30 per page") {
		t.Error("second page does not show the page count")
	}
}

func TestFrontPageTopSortKeepsSortInPageLinks(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)
	base := time.Unix(1_700_000_000, 0).UTC()

	for i := 0; i < threadsPerPage+1; i++ {
		createThreadDirect(t, server, alice, fmt.Sprintf("Thread %02d", i), "", "body", base.Add(time.Duration(i)*time.Minute))
	}
	// A comment lifts the oldest thread to the top of the top order, above the
	// newest thread, and pushes the second-oldest to page 2.
	if _, err := server.db.Exec(`
		INSERT INTO comments (thread_id, author_id, body, body_html, created_at, public_id)
		SELECT id, author_id, 'c', 'c', created_at, 'abcdefgh' FROM threads WHERE title = 'Thread 00'`); err != nil {
		t.Fatalf("add comment: %v", err)
	}

	first := doRequest(t, server, http.MethodGet, "/?sort=top", nil, cookie, "")
	body := first.Body.String()
	if first.Code != http.StatusOK {
		t.Fatalf("top page status = %d", first.Code)
	}
	if !strings.Contains(body, `href="/?page=2&amp;sort=top"`) || !strings.Contains(body, "next ›") {
		t.Error("top page has no next-page link that keeps the sort")
	}
	if strings.Index(body, "Thread 00") > strings.Index(body, "Thread 30") {
		t.Error("top page does not put the commented thread above the newest threads")
	}
	if !strings.Contains(body, `class="label on" href="/?sort=top"`) || strings.Contains(body, `class="label on" href="/"`) {
		t.Error("top page does not mark top as the current order")
	}

	second := doRequest(t, server, http.MethodGet, "/?page=2&sort=top", nil, cookie, "")
	body = second.Body.String()
	if !strings.Contains(body, "Thread 01") || strings.Contains(body, "Thread 00") {
		t.Error("second page of the top order does not hold the threads left off the first")
	}
	if !strings.Contains(body, `href="/?page=1&amp;sort=top"`) || !strings.Contains(body, "‹ previous") {
		t.Error("second page of the top order has no previous-page link that keeps the sort")
	}

	unknown := doRequest(t, server, http.MethodGet, "/?sort=new", nil, cookie, "")
	body = unknown.Body.String()
	if !strings.Contains(body, `class="label on" href="/"`) || strings.Contains(body, `class="label on" href="/?sort=top"`) {
		t.Error("an unknown sort does not fall back to the active order")
	}
	if strings.Index(body, "Thread 30") > strings.Index(body, "Thread 29") {
		t.Error("an unknown sort does not use the active order")
	}
}

func TestFrontPageShowsDeletedUser(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	bob := createTestUser(t, server, "bob", false)
	cookie := signIn(t, server, bob)
	createThreadDirect(t, server, alice, "By alice", "", "body", server.now())

	if _, err := server.db.Exec(
		"UPDATE users SET deleted_at = ? WHERE id = ?", server.now().Unix(), alice.ID,
	); err != nil {
		t.Fatalf("delete user: %v", err)
	}

	response := doRequest(t, server, http.MethodGet, "/", nil, cookie, "")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if !strings.Contains(response.Body.String(), "[deleted user]") {
		t.Error("front page does not show [deleted user] for a deleted author")
	}
}

func TestFrontPageShowsReadState(t *testing.T) {
	server := newTestServer(t)
	base := time.Unix(1_700_000_000, 0).UTC()
	server.now = func() time.Time { return base }

	alice := createTestUser(t, server, "alice", false)
	bob := createTestUser(t, server, "bob", false)
	cookie := signIn(t, server, bob)

	unread := createThreadDirect(t, server, alice, "Unread thread", "", "body", base.Add(time.Minute))
	createCommentDirect(t, server, unread, alice, nil, "first", base.Add(2*time.Minute))
	createCommentDirect(t, server, unread, bob, nil, "own comment", base.Add(2*time.Minute+time.Second))
	createCommentDirect(t, server, unread, alice, nil, "second", base.Add(3*time.Minute))

	opened := createThreadDirect(t, server, alice, "Opened thread", "", "body", base.Add(4*time.Minute))
	createCommentDirect(t, server, opened, alice, nil, "before the visit", base.Add(5*time.Minute))
	if _, err := server.db.MarkThreadRead(context.Background(), bob.ID, opened.ID, base.Add(6*time.Minute)); err != nil {
		t.Fatalf("MarkThreadRead: %v", err)
	}
	createCommentDirect(t, server, opened, alice, nil, "after the visit", base.Add(7*time.Minute))

	// The unopened thread has a dot but no new-comment count: bob has never
	// visited it, so there is no previous visit to count from. The opened
	// thread has no dot but still reports the comment that arrived after the
	// visit.
	server.now = func() time.Time { return base.Add(10 * time.Minute) }
	body := doRequest(t, server, http.MethodGet, "/", nil, cookie, "").Body.String()

	unreadRow := frontPageRow(t, body, "Unread thread")
	for _, want := range []string{
		`<span class="dot unread-dot" aria-label="unread"></span>`,
		"3 comments",
	} {
		if !strings.Contains(unreadRow, want) {
			t.Errorf("unread thread row does not contain %q", want)
		}
	}
	if strings.Contains(unreadRow, "new-count") {
		t.Error("never-opened thread row shows a new-comment count")
	}

	openedRow := frontPageRow(t, body, "Opened thread")
	if strings.Contains(openedRow, "unread-dot") {
		t.Error("opened thread row still shows the unread dot")
	}
	for _, want := range []string{"2 comments", `<span class="new-count">1 new</span>`} {
		if !strings.Contains(openedRow, want) {
			t.Errorf("opened thread row does not contain %q", want)
		}
	}
}

// The front page shows both the post age and the latest activity, which are
// different moments once a thread has comments. Each carries its exact time
// for the title, which app.js turns into the reader's zone.
func TestFrontPageShowsPostAgeAndExactTimes(t *testing.T) {
	server := newTestServer(t)
	base := time.Unix(1_700_000_000, 0).UTC()
	alice := createTestUser(t, server, "alice", false)
	thread := createThreadDirect(t, server, alice, "Timed thread", "", "body", base.Add(time.Hour))
	createCommentDirect(t, server, thread, alice, nil, "reply", base.Add(5*time.Hour))
	server.now = func() time.Time { return base.Add(7 * time.Hour) }

	// Literal strings, so that a change to the server format breaks the test:
	// app.js parses datetime and keeps the title as the no-JavaScript fallback.
	row := frontPageRow(t, doRequest(t, server, http.MethodGet, "/", nil, signIn(t, server, alice), "").Body.String(), "Timed thread")
	for _, want := range []string{
		`<time datetime="2023-11-14T23:13:20Z" title="2023-11-14 23:13 UTC">6h ago</time>`,
		`<time class="act" datetime="2023-11-15T03:13:20Z" title="latest activity 2023-11-15 03:13 UTC" data-time-label="latest activity">2h</time>`,
	} {
		if !strings.Contains(row, want) {
			t.Errorf("front page row does not contain %q", want)
		}
	}
}

// frontPageRow returns the markup of the front-page row whose title is title.
func frontPageRow(t *testing.T, body, title string) string {
	t.Helper()

	for _, row := range strings.Split(body, `<li class="row">`) {
		if strings.Contains(row, title) {
			return row
		}
	}
	t.Fatalf("front page has no row for %q", title)
	return ""
}

func TestThreadNotFound(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	for _, path := range []string{"/threads/999", "/threads/0", "/threads/not-a-number"} {
		response := doRequest(t, server, http.MethodGet, path, nil, cookie, "")
		if response.Code != http.StatusNotFound {
			t.Errorf("%s status = %d, want %d", path, response.Code, http.StatusNotFound)
		}
	}
}

func TestRelativeTime(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()

	tests := []struct {
		name string
		t    time.Time
		want string
	}{
		{name: "future", t: now.Add(time.Minute), want: "now"},
		{name: "seconds", t: now.Add(-30 * time.Second), want: "now"},
		{name: "one minute", t: now.Add(-time.Minute), want: "1m"},
		{name: "minutes", t: now.Add(-5 * time.Minute), want: "5m"},
		{name: "one hour", t: now.Add(-time.Hour), want: "1h"},
		{name: "hours", t: now.Add(-3 * time.Hour), want: "3h"},
		{name: "one day", t: now.Add(-24 * time.Hour), want: "1d"},
		{name: "days", t: now.Add(-5 * 24 * time.Hour), want: "5d"},
		{name: "one month", t: now.Add(-30 * 24 * time.Hour), want: "1mo"},
		{name: "months", t: now.Add(-60 * 24 * time.Hour), want: "2mo"},
		{name: "one year", t: now.Add(-365 * 24 * time.Hour), want: "1y"},
		{name: "years", t: now.Add(-3 * 365 * 24 * time.Hour), want: "3y"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := relativeTime(test.t, now); got != test.want {
				t.Errorf("relativeTime = %q, want %q", got, test.want)
			}
		})
	}
}

func TestAgeText(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	for _, test := range []struct {
		when time.Time
		want string
	}{
		{when: now.Add(-10 * time.Second), want: "now"},
		{when: now.Add(-5 * time.Minute), want: "5m ago"},
	} {
		if got := ageText(test.when, now); got != test.want {
			t.Errorf("ageText(%v) = %q, want %q", test.when, got, test.want)
		}
	}
}

func TestThreadFollowAndUnfollow(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	bob := createTestUser(t, server, "bob", false)
	bobCookie := signIn(t, server, bob)
	thread := createThreadDirect(t, server, alice, "Follow me", "", "body", server.now())
	action := threadPath(thread.PublicID)

	assertFollows := func(want bool) {
		t.Helper()

		follows, err := server.db.FollowsThread(context.Background(), bob.ID, thread.ID)
		if err != nil {
			t.Fatalf("FollowsThread: %v", err)
		}
		if follows != want {
			t.Errorf("follows = %v, want %v", follows, want)
		}
	}

	response := postForm(t, server, action+"/follow", nil, bobCookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("follow status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	if location := response.Header().Get("Location"); location != action {
		t.Errorf("follow Location = %q, want %q", location, action)
	}
	assertFollows(true)

	// The endpoints are idempotent: a second follow must not undo the first.
	response = postForm(t, server, action+"/follow", nil, bobCookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("second follow status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	assertFollows(true)

	body := doRequest(t, server, http.MethodGet, action, nil, bobCookie, "").Body.String()
	for _, want := range []string{
		`class="inline-form follow-form"`,
		`action="` + action + `/unfollow"`,
		`aria-pressed="true"`,
		`>unfollow</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("follower's thread page does not contain %q", want)
		}
	}

	response = postForm(t, server, action+"/unfollow", nil, bobCookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("unfollow status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	if location := response.Header().Get("Location"); location != action {
		t.Errorf("unfollow Location = %q, want %q", location, action)
	}
	assertFollows(false)

	response = postForm(t, server, action+"/unfollow", nil, bobCookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("second unfollow status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	assertFollows(false)

	body = doRequest(t, server, http.MethodGet, action, nil, bobCookie, "").Body.String()
	for _, want := range []string{
		`action="` + action + `/follow"`,
		`aria-pressed="false"`,
		`>follow</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("non-follower's thread page does not contain %q", want)
		}
	}
}

func TestThreadFollowJSON(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	bob := createTestUser(t, server, "bob", false)
	bobCookie := signIn(t, server, bob)
	thread := createThreadDirect(t, server, alice, "Follow me", "", "body", server.now())
	action := threadPath(thread.PublicID)

	response := doJSONPost(t, server, action+"/follow", bobCookie)
	if response.Code != http.StatusOK {
		t.Fatalf("follow status = %d, want %d", response.Code, http.StatusOK)
	}
	if contentType := response.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}

	var body followResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode follow response: %v (body %q)", err, response.Body.String())
	}
	want := followResponse{Following: true, ButtonText: "unfollow", Action: action + "/unfollow"}
	if body != want {
		t.Errorf("follow response = %+v, want %+v", body, want)
	}

	response = doJSONPost(t, server, action+"/unfollow", bobCookie)
	if response.Code != http.StatusOK {
		t.Fatalf("unfollow status = %d, want %d", response.Code, http.StatusOK)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode unfollow response: %v (body %q)", err, response.Body.String())
	}
	want = followResponse{Following: false, ButtonText: "follow", Action: action + "/follow"}
	if body != want {
		t.Errorf("unfollow response = %+v, want %+v", body, want)
	}
}

func TestThreadFollowDeletedThread(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	bob := createTestUser(t, server, "bob", false)
	bobCookie := signIn(t, server, bob)
	thread := createThreadDirect(t, server, alice, "Deleted", "", "body", server.now())
	if _, err := server.db.DeleteThread(context.Background(), thread.ID, server.now()); err != nil {
		t.Fatalf("DeleteThread: %v", err)
	}

	// This is the same refusal a vote or delete on a deleted thread gets.
	for _, endpoint := range []string{"follow", "unfollow"} {
		response := postForm(t, server, threadPath(thread.PublicID)+"/"+endpoint, nil, bobCookie)
		if response.Code != http.StatusNotFound {
			t.Errorf("%s status = %d, want %d", endpoint, response.Code, http.StatusNotFound)
		}
	}
}

func TestThreadPageTableOfContents(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)
	thread := createThreadDirect(t, server, alice, "Long post", "", `# Why we did it

## The setup

### A detail

# Results

## The numbers`, server.now())

	body := doRequest(t, server, http.MethodGet, threadPath(thread.PublicID), nil, cookie, "").Body.String()

	for _, want := range []string{
		`<nav class="toc" aria-label="Contents">`,
		`<details class="tocn">`,
		`<summary>contents</summary>`,
		`<a href="#h-why-we-did-it" class="on" aria-current="true">Why we did it</a>`,
		`<a href="#h-the-setup">The setup</a>`,
		`<a href="#h-results">Results</a>`,
		`<a href="#h-the-numbers">The numbers</a>`,
		`<a class="tc" href="#comments">0 comments ↓</a>`,
		`<h2 id="h-why-we-did-it">Why we did it</h2>`,
		`<h3 id="h-the-setup">The setup</h3>`,
		`<h4 id="h-a-detail">A detail</h4>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("thread page does not contain %q", want)
		}
	}

	// An h3 nests under the preceding h2, not at the top level.
	nested := strings.Index(body, `<a href="#h-the-setup">The setup</a>`)
	nextTop := strings.Index(body, `<a href="#h-results">Results</a>`)
	if nested < 0 || nextTop < 0 || nested > nextTop {
		t.Error("the h3 entry is not inside the h2 entry in the contents list")
	}
}

func TestThreadPageHidesShortTableOfContents(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)
	thread := createThreadDirect(t, server, alice, "Short post", "", "# One\n\n## Two", server.now())

	body := doRequest(t, server, http.MethodGet, threadPath(thread.PublicID), nil, cookie, "").Body.String()

	if strings.Contains(body, `class="toc"`) || strings.Contains(body, `class="tocn"`) {
		t.Error("a body with two headings shows a contents list")
	}
	if !strings.Contains(body, `<h2 id="h-one">One</h2>`) {
		t.Error("a short body does not get heading ids")
	}
}

func TestCommentHeadingsShiftWithoutIDs(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)
	thread := createThreadDirect(t, server, alice, "Comments", "", "body", server.now())
	createCommentDirect(t, server, thread, alice, nil, "# A comment heading", server.now())

	body := doRequest(t, server, http.MethodGet, threadPath(thread.PublicID), nil, cookie, "").Body.String()

	if !strings.Contains(body, "<h2>A comment heading</h2>") {
		t.Error("a comment heading did not shift down to h2")
	}
	if strings.Contains(body, `id="h-a-comment-heading"`) {
		t.Error("a comment heading got a heading id")
	}
}

func TestCreateThreadStoresHeadingIDs(t *testing.T) {
	server := newTestServer(t)
	alice := createTestUser(t, server, "alice", false)
	cookie := signIn(t, server, alice)

	response := postForm(t, server, "/threads", url.Values{
		"title": {"Long thread"},
		"body":  {"# One\n\n## Two\n\n# Three"},
	}, cookie)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("create status = %d, want %d", response.Code, http.StatusSeeOther)
	}

	threads, err := server.db.ListThreads(context.Background(), alice.ID, 10, 0, db.ThreadOrderActive)
	if err != nil || len(threads) != 1 {
		t.Fatalf("ListThreads: threads = %v, err = %v", threads, err)
	}
	for _, want := range []string{`<h2 id="h-one">One</h2>`, `<h3 id="h-two">Two</h3>`, `<h2 id="h-three">Three</h2>`} {
		if !strings.Contains(threads[0].BodyHTML, want) {
			t.Errorf("stored HTML = %q, want it to contain %q", threads[0].BodyHTML, want)
		}
	}
}

func createThreadDirect(t *testing.T, server *Server, user *db.User, title, rawURL, body string, at time.Time) *db.Thread {
	t.Helper()

	bodyHTML := ""
	if body != "" {
		rendered, err := markdown.RenderThread(body)
		if err != nil {
			t.Fatalf("render body: %v", err)
		}
		bodyHTML = string(rendered)
	}

	thread, err := server.db.CreateThread(context.Background(), user.ID, title, rawURL, body, bodyHTML, at)
	if err != nil {
		t.Fatalf("create thread: %v", err)
	}
	return thread
}
