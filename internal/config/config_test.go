package config

import (
	"os"
	"path/filepath"
	"strings"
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

func setGitHubAppEnv(t *testing.T, clientID, appID, keyInline, keyPath string) {
	t.Helper()
	t.Setenv("GITHUB_APP_CLIENT_ID", clientID)
	t.Setenv("GITHUB_APP_ID", appID)
	t.Setenv("GITHUB_APP_PRIVATE_KEY", keyInline)
	t.Setenv("GITHUB_APP_PRIVATE_KEY_PATH", keyPath)
}

func TestFromEnv(t *testing.T) {
	t.Setenv("GITHUBWATCH_BOT_TOKEN", "bot-token")
	t.Setenv("MOOTED_API_BASE", "")
	t.Setenv("GITHUB_TOKEN", "")
	setGitHubAppEnv(t, "", "", "", "")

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
	if cfg.GitHubApp != nil {
		t.Errorf("GitHubApp = %+v, want nil", cfg.GitHubApp)
	}
	if cfg.HasGitHubAuth() {
		t.Error("HasGitHubAuth = true, want false")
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
	setGitHubAppEnv(t, "", "", "", "")
	if _, err := FromEnv(); err == nil {
		t.Fatal("FromEnv succeeded without GITHUBWATCH_BOT_TOKEN")
	}
}

func TestFromEnvGitHubAppInlineKey(t *testing.T) {
	t.Setenv("GITHUBWATCH_BOT_TOKEN", "bot-token")
	t.Setenv("MOOTED_API_BASE", "")
	t.Setenv("GITHUB_TOKEN", "")
	setGitHubAppEnv(t, "Iv1.test", "", `-----BEGIN RSA PRIVATE KEY-----\nkey\n-----END RSA PRIVATE KEY-----`, "")

	cfg, err := FromEnv()
	if err != nil {
		t.Fatalf("FromEnv: %v", err)
	}
	if cfg.GitHubApp == nil {
		t.Fatal("GitHubApp = nil, want credentials")
	}
	if cfg.GitHubApp.ClientID != "Iv1.test" || cfg.GitHubApp.AppID != 0 {
		t.Errorf("GitHubApp issuer fields = client %q app %d", cfg.GitHubApp.ClientID, cfg.GitHubApp.AppID)
	}
	wantKey := "-----BEGIN RSA PRIVATE KEY-----\nkey\n-----END RSA PRIVATE KEY-----"
	if string(cfg.GitHubApp.PrivateKeyPEM) != wantKey {
		t.Errorf("PrivateKeyPEM = %q, want %q", cfg.GitHubApp.PrivateKeyPEM, wantKey)
	}
	if !cfg.HasGitHubAuth() {
		t.Error("HasGitHubAuth = false, want true")
	}
	if cfg.PollInterval != time.Minute {
		t.Errorf("PollInterval = %s, want 1m with GitHub App", cfg.PollInterval)
	}
}

func TestFromEnvGitHubAppKeyFile(t *testing.T) {
	t.Setenv("GITHUBWATCH_BOT_TOKEN", "bot-token")
	t.Setenv("MOOTED_API_BASE", "")
	t.Setenv("GITHUB_TOKEN", "")
	keyPEM := "-----BEGIN PRIVATE KEY-----\nkey\n-----END PRIVATE KEY-----\n"
	keyPath := filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(keyPath, []byte(keyPEM), 0o600); err != nil {
		t.Fatal(err)
	}
	setGitHubAppEnv(t, "", "12345", "", keyPath)

	cfg, err := FromEnv()
	if err != nil {
		t.Fatalf("FromEnv: %v", err)
	}
	if cfg.GitHubApp == nil {
		t.Fatal("GitHubApp = nil, want credentials")
	}
	if cfg.GitHubApp.ClientID != "" || cfg.GitHubApp.AppID != 12345 {
		t.Errorf("GitHubApp issuer fields = client %q app %d", cfg.GitHubApp.ClientID, cfg.GitHubApp.AppID)
	}
	if string(cfg.GitHubApp.PrivateKeyPEM) != keyPEM {
		t.Errorf("PrivateKeyPEM = %q, want file contents", cfg.GitHubApp.PrivateKeyPEM)
	}
	if cfg.PollInterval != time.Minute {
		t.Errorf("PollInterval = %s, want 1m with GitHub App", cfg.PollInterval)
	}
}

func TestFromEnvGitHubAppRejectsIncompleteConfig(t *testing.T) {
	t.Setenv("GITHUBWATCH_BOT_TOKEN", "bot-token")
	t.Setenv("MOOTED_API_BASE", "")
	t.Setenv("GITHUB_TOKEN", "")
	keyPath := filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(keyPath, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		clientID  string
		appID     string
		keyInline string
		keyPath   string
	}{
		{"missing key", "Iv1.test", "", "", ""},
		{"missing app id", "", "", "key", ""},
		{"bad app id", "", "not-a-number", "key", ""},
		{"negative app id", "", "-1", "key", ""},
		{"key path and inline both set", "Iv1.test", "", "key", keyPath},
		{"missing key file", "Iv1.test", "", "", filepath.Join(t.TempDir(), "missing.pem")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setGitHubAppEnv(t, tc.clientID, tc.appID, tc.keyInline, tc.keyPath)
			if _, err := FromEnv(); err == nil {
				t.Fatal("FromEnv succeeded, want error")
			} else if !strings.Contains(err.Error(), "GITHUB_APP") {
				t.Errorf("error = %q, want it to name the GitHub App setting", err)
			}
		})
	}
}
