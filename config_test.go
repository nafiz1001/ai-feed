package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const minimalFeeds = `"feeds": [{"name": "A", "url": "https://example.org/feed"}]`

func TestLoadConfigAppliesDefaultsAndExpandsHome(t *testing.T) {
	t.Setenv("HOME", "/home/tester")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	cfg, err := loadConfig(writeConfig(t, `{`+minimalFeeds+`, "min_score": 0}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Provider != providerAnthropic || cfg.TopN != 20 {
		t.Errorf("defaults not applied: provider %q, top_n %d", cfg.Provider, cfg.TopN)
	}
	if !strings.HasPrefix(cfg.UserAgent, "Mozilla/5.0 ") || !strings.Contains(cfg.UserAgent, " Firefox/") {
		t.Errorf("user_agent = %q, want a Firefox value", cfg.UserAgent)
	}
	if cfg.MinScore != 0 {
		t.Errorf("explicit min_score 0 was replaced by %d", cfg.MinScore)
	}
	if want := "/home/tester/.config/ai-feed/interests.md"; cfg.InterestsFile != want {
		t.Errorf("interests_file = %q, want %q", cfg.InterestsFile, want)
	}
	if want := "/home/tester/.local/state/ai-feed/ai-feed.db"; cfg.DBPath != want {
		t.Errorf("db_path = %q, want %q", cfg.DBPath, want)
	}
}

func TestLoadConfigInterestsFile(t *testing.T) {
	tests := []struct {
		name, configHome, content, want string
	}{
		{"absolute config home", "/srv/config", `{` + minimalFeeds + `}`, "/srv/config/ai-feed/interests.md"},
		{"relative config home", "config", `{` + minimalFeeds + `}`, "/home/tester/.config/ai-feed/interests.md"},
		{"explicit interests_file", "/srv/config", `{` + minimalFeeds + `, "interests_file": "~/my.md"}`, "/home/tester/my.md"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", "/home/tester")
			t.Setenv("XDG_CONFIG_HOME", tt.configHome)
			cfg, err := loadConfig(writeConfig(t, tt.content))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.InterestsFile != tt.want {
				t.Errorf("interests_file = %q, want %q", cfg.InterestsFile, tt.want)
			}
		})
	}
}

func TestLoadConfigDBPath(t *testing.T) {
	tests := []struct {
		name, stateHome, content, want string
	}{
		{"absolute state home", "/srv/state", `{` + minimalFeeds + `}`, "/srv/state/ai-feed/ai-feed.db"},
		{"relative state home", "state", `{` + minimalFeeds + `}`, "/home/tester/.local/state/ai-feed/ai-feed.db"},
		{"explicit db_path", "/srv/state", `{` + minimalFeeds + `, "db_path": "~/my.db"}`, "/home/tester/my.db"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", "/home/tester")
			t.Setenv("XDG_STATE_HOME", tt.stateHome)
			cfg, err := loadConfig(writeConfig(t, tt.content))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.DBPath != tt.want {
				t.Errorf("db_path = %q, want %q", cfg.DBPath, tt.want)
			}
		})
	}
}

func TestLoadConfigRejects(t *testing.T) {
	tests := []struct {
		name, content, wantErr string
	}{
		{"no feeds", `{}`, "at least one feed"},
		{"unknown key", `{` + minimalFeeds + `, "topn": 3}`, "unknown field"},
		{"trailing data", `{` + minimalFeeds + `} {}`, "unexpected data"},
		{"bad feed URL", `{"feeds": [{"name": "A", "url": "file:///etc/passwd"}]}`, "not an http"},
		{"duplicate feed", `{"feeds": [{"name": "A", "url": "https://e.org"}, {"name": "B", "url": "https://e.org"}]}`, "listed twice"},
		{"empty user agent", `{` + minimalFeeds + `, "user_agent": ""}`, "user_agent"},
		{"unknown provider", `{` + minimalFeeds + `, "provider": "x"}`, "provider"},
		{"openai without model", `{` + minimalFeeds + `, "provider": "openai"}`, "openai.model"},
		{"score range", `{` + minimalFeeds + `, "min_score": 101}`, "min_score"},
		{"zero batch", `{` + minimalFeeds + `, "batch_size": 0}`, "batch_size"},
		{"short retention", `{` + minimalFeeds + `, "retention_days": 1}`, "retention_days"},
		{"email without host", `{` + minimalFeeds + `, "notify": {"email": {"enabled": true}}}`, "host, from and to"},
		{"telegram without chat", `{` + minimalFeeds + `, "notify": {"telegram": {"enabled": true}}}`, "chat_id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(writeConfig(t, tt.content))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestExampleConfigIsValid(t *testing.T) {
	if _, err := loadConfig("contrib/config.example.json"); err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfigAcceptsProviderNone(t *testing.T) {
	cfg, err := loadConfig(writeConfig(t, `{`+minimalFeeds+`, "provider": "none"}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Provider != providerNone {
		t.Errorf("provider = %q, want %q", cfg.Provider, providerNone)
	}
}
