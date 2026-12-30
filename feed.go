package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	fetchWorkers    = 8
	fetchTimeout    = 30 * time.Second
	maxFeedBytes    = 10 << 20
	maxSummaryRunes = 600
)

// Item is one article of a feed, the same for all feed formats.
type Item struct {
	ID        string
	FeedName  string
	FeedURL   string
	Title     string
	Link      string
	Published time.Time // zero if the feed gives no usable date
	Summary   string
}

// FeedState holds the HTTP validators for the next conditional GET.
type FeedState struct {
	ETag         string
	LastModified string
}

type FetchResult struct {
	Feed        FeedConfig
	Items       []Item
	State       FeedState
	NotModified bool
	Err         error
}

// fetchFeeds returns one result for each feed, in the order of feeds.
// A feed that fails does not stop the others.
func fetchFeeds(ctx context.Context, client *http.Client, userAgent string, feeds []FeedConfig, states map[string]FeedState) []FetchResult {
	results := make([]FetchResult, len(feeds))
	slots := make(chan struct{}, fetchWorkers)
	var wg sync.WaitGroup
	for i, feed := range feeds {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			results[i] = fetchFeed(ctx, client, userAgent, feed, states[feed.URL])
		})
	}
	wg.Wait()
	return results
}

func fetchFeed(ctx context.Context, client *http.Client, userAgent string, feed FeedConfig, state FeedState) FetchResult {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()

	result := FetchResult{Feed: feed, State: state}
	fail := func(err error) FetchResult {
		result.Err = fmt.Errorf("feed %q: %w", feed.Name, err)
		return result
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feed.URL, nil)
	if err != nil {
		return fail(err)
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/rdf+xml, application/xml, text/xml")
	if state.ETag != "" {
		req.Header.Set("If-None-Match", state.ETag)
	}
	if state.LastModified != "" {
		req.Header.Set("If-Modified-Since", state.LastModified)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fail(err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNotModified:
		result.NotModified = true
		return result
	case http.StatusOK:
	default:
		return fail(fmt.Errorf("HTTP status %s", resp.Status))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes+1))
	if err != nil {
		return fail(err)
	}
	if len(body) > maxFeedBytes {
		return fail(fmt.Errorf("feed is larger than %d bytes", maxFeedBytes))
	}
	items, err := parseFeed(body, feed)
	if err != nil {
		return fail(err)
	}
	result.Items = items
	result.State = FeedState{ETag: resp.Header.Get("ETag"), LastModified: resp.Header.Get("Last-Modified")}
	return result
}

// element is an XML element of a feed entry, reduced to what ai-feed reads.
type element struct {
	space     string
	text      string // all character data, also that of child elements
	href, rel string
}

func (e *element) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	e.space = start.Name.Space
	for _, attr := range start.Attr {
		switch attr.Name.Local {
		case "href":
			e.href = attr.Value
		case "rel":
			e.rel = attr.Value
		}
	}

	var text strings.Builder
	for depth := 0; depth >= 0; {
		token, err := d.Token()
		if err != nil {
			return err
		}
		switch t := token.(type) {
		case xml.StartElement:
			depth++
			// Atom XHTML content: keep the words of two blocks apart.
			if blockTags[t.Name.Local] {
				text.WriteByte(' ')
			}
		case xml.EndElement:
			depth--
		case xml.CharData:
			text.Write(t)
		}
	}
	e.text = strings.TrimSpace(text.String())
	return nil
}

type entry struct {
	Titles       []element `xml:"title"`
	Links        []element `xml:"link"`
	GUIDs        []element `xml:"guid"`
	IDs          []element `xml:"id"`
	Descriptions []element `xml:"description"`
	Summaries    []element `xml:"summary"`
	Contents     []element `xml:"content"`
	Encoded      []element `xml:"encoded"`
	PubDates     []element `xml:"pubDate"`
	Published    []element `xml:"published"`
	DCDates      []element `xml:"date"`
	Updated      []element `xml:"updated"`
}

// coreElements drops elements that extensions add under the same name, such
// as media:title or atom:link inside an RSS item.
func coreElements(elements []element) []element {
	var core []element
	for _, e := range elements {
		switch e.space {
		case "", "http://purl.org/rss/1.0/", "http://www.w3.org/2005/Atom":
			core = append(core, e)
		}
	}
	return core
}

func firstText(groups ...[]element) string {
	for _, group := range groups {
		for _, e := range group {
			if e.text != "" {
				return e.text
			}
		}
	}
	return ""
}

func parseFeed(data []byte, feed FeedConfig) ([]Item, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	// Real feeds often hold HTML entities such as &nbsp; that XML does not define.
	dec.Strict = false
	dec.Entity = xml.HTMLEntity
	dec.CharsetReader = charsetReader

	var root xml.StartElement
	for root.Name.Local == "" {
		token, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("find the root element: %w", err)
		}
		if start, ok := token.(xml.StartElement); ok {
			root = start
		}
	}

	var doc struct {
		ChannelItems []entry `xml:"channel>item"` // RSS 2.0
		Items        []entry `xml:"item"`         // RSS 1.0
		Entries      []entry `xml:"entry"`        // Atom
	}
	switch root.Name.Local {
	case "rss", "RDF", "feed":
	default:
		return nil, fmt.Errorf("not an RSS or Atom feed: root element <%s>", root.Name.Local)
	}
	if err := dec.DecodeElement(&doc, &root); err != nil {
		return nil, fmt.Errorf("parse feed: %w", err)
	}

	base, err := url.Parse(feed.URL)
	if err != nil {
		return nil, err
	}
	var items []Item
	for _, e := range slices.Concat(doc.ChannelItems, doc.Items, doc.Entries) {
		if item, ok := e.item(feed, base); ok {
			items = append(items, item)
		}
	}
	return items, nil
}

