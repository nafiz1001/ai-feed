// Command ai-feed ranks new RSS and Atom articles against the user's interests
// and sends the best ones by email and Telegram.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// version goes into the User-Agent of requests to an OpenAI-compatible endpoint.
// A release build sets it with -ldflags "-X main.version=...".
var version = "dev"

// fetchRetryWaits are the waits before each new try when every feed fails.
// After the computer wakes up, a timer can start a run before the network is
// ready. It is a variable so that a test does not wait.
var fetchRetryWaits = []time.Duration{10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute}

type options struct {
	configPath string
	dryRun     bool
	verbose    bool
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run returns the process exit code: 0 success, 1 failure, 2 wrong usage.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, err := parseOptions(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return 2
	}
	level := slog.LevelInfo
	if opts.verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))

	cfg, err := loadConfig(opts.configPath)
	if err == nil {
		err = runFeeds(ctx, cfg, opts.dryRun, stdout, log)
	}
	if err != nil {
		fmt.Fprintln(stderr, "ai-feed:", err)
		return 1
	}
	return 0
}

func parseOptions(args []string, stderr io.Writer) (options, error) {
	var opts options
	flags := flag.NewFlagSet("ai-feed", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&opts.configPath, "config", defaultConfigPath(), "path of the config file")
	flags.BoolVar(&opts.dryRun, "dry-run", false, "print the report, do not send it or write to the database")
	flags.BoolVar(&opts.verbose, "verbose", false, "log each step")
	if err := flags.Parse(args); err != nil {
		return options{}, err
	}
	if flags.NArg() > 0 {
		err := fmt.Errorf("unexpected argument %q", flags.Arg(0))
		fmt.Fprintln(stderr, "ai-feed:", err)
		return options{}, err
	}
	return opts, nil
}

func defaultConfigPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "config.json"
	}
	return filepath.Join(dir, "ai-feed", "config.json")
}

// runFeeds does one run: fetch, rank, send and record.
func runFeeds(ctx context.Context, cfg Config, dryRun bool, stdout io.Writer, log *slog.Logger) error {
	// Check everything local first, so that a mistake does not cost an AI request.
	rankWithAI := cfg.Provider != providerNone
	var interests string
	var ranker Ranker
	var err error
	if rankWithAI {
		if interests, err = readInterests(cfg.InterestsFile); err != nil {
			return err
		}
		if ranker, err = newRanker(cfg); err != nil {
			return err
		}
	}
	var notifiers []Notifier
	if !dryRun {
		if notifiers, err = newNotifiers(cfg.Notify); err != nil {
			return err
		}
		if len(notifiers) == 0 {
			return errors.New("enable notify.email or notify.telegram, or use --dry-run")
		}
	}

	store, err := openRunStore(ctx, cfg.DBPath, dryRun)
	if err != nil {
		return err
	}
	var states map[string]FeedState
	if store != nil {
		defer store.Close()
		if !dryRun {
			if err := store.UpsertFeeds(ctx, cfg.Feeds); err != nil {
				return err
			}
		}
		if states, err = store.FeedStates(ctx); err != nil {
			return err
		}
	}

	var retryWaits []time.Duration
	if !dryRun { // The user watches a dry run and can start it again.
		retryWaits = fetchRetryWaits
	}
	results, err := fetchFeedsWithRetry(ctx, cfg.UserAgent, cfg.Feeds, states, retryWaits, log)
	if err != nil {
		return err
	}
	var fetched []Item
	newStates := make(map[string]FeedState)
	for _, result := range results {
		if result.Err != nil {
			continue
		}
		log.Debug("fetched a feed", "feed", result.Feed.Name, "articles", len(result.Items), "unchanged", result.NotModified)
		fetched = append(fetched, result.Items...)
		newStates[result.Feed.URL] = result.State
	}

	known := map[string]bool{}
	if store != nil {
		if known, err = store.KnownIDs(ctx, fetched); err != nil {
			return err
		}
	}
	now := time.Now()
	candidates := newItems(fetched, known, now.AddDate(0, 0, -cfg.MaxItemAgeDays))
	items := candidates[:min(len(candidates), cfg.MaxItemsPerRun)]
	log.Info("new articles", "count", len(candidates), "ranking", len(items))

	var ranked []RankedItem
	report := Report{Time: now, Ranked: rankWithAI}
	switch {
	case !rankWithAI:
		// The articles after top_n are not recorded, so a later run sends them.
		ranked = unrankedItems(items[:min(len(items), cfg.TopN)])
		report.Items = ranked
	case len(items) > 0:
		if ranked, err = rankItems(ctx, ranker, interests, items, cfg.BatchSize, log); err != nil {
			return err
		}
		report.Items = topItems(ranked, cfg.MinScore, cfg.TopN)
	}

	if dryRun {
		if len(report.Items) == 0 {
			fmt.Fprintln(stdout, "No article to send.")
		} else {
			fmt.Fprint(stdout, renderText(report))
		}
		return nil
	}
	if len(report.Items) > 0 {
		if err := send(ctx, notifiers, report, log); err != nil {
			return err
		}
	}

	// A feed with an article that was not ranked (over the limit, without a
	// score from the model, or past top_n without AI) keeps its old validators.
	// With the new ones, the server would answer 304 and the article would be
	// lost.
	isRanked := make(map[string]bool, len(ranked))
	for _, r := range ranked {
		isRanked[r.Item.ID] = true
	}
	for _, item := range candidates {
		if !isRanked[item.ID] {
			delete(newStates, item.FeedURL)
		}
	}
	records := make([]ArticleRecord, len(ranked))
	for i, r := range ranked {
		// report.Items is the head of ranked.
		records[i] = ArticleRecord{Item: r.Item, Score: r.Score, Reason: r.Reason, Model: r.Model, Sent: i < len(report.Items)}
	}
	return store.SaveRun(ctx, Run{Time: now, Articles: records, FeedStates: newStates, RetentionDays: cfg.RetentionDays})
}

