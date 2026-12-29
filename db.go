package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// migrations[i] brings the schema from version i to version i+1.
// Never change an entry that a release holds. Add a new one.
var migrations = []string{
	`CREATE TABLE feeds (
		url           TEXT PRIMARY KEY,
		name          TEXT NOT NULL,
		etag          TEXT,
		last_modified TEXT,
		last_fetch_at TEXT              -- RFC 3339 UTC
	);
	CREATE TABLE articles (
		id           TEXT PRIMARY KEY,  -- guid/id, else link, else sha256(title+link)
		feed_url     TEXT NOT NULL REFERENCES feeds(url),
		title        TEXT NOT NULL,
		link         TEXT,
		published_at TEXT,
		ranked_at    TEXT NOT NULL,
		score        INTEGER NOT NULL,
		reason       TEXT,
		model        TEXT NOT NULL,     -- provider/model that gave the score
		sent_at      TEXT               -- NULL: ranked, not sent (below min_score or past top_n)
	);
	CREATE INDEX articles_sent_at ON articles(sent_at);`,
	// Add the feed URL to IDs that are not unique across feeds, as isGlobalID
	// does for new articles. LIKE ignores the case of ASCII letters.
	`UPDATE articles SET id = feed_url || ' ' || id
	WHERE id NOT LIKE 'http://%' AND id NOT LIKE 'https://%'
		AND id NOT LIKE 'tag:%' AND id NOT LIKE 'urn:%';`,
}

type Store struct {
	db *sql.DB
}

// ArticleRecord is one ranked article as the store keeps it.
type ArticleRecord struct {
	Item   Item
	Score  int
	Reason string
	Model  string
	Sent   bool
}

// Run is what one successful run adds to the database.
type Run struct {
	Time          time.Time
	Articles      []ArticleRecord
	FeedStates    map[string]FeedState // by feed URL
	RetentionDays int
}

// openStore opens the database, creates it if necessary, and migrates it.
func openStore(ctx context.Context, path string) (*Store, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// A URI keeps a "?" or "#" in the path apart from the parameters.
	dsn := (&url.URL{Scheme: "file", Path: path}).String() +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version > len(migrations) {
			return fmt.Errorf("schema version %d is newer than this program supports (%d)", version, len(migrations))
		}
		for _, migration := range migrations[version:] {
			if _, err := tx.ExecContext(ctx, migration); err != nil {
				return fmt.Errorf("migrate: %w", err)
			}
		}
		// PRAGMA does not accept a bound parameter.
		_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", len(migrations)))
		return err
	})
}

func (s *Store) inTransaction(ctx context.Context, work func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // no effect after Commit
	if err := work(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) UpsertFeeds(ctx context.Context, feeds []FeedConfig) error {
	err := s.inTransaction(ctx, func(tx *sql.Tx) error {
		for _, f := range feeds {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO feeds (url, name) VALUES (?, ?)
				ON CONFLICT (url) DO UPDATE SET name = excluded.name`,
				f.URL, f.Name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("save feeds: %w", err)
	}
	return nil
}

// FeedStates returns the stored HTTP validators, by feed URL.
func (s *Store) FeedStates(ctx context.Context) (map[string]FeedState, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT url, COALESCE(etag, ''), COALESCE(last_modified, '') FROM feeds")
	if err != nil {
		return nil, fmt.Errorf("read feeds: %w", err)
	}
	defer rows.Close()

	states := make(map[string]FeedState)
	for rows.Next() {
		var feedURL string
		var state FeedState
		if err := rows.Scan(&feedURL, &state.ETag, &state.LastModified); err != nil {
			return nil, fmt.Errorf("read feeds: %w", err)
		}
		states[feedURL] = state
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read feeds: %w", err)
	}
	return states, nil
}

// KnownIDs returns the IDs of items that are already in the database.
func (s *Store) KnownIDs(ctx context.Context, items []Item) (map[string]bool, error) {
	stmt, err := s.db.PrepareContext(ctx, "SELECT EXISTS (SELECT 1 FROM articles WHERE id = ?)")
	if err != nil {
		return nil, fmt.Errorf("read articles: %w", err)
	}
	defer stmt.Close()

	known := make(map[string]bool)
	for _, item := range items {
		var exists bool
		if err := stmt.QueryRowContext(ctx, item.ID).Scan(&exists); err != nil {
			return nil, fmt.Errorf("read articles: %w", err)
		}
		if exists {
			known[item.ID] = true
		}
	}
	return known, nil
}

// SaveRun records a run and prunes old articles, all or nothing.
// The feeds of the articles must be in the database (see UpsertFeeds).
func (s *Store) SaveRun(ctx context.Context, run Run) error {
	now := formatTime(run.Time)
	err := s.inTransaction(ctx, func(tx *sql.Tx) error {
		for _, a := range run.Articles {
			var published, sent sql.NullString
			if !a.Item.Published.IsZero() {
				published = sql.NullString{String: formatTime(a.Item.Published), Valid: true}
			}
			if a.Sent {
				sent = sql.NullString{String: now, Valid: true}
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO articles
				(id, feed_url, title, link, published_at, ranked_at, score, reason, model, sent_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (id) DO NOTHING`,
				a.Item.ID, a.Item.FeedURL, a.Item.Title, a.Item.Link, published,
				now, a.Score, a.Reason, a.Model, sent); err != nil {
				return fmt.Errorf("article %q: %w", a.Item.ID, err)
			}
		}
		for feedURL, state := range run.FeedStates {
			if _, err := tx.ExecContext(ctx,
				"UPDATE feeds SET etag = ?, last_modified = ?, last_fetch_at = ? WHERE url = ?",
				state.ETag, state.LastModified, now, feedURL); err != nil {
				return fmt.Errorf("feed %s: %w", feedURL, err)
			}
		}
		cutoff := formatTime(run.Time.AddDate(0, 0, -run.RetentionDays))
		_, err := tx.ExecContext(ctx, "DELETE FROM articles WHERE ranked_at < ?", cutoff)
		return err
	})
	if err != nil {
		return fmt.Errorf("save run: %w", err)
	}
	return nil
}

// formatTime gives fixed-width UTC strings, so their text order is time order.
func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}
