package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nebuff/mooted-go"
)

func unsetEnvForTest(t *testing.T, key string) {
	t.Helper()
	old, ok := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("unset %s: %v", key, err)
	}
	t.Cleanup(func() {
		if ok {
			_ = os.Setenv(key, old)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func TestLoadEnvFile(t *testing.T) {
	for _, key := range []string{"GHW_TEST_PLAIN", "GHW_TEST_QUOTED", "GHW_TEST_EXPORTED", "GHW_TEST_EMPTY"} {
		unsetEnvForTest(t, key)
	}
	t.Setenv("GHW_TEST_KEEP", "outer")

	path := filepath.Join(t.TempDir(), ".env")
	content := "# comment\n" +
		"GHW_TEST_KEEP=inner\n" +
		"GHW_TEST_PLAIN=one\n" +
		"GHW_TEST_QUOTED = \"two words\"\n" +
		"export GHW_TEST_EXPORTED='three'\n" +
		"GHW_TEST_EMPTY=\n" +
		"NOT A SETTING\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LoadEnvFile(path); err != nil {
		t.Fatalf("LoadEnvFile: %v", err)
	}
	if got := os.Getenv("GHW_TEST_KEEP"); got != "outer" {
		t.Errorf("existing environment variable changed to %q", got)
	}
	if got := os.Getenv("GHW_TEST_PLAIN"); got != "one" {
		t.Errorf("GHW_TEST_PLAIN = %q", got)
	}
	if got := os.Getenv("GHW_TEST_QUOTED"); got != "two words" {
		t.Errorf("GHW_TEST_QUOTED = %q", got)
	}
	if got := os.Getenv("GHW_TEST_EXPORTED"); got != "three" {
		t.Errorf("GHW_TEST_EXPORTED = %q", got)
	}
	if got, ok := os.LookupEnv("GHW_TEST_EMPTY"); !ok || got != "" {
		t.Errorf("GHW_TEST_EMPTY = %q (set=%v), want empty set value", got, ok)
	}
}

func TestLoadEnvFileMissing(t *testing.T) {
	if err := LoadEnvFile(filepath.Join(t.TempDir(), "missing.env")); err != nil {
		t.Fatalf("missing .env returned error: %v", err)
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv("GITHUBWATCH_BOT_TOKEN", "bot-token")
	t.Setenv("MOOTED_API_BASE", "")
	t.Setenv("GITHUB_TOKEN", "")

	cfg, err := FromEnv()
	if err != nil {
		t.Fatalf("FromEnv: %v", err)
	}
	if cfg.MootedToken != "bot-token" {
		t.Errorf("MootedToken = %q", cfg.MootedToken)
	}
	if cfg.MootedBaseURL != mooted.DefaultBaseURL {
		t.Errorf("MootedBaseURL = %q, want default", cfg.MootedBaseURL)
	}
	if cfg.GitHubToken != "" {
		t.Errorf("GitHubToken = %q, want empty", cfg.GitHubToken)
	}
	if cfg.DataDir != "data" {
		t.Errorf("DataDir = %q, want data", cfg.DataDir)
	}
	if cfg.PollInterval != 5*time.Minute {
		t.Errorf("PollInterval = %s, want 5m without token", cfg.PollInterval)
	}

	t.Setenv("MOOTED_API_BASE", "https://mooted.example/api/v1")
	t.Setenv("GITHUB_TOKEN", "ghp_test")
	cfg, err = FromEnv()
	if err != nil {
		t.Fatalf("FromEnv with GitHub token: %v", err)
	}
	if cfg.MootedBaseURL != "https://mooted.example/api/v1" {
		t.Errorf("MootedBaseURL = %q", cfg.MootedBaseURL)
	}
	if cfg.GitHubToken != "ghp_test" {
		t.Errorf("GitHubToken = %q", cfg.GitHubToken)
	}
	if cfg.PollInterval != time.Minute {
		t.Errorf("PollInterval = %s, want 1m with token", cfg.PollInterval)
	}
}

func TestFromEnvRequiresBotToken(t *testing.T) {
	t.Setenv("GITHUBWATCH_BOT_TOKEN", "")
	if _, err := FromEnv(); err == nil {
		t.Fatal("FromEnv succeeded without GITHUBWATCH_BOT_TOKEN")
	}
}
