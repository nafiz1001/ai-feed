package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

var sampleFeed = FeedConfig{Name: "Sample", URL: "https://example.org/feed"}

func parseSample(t *testing.T, path string) []Item {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	items, err := parseFeed(data, sampleFeed)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func wantItem(id, title, link, summary string, published time.Time) Item {
	return Item{
		ID: id, FeedName: sampleFeed.Name, FeedURL: sampleFeed.URL,
		Title: title, Link: link, Summary: summary, Published: published,
	}
}

func checkItems(t *testing.T, got, want []Item) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d items, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("item %d:\n got %+v\nwant %+v", i, got[i], want[i])
		}
	}
}

func TestParseRSS2(t *testing.T) {
	got := parseSample(t, "testdata/rss2.xml")
	// The third item has no guid and no link, so its ID is a hash.
	scope := sampleFeed.URL + " "
	if len(got) != 4 || len(got[2].ID) != len(scope)+64 {
		t.Fatalf("unexpected items: %+v", got)
	}
	got[2].ID = "hash"
	checkItems(t, got, []Item{
		wantItem("tag:example.org,2026:a", "Long reads & structural variants", "https://example.org/a",
			"First paragraph, H2O and p < 0.05. Second.", time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC)),
		wantItem(scope+"/b", "No guid, only encoded content", "https://example.org/b", "Body text", time.Time{}),
		wantItem("hash", "No guid and no link here", "", "Plain", time.Time{}),
		wantItem(scope+"s", "Script link", "", "", time.Time{}),
	})
}

func TestParseAtom(t *testing.T) {
	checkItems(t, parseSample(t, "testdata/atom.xml"), []Item{
		wantItem("urn:uuid:1", "An Atom entry", "https://example.org/atom-a", "One Two",
			time.Date(2026, 12, 27, 7, 30, 0, 500_000_000, time.UTC)),
	})
}

func TestParseRSS1(t *testing.T) {
	checkItems(t, parseSample(t, "testdata/rss1.xml"), []Item{
		wantItem("https://example.org/r", "An RDF item", "https://example.org/r", "Summary of the item.",
			time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)),
	})
}

func TestItemIDAcrossFeeds(t *testing.T) {
	for _, tt := range []struct {
		guid     string
		wantSame bool
	}{
		{"1234", false},
		{"https://example.org/a", true},
		{"HTTPS://example.org/a", true},
		{"tag:example.org,2026:a", true},
		{"urn:uuid:1", true},
	} {
		data := []byte(`<rss><channel><item><title>T</title><guid>` + tt.guid + `</guid></item></channel></rss>`)
		var ids []string
		for _, feedURL := range []string{"https://a.example/feed", "https://b.example/feed"} {
			items, err := parseFeed(data, FeedConfig{Name: "F", URL: feedURL})
			if err != nil || len(items) != 1 {
				t.Fatalf("items = %+v, error = %v", items, err)
			}
			ids = append(ids, items[0].ID)
		}
		if same := ids[0] == ids[1]; same != tt.wantSame {
			t.Errorf("guid %q: IDs %q, want same = %v", tt.guid, ids, tt.wantSame)
		}
	}
}

func TestParseLatin1(t *testing.T) {
	data := []byte("<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><rss><channel><item><title>Caf\xe9 \x93quoted\x94</title></item></channel></rss>")
	items, err := parseFeed(data, sampleFeed)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Title != "Café “quoted”" {
		t.Errorf("items = %+v", items)
	}
}

func TestParseRejectsHTMLPage(t *testing.T) {
	_, err := parseFeed([]byte("<html><body>Not found</body></html>"), sampleFeed)
	if err == nil || !strings.Contains(err.Error(), "root element <html>") {
		t.Errorf("error = %v", err)
	}
}

func TestTruncateCountsRunes(t *testing.T) {
	if got := truncate("ééééé", 3); got != "éé…" {
		t.Errorf("got %q", got)
	}
}

func TestFetchFeeds(t *testing.T) {
	sample, err := os.ReadFile("testdata/atom.xml")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != "test-agent" {
			t.Errorf("%s: User-Agent = %q", r.URL.Path, got)
		}
		switch {
		case r.URL.Path == "/broken":
			w.WriteHeader(http.StatusInternalServerError)
		case r.URL.Path == "/large":
			w.Write(make([]byte, maxFeedBytes+1))
		case r.Header.Get("If-None-Match") == `"v1"`:
			w.WriteHeader(http.StatusNotModified)
		default:
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Last-Modified", "Mon, 28 Dec 2026 10:00:00 GMT")
			w.Write(sample)
		}
	}))
	defer server.Close()

	feeds := []FeedConfig{
		{Name: "new", URL: server.URL + "/new"},
		{Name: "seen", URL: server.URL + "/seen"},
		{Name: "broken", URL: server.URL + "/broken"},
		{Name: "large", URL: server.URL + "/large"},
	}
	states := map[string]FeedState{feeds[1].URL: {ETag: `"v1"`}}
	results := fetchFeeds(context.Background(), server.Client(), "test-agent", feeds, states)

	if r := results[0]; r.Err != nil || len(r.Items) != 1 || r.State.ETag != `"v1"` || r.State.LastModified == "" {
		t.Errorf("new feed: %+v", r)
	}
	if r := results[1]; r.Err != nil || !r.NotModified || len(r.Items) != 0 || r.State.ETag != `"v1"` {
		t.Errorf("unchanged feed: %+v", r)
	}
	for _, r := range results[2:] {
		if r.Err == nil {
			t.Errorf("feed %s: want an error", r.Feed.Name)
		}
	}
}
