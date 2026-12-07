package db

import (
	"context"
	"testing"
	"time"
)

func TestThreadLifecycle(t *testing.T) {
	database := migratedTestDB(t)
	ctx := context.Background()
	base := time.Unix(1_700_000_000, 0).UTC()

	alice, err := database.CreateUser(ctx, "alice", "hash", false, nil, base)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	first, err := database.CreateThread(ctx, alice.ID, "First", "", "first body", "<p>first body</p>", base)
	if err != nil {
		t.Fatalf("CreateThread first: %v", err)
	}
	second, err := database.CreateThread(ctx, alice.ID, "Second", "", "", "", base.Add(time.Minute))
	if err != nil {
		t.Fatalf("CreateThread second: %v", err)
	}
	third, err := database.CreateThread(ctx, alice.ID, "Third", "https://example.com/", "", "", base.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("CreateThread third: %v", err)
	}

	if first.Score != 1 || first.CommentCount != 0 {
		t.Errorf("new thread score/count = %d/%d, want 1/0", first.Score, first.CommentCount)
	}
	if !first.CreatedAt.Equal(base) || !first.LastActivityAt.Equal(base) {
		t.Errorf("new thread times = %v/%v, want %v", first.CreatedAt, first.LastActivityAt, base)
	}

	threads, err := database.ListThreads(ctx, alice.ID, 10, 0, ThreadOrderActive)
	if err != nil {
		t.Fatalf("ListThreads: %v", err)
	}
	assertThreadIDs(t, threads, third.ID, second.ID, first.ID)

	// Comment code moves a thread's last_activity_at; the list follows it.
	if _, err := database.ExecContext(ctx, `UPDATE threads SET last_activity_at = ? WHERE id = ?`, base.Add(3*time.Minute).Unix(), first.ID); err != nil {
		t.Fatalf("move activity: %v", err)
	}
	threads, err = database.ListThreads(ctx, alice.ID, 10, 0, ThreadOrderActive)
	if err != nil {
		t.Fatalf("ListThreads after activity: %v", err)
	}
	assertThreadIDs(t, threads, first.ID, third.ID, second.ID)

	deleted, err := database.DeleteThread(ctx, second.ID, base.Add(4*time.Minute))
	if err != nil {
		t.Fatalf("DeleteThread: %v", err)
	}
	if !deleted {
		t.Fatal("DeleteThread did not delete a live thread")
	}
	if deleted, err := database.DeleteThread(ctx, second.ID, base.Add(5*time.Minute)); err != nil || deleted {
		t.Errorf("second DeleteThread = %t, %v; want false, nil", deleted, err)
	}

	threads, err = database.ListThreads(ctx, alice.ID, 10, 0, ThreadOrderActive)
	if err != nil {
		t.Fatalf("ListThreads after delete: %v", err)
	}
	assertThreadIDs(t, threads, first.ID, third.ID)

	got, err := database.ThreadByID(ctx, second.ID)
	if err != nil || got == nil {
		t.Fatalf("ThreadByID deleted: thread = %v, err = %v", got, err)
	}
	if got.DeletedAt == nil {
		t.Error("soft-deleted thread has no deleted_at")
	}

	page, err := database.ListThreads(ctx, alice.ID, 1, 0, ThreadOrderActive)
	if err != nil {
		t.Fatalf("ListThreads page: %v", err)
	}
	assertThreadIDs(t, page, first.ID)

	count, err := database.CountThreads(ctx)
	if err != nil {
		t.Fatalf("CountThreads: %v", err)
	}
	if count != 2 {
		t.Errorf("CountThreads = %d, want 2 live threads", count)
	}
}

