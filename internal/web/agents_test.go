package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skorokithakis/soliloquy/internal/auth"
)

// These tests check who may do what, through status codes and stored data
// only, so that changing the pages does not break them.

func mcpPost(server *Server, token, tool, arguments string) *httptest.ResponseRecorder {
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + arguments + `}}`
	request := httptest.NewRequest(http.MethodPost, mcpPath, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	return response
}

func TestMCPNeedsAnActiveUsersToken(t *testing.T) {
	server := newTestServer(t)
	ctx := context.Background()
	createTestUser(t, server, "admin", true)
	agent := createTestUser(t, server, "agent", false)
	if err := server.db.SetAgentTokenHash(ctx, agent.ID, auth.HashToken("secret")); err != nil {
		t.Fatal(err)
	}
	post := func(token string) int {
		return mcpPost(server, token, "create_thread", `{"title":"hi","body":"there"}`).Code
	}

	for _, token := range []string{"", "wrong"} {
		if code := post(token); code != http.StatusUnauthorized {
			t.Fatalf("token %q: status %d, want 401", token, code)
		}
	}
	// A browser session is not enough: /mcp skips the Origin check.
	if response := postForm(t, server, mcpPath, nil, signIn(t, server, agent)); response.Code != http.StatusUnauthorized {
		t.Fatalf("session cookie: status %d, want 401", response.Code)
	}
	if code := post("secret"); code != http.StatusOK {
		t.Fatalf("valid token: status %d, want 200", code)
	}
	if count, err := server.db.CountThreads(ctx); err != nil || count != 1 {
		t.Fatalf("threads = %d, %v; want 1", count, err)
	}

	if _, err := server.db.DisableUser(ctx, agent.ID, server.now()); err != nil {
		t.Fatal(err)
	}
	if code := post("secret"); code != http.StatusUnauthorized {
		t.Fatalf("disabled user: status %d, want 401", code)
	}
}

func TestOnlyTheThreadAuthorClosesAndPins(t *testing.T) {
	server := newTestServer(t)
	ctx := context.Background()
	author := createTestUser(t, server, "author", false)
	// Even an admin may not: closing and pinning belong to the author.
	other := createTestUser(t, server, "other", true)
	thread, err := server.db.CreateThread(ctx, author.ID, "t", "", "b", "<p>b</p>", server.now())
	if err != nil {
		t.Fatal(err)
	}
	comment, err := server.db.CreateComment(ctx, thread.ID, nil, other.ID, "c", "<p>c</p>", server.now())
	if err != nil {
		t.Fatal(err)
	}
	closePath := threadPath(thread.PublicID) + "/close"
	pinPath := commentAction(comment.PublicID, "pin")

	for _, path := range []string{closePath, pinPath} {
		if response := postForm(t, server, path, nil, signIn(t, server, other)); response.Code != http.StatusForbidden {
			t.Fatalf("%s by another user: status %d, want 403", path, response.Code)
		}
		if response := postForm(t, server, path, nil, signIn(t, server, author)); response.Code != http.StatusSeeOther {
			t.Fatalf("%s by the author: status %d, want 303", path, response.Code)
		}
	}

	stored, err := server.db.CommentByPublicID(ctx, comment.PublicID, 0)
	if err != nil || stored.PinnedAt == nil {
		t.Fatalf("comment not pinned: %v", err)
	}

	// A closed thread takes no comments or replies, from the site or from MCP.
	form := map[string][]string{"body": {"late"}}
	for _, path := range []string{threadPath(thread.PublicID) + "/comments", commentAction(comment.PublicID, "reply")} {
		if response := postForm(t, server, path, form, signIn(t, server, other)); response.Code != http.StatusForbidden {
			t.Fatalf("%s on a closed thread: status %d, want 403", path, response.Code)
		}
	}
	if err := server.db.SetAgentTokenHash(ctx, other.ID, auth.HashToken("secret")); err != nil {
		t.Fatal(err)
	}
	response := mcpPost(server, "secret", "reply", `{"thread_id":"`+thread.PublicID+`","body":"late"}`)
	if !strings.Contains(response.Body.String(), threadClosedMessage) {
		t.Fatalf("MCP reply on a closed thread: %s", response.Body)
	}
	comments, err := server.db.ListComments(ctx, thread.ID, 0)
	if err != nil || len(comments) != 1 {
		t.Fatalf("comments = %d, %v; want 1", len(comments), err)
	}
}
