package main

import (
	"html"
	"strings"
	"testing"
)

func TestUnrankedReportHasNoticeAndNoScore(t *testing.T) {
	report := testReport(unrankedItems([]Item{
		{FeedName: "Feed", Title: "With link", Link: "https://example.org/a"},
		{FeedName: "Feed", Title: "Without link"},
	})...)
	report.Ranked = false

	outputs := map[string]string{
		"text": renderText(report),
		"html": renderHTML(report),
	}
	telegram := telegramMessages(report)
	outputs["telegram"] = strings.Join(telegram, "\n")
	for name, out := range outputs {
		notice := unrankedNotice
		if name != "text" {
			notice = html.EscapeString(unrankedNotice)
		}
		if strings.Count(out, notice) != 1 {
			t.Errorf("%s: want the notice one time:\n%s", name, out)
		}
		if strings.Contains(out, "score") || strings.Contains(out, "[0]") {
			t.Errorf("%s: has a score:\n%s", name, out)
		}
		if !strings.Contains(out, "With link") || !strings.Contains(out, "Without link") {
			t.Errorf("%s: an article is missing:\n%s", name, out)
		}
	}
	if !strings.Contains(telegram[0], html.EscapeString(unrankedNotice)) {
		t.Errorf("the first Telegram message has no notice: %s", telegram[0])
	}
}