func TestListThreadsTopOrder(t *testing.T) {
	database := migratedTestDB(t)
	ctx := context.Background()
	base := time.Unix(1_700_000_000, 0).UTC()

	alice, err := database.CreateUser(ctx, "alice", "hash", false, nil, base)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	// This is the worked example of the top rank with K = 20. Thread A is at
	// position 100 with score 10, F at position 120 with score 1 and D at
	// position 140 with score 1. P is the average score of the three live
	// threads, (10 + 1 + 1) / 3 = 4. The ranks are 100 + 20 * log2(14) = 176.1
	// for A, and position + 20 * log2(5) = 166.4 for F and 186.4 for D, so the
	// top order is D, A, F: D is the newest thread and its 40 posts of position
	// outweigh A's score, while A's score outweighs F's 20 posts of position.
	//
	// The example is chosen so that both ways of getting P wrong change the
	// order. With P fixed at 1, A's rank is 169.2 and D's is 160, so A would
	// come first. If deleted threads counted towards P, P would be 28 (see
	// anchor below), F's rank would be 217.2 against A's 205.0, and F would
	// come before A.
	//
	// anchor holds the filler comments that move the threads to those
	// positions. It is deleted once they exist: it still counts towards the
	// positions, which include deleted threads, but not towards P, the average
	// score of the live threads. Its score is raised to 100 so that counting it
	// in P would change the order, as described above.
	anchor, err := database.CreateThread(ctx, alice.ID, "Anchor", "", "", "", base)
	if err != nil {
		t.Fatalf("CreateThread anchor: %v", err)
	}
	if _, err := database.ExecContext(ctx, `UPDATE threads SET score = 100 WHERE id = ?`, anchor.ID); err != nil {
		t.Fatalf("raise anchor score: %v", err)
	}
	insertFillerComments := func(count int, at time.Time) {
		t.Helper()
		if _, err := database.ExecContext(ctx, `
			WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			INSERT INTO comments (thread_id, author_id, body, body_html, created_at, public_id)
			SELECT ?, ?, '', '', ?, lower(hex(randomblob(4))) FROM n`, count, anchor.ID, alice.ID, at.Unix()); err != nil {
			t.Fatalf("insert %d filler comments: %v", count, err)
		}
	}
	// The anchor itself is the first post, so A follows 99 comments and sits
	// at position 100.
	insertFillerComments(99, base.Add(time.Second))
	a, err := database.CreateThread(ctx, alice.ID, "A", "", "", "", base.Add(2*time.Second))
	if err != nil {
		t.Fatalf("CreateThread A: %v", err)
	}
	insertFillerComments(19, base.Add(3*time.Second))
	f, err := database.CreateThread(ctx, alice.ID, "F", "", "", "", base.Add(4*time.Second))
	if err != nil {
		t.Fatalf("CreateThread F: %v", err)
	}
	insertFillerComments(19, base.Add(5*time.Second))
	d, err := database.CreateThread(ctx, alice.ID, "D", "", "", "", base.Add(6*time.Second))
	if err != nil {
		t.Fatalf("CreateThread D: %v", err)
	}
	if _, err := database.DeleteThread(ctx, anchor.ID, base.Add(time.Hour)); err != nil {
		t.Fatalf("DeleteThread anchor: %v", err)
	}

	for threadID, score := range map[int64]int64{a.ID: 10, f.ID: 1, d.ID: 1} {
		if _, err := database.ExecContext(ctx, `UPDATE threads SET score = ? WHERE id = ?`, score, threadID); err != nil {
			t.Fatalf("set score of thread %d: %v", threadID, err)
		}
	}
	// Activity runs D, F, A, so the activity order (A, F, D) is the reverse of
	// the top order, and A has the highest score, so the score order differs
	// too.
	for i, threadID := range []int64{d.ID, f.ID, a.ID} {
		if _, err := database.ExecContext(ctx, `UPDATE threads SET last_activity_at = ? WHERE id = ?`, base.Add(time.Duration(i+2)*time.Minute).Unix(), threadID); err != nil {
			t.Fatalf("set activity of thread %d: %v", threadID, err)
		}
	}

	threads, err := database.ListThreads(ctx, alice.ID, 10, 0, ThreadOrderTop)
	if err != nil {
		t.Fatalf("ListThreads top: %v", err)
	}
	assertThreadIDs(t, threads, d.ID, a.ID, f.ID)

	threads, err = database.ListThreads(ctx, alice.ID, 10, 0, ThreadOrderActive)
	if err != nil {
		t.Fatalf("ListThreads active: %v", err)
	}
	assertThreadIDs(t, threads, a.ID, f.ID, d.ID)

	// With score 4, F's rank is 183.4 and P rises to 5, which puts F above A's
	// 178.1. Three votes move F one place, past A, which is 20 posts behind it
	// in position.
	if _, err := database.ExecContext(ctx, `UPDATE threads SET score = 4 WHERE id = ?`, f.ID); err != nil {
		t.Fatalf("raise score of F: %v", err)
	}
	threads, err = database.ListThreads(ctx, alice.ID, 10, 0, ThreadOrderTop)
	if err != nil {
		t.Fatalf("ListThreads top after raising F: %v", err)
	}
	assertThreadIDs(t, threads, d.ID, f.ID, a.ID)

	// With A at 9 and F at 8, P is 6 and F and D have the same rank on paper:
	// 20 * log2(14) for F's score and 20 * log2(7) for D's, plus 20 posts of
	// position. The newer thread, D, must come first.
	if _, err := database.ExecContext(ctx, `UPDATE threads SET score = 9 WHERE id = ?`, a.ID); err != nil {
		t.Fatalf("lower score of A: %v", err)
	}
	if _, err := database.ExecContext(ctx, `UPDATE threads SET score = 8 WHERE id = ?`, f.ID); err != nil {
		t.Fatalf("raise score of F: %v", err)
	}
	threads, err = database.ListThreads(ctx, alice.ID, 10, 0, ThreadOrderTop)
	if err != nil {
		t.Fatalf("ListThreads top with equal ranks: %v", err)
	}
	assertThreadIDs(t, threads, d.ID, f.ID, a.ID)
}

