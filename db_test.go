package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testFeed = FeedConfig{Name: "F", URL: "https://example.org/feed"}

func openTestStore(t *testing.T, path string) *Store {
	t.Helper()
	store, err := openStore(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.UpsertFeeds(context.Background(), []FeedConfig{testFeed}); err != nil {
		t.Fatal(err)
	}
	return store
}

func record(id string, sent bool) ArticleRecord {
	return ArticleRecord{
		Item:  Item{ID: id, FeedURL: testFeed.URL, Title: id},
		Score: 70, Model: "test/model", Sent: sent,
	}
}

func countRows(t *testing.T, s *Store, where string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM articles WHERE " + where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestStoreKeepsDataAfterReopen(t *testing.T) {
	ctx := context.Background()
	// "?" and "#" must stay part of the file name.
	path := filepath.Join(t.TempDir(), "sub dir", "a?b#c.db")
	store := openTestStore(t, path)
	err := store.SaveRun(ctx, Run{
		Time:          time.Now(),
		Articles:      []ArticleRecord{record("sent", true), record("unsent", false)},
		FeedStates:    map[string]FeedState{testFeed.URL: {ETag: "e", LastModified: "m"}},
		RetentionDays: 180,
	})
	if err != nil {
		t.Fatal(err)
	}
	store.Close()

	store = openTestStore(t, path)
	known, err := store.KnownIDs(ctx, []Item{{ID: "sent"}, {ID: "unsent"}, {ID: "new"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(known) != 2 || !known["sent"] || !known["unsent"] {
		t.Errorf("known = %v", known)
	}
	states, err := store.FeedStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := states[testFeed.URL]; got != (FeedState{ETag: "e", LastModified: "m"}) {
		t.Errorf("feed state = %+v", got)
	}
	if n := countRows(t, store, "sent_at IS NOT NULL AND id = 'sent'"); n != 1 {
		t.Errorf("sent rows = %d", n)
	}
	if n := countRows(t, store, "sent_at IS NULL AND id = 'unsent'"); n != 1 {
		t.Errorf("unsent rows = %d", n)
	}
}

func TestSaveRunPrunesOldArticles(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t, filepath.Join(t.TempDir(), "a.db"))
	now := time.Now()
	for _, run := range []Run{
		{Time: now.AddDate(0, 0, -31), Articles: []ArticleRecord{record("old", true)}, RetentionDays: 30},
		{Time: now.AddDate(0, 0, -29), Articles: []ArticleRecord{record("recent", true)}, RetentionDays: 30},
		{Time: now, RetentionDays: 30},
	} {
		if err := store.SaveRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	if countRows(t, store, "id = 'old'") != 0 || countRows(t, store, "id = 'recent'") != 1 {
		t.Error("prune did not remove exactly the old article")
	}
}

func TestSaveRunRollsBackOnError(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t, filepath.Join(t.TempDir(), "a.db"))
	bad := record("bad", true)
	bad.Item.FeedURL = "https://unknown.example.org"
	err := store.SaveRun(ctx, Run{
		Time:          time.Now(),
		Articles:      []ArticleRecord{record("good", true), bad},
		FeedStates:    map[string]FeedState{testFeed.URL: {ETag: "e"}},
		RetentionDays: 180,
	})
	if err == nil {
		t.Fatal("want a foreign key error")
	}
	states, err := store.FeedStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if countRows(t, store, "1") != 0 || states[testFeed.URL].ETag != "" {
		t.Error("the failed run left data behind")
	}
}

func TestMigrationAddsFeedToLocalIDs(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "a.db")

	all := migrations
	t.Cleanup(func() { migrations = all })
	migrations = all[:1]
	store := openTestStore(t, path)
	globalIDs := []string{"https://example.org/a", "HTTP://example.org/b", "tag:example.org,2026:a", "urn:uuid:1"}
	run := Run{Time: time.Now(), Articles: []ArticleRecord{record("1234", true)}, RetentionDays: 180}
	for _, id := range globalIDs {
		run.Articles = append(run.Articles, record(id, true))
	}
	if err := store.SaveRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	store.Close()

	migrations = all
	// The second open must not change the IDs again.
	openTestStore(t, path).Close()
	store = openTestStore(t, path)
	want := []Item{{ID: testFeed.URL + " 1234"}}
	for _, id := range globalIDs {
		want = append(want, Item{ID: id})
	}
	known, err := store.KnownIDs(ctx, want)
	if err != nil {
		t.Fatal(err)
	}
	if len(known) != len(want) || countRows(t, store, "sent_at IS NOT NULL") != len(want) {
		t.Errorf("known = %v, want all of %v", known, want)
	}
}

func TestOpenStoreRejectsNewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	store := openTestStore(t, path)
	if _, err := store.db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	store.Close()
	_, err := openStore(context.Background(), path)
	if err == nil || !strings.Contains(err.Error(), "newer") {
		t.Errorf("error = %v", err)
	}
}