// fetchFeedsWithRetry fetches all feeds again, after each of waits, as long as
// every feed fails. If one feed succeeds, the network is up, and the next run
// can get the others.
func fetchFeedsWithRetry(ctx context.Context, userAgent string, feeds []FeedConfig, states map[string]FeedState, waits []time.Duration, log *slog.Logger) ([]FetchResult, error) {
	for attempt := 0; ; attempt++ {
		results := fetchFeeds(ctx, &http.Client{}, userAgent, feeds, states)
		succeeded := false
		for _, result := range results {
			if result.Err != nil {
				log.Error("feed failed", "error", result.Err)
			} else {
				succeeded = true
			}
		}
		if succeeded {
			return results, nil
		}
		if attempt == len(waits) {
			return nil, errors.New("every feed failed")
		}
		log.Warn("every feed failed, trying again", "wait", waits[attempt])
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(waits[attempt]):
		}
	}
}

func readInterests(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read interests: %w", err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", fmt.Errorf("the interests file %s is empty", path)
	}
	return string(data), nil
}

// openRunStore returns nil for a dry run without a database, so that a dry run
// does not create one.
func openRunStore(ctx context.Context, path string, dryRun bool) (*Store, error) {
	if dryRun {
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
	}
	return openStore(ctx, path)
}

// newItems returns the items to rank, newest first: not known, not older than
// cutoff, and each ID only one time. An item without a date is never too old.
func newItems(items []Item, known map[string]bool, cutoff time.Time) []Item {
	seen := make(map[string]bool)
	var result []Item
	for _, item := range items {
		if known[item.ID] || seen[item.ID] || (!item.Published.IsZero() && item.Published.Before(cutoff)) {
			continue
		}
		seen[item.ID] = true
		result = append(result, item)
	}
	slices.SortStableFunc(result, func(a, b Item) int { return b.Published.Compare(a.Published) })
	return result
}

// send fails only if every notifier fails. After one success, the articles
// count as sent, so that the other channel does not repeat them each run.
func send(ctx context.Context, notifiers []Notifier, report Report, log *slog.Logger) error {
	var errs []error
	for _, n := range notifiers {
		if err := n.Send(ctx, report); err != nil {
			log.Error("send failed", "notifier", n.Name(), "error", err)
			errs = append(errs, err)
			continue
		}
		log.Info("sent the report", "notifier", n.Name(), "articles", len(report.Items))
	}
	if len(errs) == len(notifiers) {
		return fmt.Errorf("every notifier failed: %w", errors.Join(errs...))
	}
	return nil
}