func TestUpdateThreadRequiresAuthor(t *testing.T) {
	database := migratedTestDB(t)
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0).UTC()

	alice, err := database.CreateUser(ctx, "alice", "hash", false, nil, now)
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	bob, err := database.CreateUser(ctx, "bob", "hash", false, nil, now)
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}

	thread, err := database.CreateThread(ctx, alice.ID, "Original", "", "old", "<p>old</p>", now)
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	editedAt := now.Add(time.Hour)
	updated, err := database.UpdateThread(ctx, thread.ID, bob.ID, "Hijacked", "", "new", "<p>new</p>", editedAt)
	if err != nil {
		t.Fatalf("UpdateThread as bob: %v", err)
	}
	if updated {
		t.Fatal("a non-author updated the thread")
	}

	updated, err = database.UpdateThread(ctx, thread.ID, alice.ID, "Edited", "https://example.com/", "new body", "<p>new body</p>", editedAt)
	if err != nil {
		t.Fatalf("UpdateThread as alice: %v", err)
	}
	if !updated {
		t.Fatal("the author could not update the thread")
	}

	got, err := database.ThreadByID(ctx, thread.ID)
	if err != nil || got == nil {
		t.Fatalf("ThreadByID: thread = %v, err = %v", got, err)
	}
	if got.Title != "Edited" || got.URL != "https://example.com/" || got.Body != "new body" || got.BodyHTML != "<p>new body</p>" {
		t.Errorf("updated thread = %+v", got)
	}
	if got.EditedAt == nil || !got.EditedAt.Equal(editedAt) {
		t.Errorf("EditedAt = %v, want %v", got.EditedAt, editedAt)
	}
	if !got.LastActivityAt.Equal(now) {
		t.Errorf("LastActivityAt = %v, want editing not to change it (%v)", got.LastActivityAt, now)
	}
}

func TestDeletedUserAuthorName(t *testing.T) {
	database := migratedTestDB(t)
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0).UTC()

	alice, err := database.CreateUser(ctx, "alice", "hash", false, nil, now)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	thread, err := database.CreateThread(ctx, alice.ID, "Thread", "", "body", "<p>body</p>", now)
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	if _, err := database.ExecContext(ctx, `UPDATE users SET deleted_at = ? WHERE id = ?`, now.Unix(), alice.ID); err != nil {
		t.Fatalf("delete user: %v", err)
	}

	got, err := database.ThreadByID(ctx, thread.ID)
	if err != nil || got == nil {
		t.Fatalf("ThreadByID: thread = %v, err = %v", got, err)
	}
	if got.AuthorName() != "[deleted user]" {
		t.Errorf("AuthorName = %q, want [deleted user]", got.AuthorName())
	}
}

func assertThreadIDs(t *testing.T, threads []Thread, want ...int64) {
	t.Helper()

	if len(threads) != len(want) {
		t.Fatalf("thread count = %d, want %d", len(threads), len(want))
	}
	for i, id := range want {
		if threads[i].ID != id {
			t.Errorf("thread %d ID = %d, want %d", i, threads[i].ID, id)
		}
	}
}
