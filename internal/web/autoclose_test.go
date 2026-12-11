package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIdleThreadsCloseOnlyWithASummary(t *testing.T) {
	status := http.StatusInternalServerError
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(`{"choices":[{"message":{"content":"**Resolution:** done."}}]}`))
	}))
	defer model.Close()

	server := newTestServer(t)
	server.cfg.AutoCloseDays, server.cfg.AIURL, server.cfg.AIModel = 30, model.URL, "m"
	ctx := context.Background()
	author := createTestUser(t, server, "author", false)
	newThread := func(age int) int64 {
		thread, err := server.db.CreateThread(ctx, author.ID, "t", "", "b", "<p>b</p>", server.now().AddDate(0, 0, -age))
		if err != nil {
			t.Fatal(err)
		}
		return thread.ID
	}
	idle, fresh := newThread(31), newThread(29)
	publicID := func(id int64) string {
		thread, err := server.db.ThreadByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return thread.PublicID
	}
	check := func(step string, id int64, wantClosed bool, wantSummary string) {
		t.Helper()
		server.closeIdleThreads(ctx)
		thread, err := server.db.ThreadByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if (thread.ClosedAt != nil) != wantClosed || thread.Summary != wantSummary {
			t.Fatalf("%s: closed %v, summary %q", step, thread.ClosedAt != nil, thread.Summary)
		}
	}

	check("model fails", idle, false, "")
	status = http.StatusOK
	check("model works", idle, true, "**Resolution:** done.")
	check("recent thread", fresh, false, "")

	// A reopened thread loses its summary and is not closed again at once.
	if err := server.db.SetThreadClosed(ctx, idle, false, server.now()); err != nil {
		t.Fatal(err)
	}
	check("reopened", idle, false, "")

	// Closing by hand writes a summary too.
	response := postForm(t, server, "/threads/"+publicID(fresh)+"/close", nil, signIn(t, server, author))
	if response.Code != http.StatusSeeOther {
		t.Fatalf("close: status %d", response.Code)
	}
	server.waitBackground()
	check("closed by hand", fresh, true, "**Resolution:** done.")
}
