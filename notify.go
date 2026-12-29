package main

import (
	"context"
	"fmt"
	"html"
	"os"
	"strings"
	"time"
)

// Notifier sends a report through one channel.
type Notifier interface {
	Name() string
	Send(ctx context.Context, report Report) error
}

// Report is the list of articles that one run sends.
type Report struct {
	Time  time.Time
	Items []RankedItem // best first
}

func (r Report) Title() string {
	noun := "articles"
	if len(r.Items) == 1 {
		noun = "article"
	}
	return fmt.Sprintf("ai-feed: %d %s (%s)", len(r.Items), noun, r.Time.Format(time.DateOnly))
}

// newNotifiers returns the enabled notifiers. Secrets come from the environment.
func newNotifiers(cfg NotifyConfig) ([]Notifier, error) {
	var notifiers []Notifier
	if cfg.Email.Enabled {
		password := os.Getenv("SMTP_PASSWORD")
		if cfg.Email.Username != "" && password == "" {
			return nil, fmt.Errorf("email: SMTP_PASSWORD is not set")
		}
		email, err := newEmailNotifier(cfg.Email, password)
		if err != nil {
			return nil, err
		}
		notifiers = append(notifiers, email)
	}
	if cfg.Telegram.Enabled {
		token := os.Getenv("TELEGRAM_BOT_TOKEN")
		if token == "" {
			return nil, fmt.Errorf("telegram: TELEGRAM_BOT_TOKEN is not set")
		}
		notifiers = append(notifiers, newTelegramNotifier(cfg.Telegram, token))
	}
	return notifiers, nil
}

func renderText(report Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", report.Title())
	for i, r := range report.Items {
		fmt.Fprintf(&b, "\n%d. [%d] %s\n   %s\n", i+1, r.Score, r.Item.Title, r.Item.FeedName)
		if r.Reason != "" {
			fmt.Fprintf(&b, "   %s\n", r.Reason)
		}
		if r.Item.Link != "" {
			fmt.Fprintf(&b, "   %s\n", r.Item.Link)
		}
	}
	return b.String()
}

// renderHTML escapes every value: titles come from feeds and reasons from a model.
func renderHTML(report Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<!DOCTYPE html>\n<html><body>\n<h2>%s</h2>\n<ol>\n", html.EscapeString(report.Title()))
	for _, r := range report.Items {
		title := html.EscapeString(r.Item.Title)
		if r.Item.Link != "" {
			title = fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(r.Item.Link), title)
		}
		fmt.Fprintf(&b, "<li><p><b>%s</b><br>\n<small>%s · score %d</small><br>\n%s</p></li>\n",
			title, html.EscapeString(r.Item.FeedName), r.Score, html.EscapeString(r.Reason))
	}
	b.WriteString("</ol>\n</body></html>\n")
	return b.String()
}