// item reports false for an entry with neither a title nor a link.
func (e entry) item(feed FeedConfig, base *url.URL) (Item, bool) {
	title := plainText(firstText(coreElements(e.Titles)))

	var rawLink string
	for _, l := range coreElements(e.Links) {
		if l.text != "" {
			rawLink = l.text
			break
		}
		if l.href != "" && (l.rel == "" || l.rel == "alternate") {
			rawLink = l.href
			break
		}
	}
	guid := firstText(coreElements(e.GUIDs), coreElements(e.IDs))
	link := webLink(base, rawLink)
	if link == "" && (strings.HasPrefix(guid, "https://") || strings.HasPrefix(guid, "http://")) {
		link = webLink(base, guid)
	}
	if title == "" && link == "" {
		return Item{}, false
	}

	id := guid
	if id == "" {
		id = rawLink
	}
	if id == "" {
		sum := sha256.Sum256([]byte(title + rawLink))
		id = hex.EncodeToString(sum[:])
	}
	if !isGlobalID(id) {
		id = feed.URL + " " + id
	}

	summary := firstText(coreElements(e.Descriptions), coreElements(e.Summaries), e.Encoded, coreElements(e.Contents))

	return Item{
		ID:        id,
		FeedName:  feed.Name,
		FeedURL:   feed.URL,
		Title:     title,
		Link:      link,
		Published: parseDate(firstText(e.PubDates, e.Published, e.DCDates, e.Updated)),
		Summary:   truncate(plainText(summary), maxSummaryRunes),
	}, true
}

// isGlobalID reports whether an ID has a form that is unique across feeds. Then
// an article that is in two feeds of one publisher is sent one time. Other IDs,
// such as "1234", can mean different articles in different feeds.
func isGlobalID(id string) bool {
	id = strings.ToLower(id)
	for _, prefix := range []string{"http://", "https://", "tag:", "urn:"} {
		if strings.HasPrefix(id, prefix) {
			return true
		}
	}
	return false
}

// webLink resolves raw against the feed URL. It returns "" for a link that is
// not http or https, because links go into email and Telegram messages.
func webLink(base *url.URL, raw string) string {
	if raw == "" {
		return ""
	}
	ref, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	link := base.ResolveReference(ref).String()
	if !isHTTPURL(link) {
		return ""
	}
	return link
}

var dateLayouts = []string{
	time.RFC3339,
	time.RFC1123Z,
	time.RFC1123,
	"Mon, 2 Jan 2006 15:04:05 -0700",
	"Mon, 2 Jan 2006 15:04:05 MST",
	"2 Jan 2006 15:04:05 -0700",
	time.RFC822Z,
	time.RFC822,
	"2006-01-02T15:04:05",
	time.DateOnly,
}

func parseDate(s string) time.Time {
	for _, layout := range dateLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

var blockTags = map[string]bool{
	"br": true, "div": true, "p": true, "li": true, "ul": true, "ol": true, "tr": true, "td": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
}

var (
	hiddenHTML = regexp.MustCompile(`(?is)<!--.*?-->|<script\b.*?</script>|<style\b.*?</style>`)
	// A "<" before a space or a digit is text ("p < 0.05"), not a tag.
	htmlTag = regexp.MustCompile(`</?([a-zA-Z][a-zA-Z0-9:-]*)[^>]*>`)
)

// plainText removes HTML markup and entities and collapses white space.
func plainText(s string) string {
	s = hiddenHTML.ReplaceAllString(s, " ")
	s = htmlTag.ReplaceAllStringFunc(s, func(tag string) string {
		// Inline tags add no space, so that H<sub>2</sub>O stays one word.
		if blockTags[strings.ToLower(htmlTag.FindStringSubmatch(tag)[1])] {
			return " "
		}
		return ""
	})
	return strings.Join(strings.Fields(html.UnescapeString(s)), " ")
}

func truncate(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

// windows1252 maps the bytes 0x80-0x9F, where it differs from ISO 8859-1.
var windows1252 = []rune("€\u0081‚ƒ„…†‡ˆ‰Š‹Œ\u008dŽ\u008f\u0090‘’“”•–—˜™š›œ\u009džŸ")

// charsetReader covers the single-byte Western charsets that some older feeds
// declare. It avoids a dependency on golang.org/x/net.
func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(charset) {
	case "iso-8859-1", "latin1", "windows-1252", "us-ascii":
	default:
		return nil, errors.New("unsupported charset " + charset)
	}
	data, err := io.ReadAll(input)
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	for _, b := range data {
		if b >= 0x80 && b <= 0x9F {
			out.WriteRune(windows1252[b-0x80])
		} else {
			out.WriteRune(rune(b))
		}
	}
	return strings.NewReader(out.String()), nil
}
