package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const (
	providerAnthropic = "anthropic"
	providerOpenAI    = "openai"
	// providerNone sends the newest articles without ranking.
	providerNone = "none"
)

type Config struct {
	Feeds          []FeedConfig    `json:"feeds"`
	UserAgent      string          `json:"user_agent"`
	InterestsFile  string          `json:"interests_file"`
	Provider       string          `json:"provider"`
	Anthropic      AnthropicConfig `json:"anthropic"`
	OpenAI         OpenAIConfig    `json:"openai"`
	MaxItemsPerRun int             `json:"max_items_per_run"`
	BatchSize      int             `json:"batch_size"`
	MinScore       int             `json:"min_score"`
	TopN           int             `json:"top_n"`
	MaxItemAgeDays int             `json:"max_item_age_days"`
	RetentionDays  int             `json:"retention_days"`
	DBPath         string          `json:"db_path"`
	Notify         NotifyConfig    `json:"notify"`
}

type FeedConfig struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type AnthropicConfig struct {
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

type OpenAIConfig struct {
	BaseURL string `json:"base_url"`
	Model   string `json:"model"`
	// ReasoningEffort is empty for the model's default.
	ReasoningEffort string `json:"reasoning_effort"`
}

type NotifyConfig struct {
	Email    EmailConfig    `json:"email"`
	Telegram TelegramConfig `json:"telegram"`
}

type EmailConfig struct {
	Enabled  bool     `json:"enabled"`
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	Username string   `json:"username"`
	From     string   `json:"from"`
	To       []string `json:"to"`
}

type TelegramConfig struct {
	Enabled bool   `json:"enabled"`
	ChatID  string `json:"chat_id"`
}

func defaultConfig() Config {
	return Config{
		// Some feed servers reject clients that are not a browser.
		UserAgent:      "Mozilla/5.0 (X11; Linux x86_64; rv:162.0) Gecko/20100101 Firefox/162.0",
		InterestsFile:  filepath.Join(xdgBaseDir("XDG_CONFIG_HOME", "~/.config"), "ai-feed", "interests.md"),
		Provider:       providerAnthropic,
		Anthropic:      AnthropicConfig{Model: "claude-opus-5-5", Effort: "low"},
		OpenAI:         OpenAIConfig{BaseURL: "https://api.openai.com/v1"},
		MaxItemsPerRun: 200,
		BatchSize:      20,
		MinScore:       50,
		TopN:           20,
		MaxItemAgeDays: 7,
		RetentionDays:  180,
		DBPath:         filepath.Join(xdgBaseDir("XDG_STATE_HOME", "~/.local/state"), "ai-feed", "ai-feed.db"),
		Notify:         NotifyConfig{Email: EmailConfig{Port: 587}},
	}
}

func xdgBaseDir(variable, fallback string) string {
	dir := os.Getenv(variable)
	// The XDG specification says to ignore a relative path.
	if !filepath.IsAbs(dir) {
		return fallback
	}
	return dir
}

// loadConfig reads the config file over the defaults, so an explicit zero
// (for example "min_score": 0) is not replaced by a default.
func loadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}

	cfg := defaultConfig()
	dec := json.NewDecoder(bytes.NewReader(data))
	// A misspelled key must fail, not silently keep the default.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return Config{}, fmt.Errorf("parse config %s: unexpected data after the JSON object", path)
	}

	for _, p := range []*string{&cfg.InterestsFile, &cfg.DBPath} {
		if *p, err = expandHome(*p); err != nil {
			return Config{}, err
		}
	}
	if err := cfg.validate(); err != nil {
		return Config{}, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return cfg, nil
}

func expandHome(path string) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("expand %s: %w", path, err)
	}
	return filepath.Join(home, strings.TrimPrefix(path, "~")), nil
}

// validate reports all problems at once, so the user can fix them in one pass.
func (c Config) validate() error {
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}

	if len(c.Feeds) == 0 {
		fail("feeds: add at least one feed")
	}
	seen := make(map[string]bool)
	for i, f := range c.Feeds {
		if f.Name == "" {
			fail("feeds[%d].name is empty", i)
		}
		if !isHTTPURL(f.URL) {
			fail("feeds[%d].url %q is not an http or https URL", i, f.URL)
		}
		if seen[f.URL] {
			fail("feeds[%d].url %q is listed twice", i, f.URL)
		}
		seen[f.URL] = true
	}

	if c.UserAgent == "" {
		fail("user_agent is empty")
	}
	if c.InterestsFile == "" {
		fail("interests_file is empty")
	}
	if c.DBPath == "" {
		fail("db_path is empty")
	}

	switch c.Provider {
	case providerAnthropic:
		if c.Anthropic.Model == "" {
			fail("anthropic.model is empty")
		}
	case providerOpenAI:
		if !isHTTPURL(c.OpenAI.BaseURL) {
			fail("openai.base_url %q is not an http or https URL", c.OpenAI.BaseURL)
		}
		if c.OpenAI.Model == "" {
			fail("openai.model is empty")
		}
	case providerNone:
	default:
		fail("provider %q is not %q, %q or %q", c.Provider, providerAnthropic, providerOpenAI, providerNone)
	}

	for _, v := range []struct {
		key   string
		value int
	}{
		{"max_items_per_run", c.MaxItemsPerRun},
		{"batch_size", c.BatchSize},
		{"top_n", c.TopN},
		{"max_item_age_days", c.MaxItemAgeDays},
		{"retention_days", c.RetentionDays},
	} {
		if v.value <= 0 {
			fail("%s must be more than 0", v.key)
		}
	}
	if c.MinScore < 0 || c.MinScore > 100 {
		fail("min_score must be from 0 to 100")
	}
	// A pruned article that is still young enough to pass the age filter
	// would be ranked and sent a second time.
	if c.RetentionDays < c.MaxItemAgeDays {
		fail("retention_days must not be less than max_item_age_days")
	}

	if e := c.Notify.Email; e.Enabled {
		if e.Host == "" || e.From == "" || len(e.To) == 0 {
			fail("notify.email needs host, from and to")
		}
		if e.Port < 1 || e.Port > 65535 {
			fail("notify.email.port %d is not a port number", e.Port)
		}
	}
	if t := c.Notify.Telegram; t.Enabled && t.ChatID == "" {
		fail("notify.telegram needs chat_id")
	}

	return errors.Join(errs...)
}

func isHTTPURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
