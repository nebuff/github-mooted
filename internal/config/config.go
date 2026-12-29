// Package config loads GitHub Watch settings from environment variables.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nebuff/mooted-go"
)

const (
	envBotToken                = "GITHUBWATCH_BOT_TOKEN"
	envAPIBase                 = "MOOTED_API_BASE"
	envGitHubToken             = "GITHUB_TOKEN"
	envGitHubAppClientID       = "GITHUB_APP_CLIENT_ID"
	envGitHubAppID             = "GITHUB_APP_ID"
	envGitHubAppPrivateKey     = "GITHUB_APP_PRIVATE_KEY"
	envGitHubAppPrivateKeyPath = "GITHUB_APP_PRIVATE_KEY_PATH"

	defaultDataDir         = "data"
	untokenedPollEvery     = 5 * time.Minute
	authenticatedPollEvery = time.Minute
)

// Config holds the runtime settings for GitHub Watch.
type Config struct {
	MootedToken   string
	MootedBaseURL string
	GitHubToken   string
	GitHubApp     *GitHubApp
	DataDir       string
	PollInterval  time.Duration
}

// GitHubApp holds server-side GitHub App credentials.
type GitHubApp struct {
	// ClientID is the app client ID. It is preferred as the JWT issuer.
	ClientID string
	// AppID is the numeric app ID, used as the JWT issuer when ClientID is empty.
	AppID int64
	// PrivateKeyPEM is the app's RSA private key in PEM format.
	PrivateKeyPEM []byte
}

// HasGitHubAuth reports whether authenticated GitHub requests are configured.
func (c Config) HasGitHubAuth() bool {
	return c.GitHubApp != nil || c.GitHubToken != ""
}

// LoadEnvFile loads KEY=VALUE lines from path into the process environment.
// Existing environment variables are kept. A missing file is not an error.
func LoadEnvFile(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("config: open %s: %w", path, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 {
			first, last := value[0], value[len(value)-1]
			if (first == '"' && last == '"') || (first == '\'' && last == '\'') {
				value = value[1 : len(value)-1]
			}
		}
		if _, exists := os.LookupEnv(key); exists {
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("config: set %s: %w", key, err)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("config: read %s: %w", path, err)
	}
	return nil
}

// FromEnv reads Config from the process environment. GITHUBWATCH_BOT_TOKEN
// is required. MOOTED_API_BASE defaults to the public Mooted API. GitHub App
// credentials are preferred over GITHUB_TOKEN when both are set.
func FromEnv() (Config, error) {
	token := strings.TrimSpace(os.Getenv(envBotToken))
	if token == "" {
		return Config{}, fmt.Errorf("%s is required", envBotToken)
	}
	baseURL := strings.TrimSpace(os.Getenv(envAPIBase))
	if baseURL == "" {
		baseURL = mooted.DefaultBaseURL
	}
	githubToken := strings.TrimSpace(os.Getenv(envGitHubToken))
	githubApp, err := githubAppFromEnv()
	if err != nil {
		return Config{}, err
	}
	pollEvery := untokenedPollEvery
	if githubToken != "" || githubApp != nil {
		pollEvery = authenticatedPollEvery
	}
	return Config{
		MootedToken:   token,
		MootedBaseURL: baseURL,
		GitHubToken:   githubToken,
		GitHubApp:     githubApp,
		DataDir:       defaultDataDir,
		PollInterval:  pollEvery,
	}, nil
}

func githubAppFromEnv() (*GitHubApp, error) {
	clientID := strings.TrimSpace(os.Getenv(envGitHubAppClientID))
	appIDText := strings.TrimSpace(os.Getenv(envGitHubAppID))
	keyPath := strings.TrimSpace(os.Getenv(envGitHubAppPrivateKeyPath))
	keyInline := strings.TrimSpace(os.Getenv(envGitHubAppPrivateKey))
	if clientID == "" && appIDText == "" && keyPath == "" && keyInline == "" {
		return nil, nil
	}

	var appID int64
	if appIDText != "" {
		n, err := strconv.ParseInt(appIDText, 10, 64)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("%s must be a positive integer", envGitHubAppID)
		}
		appID = n
	}
	if clientID == "" && appID == 0 {
		return nil, fmt.Errorf("%s or %s is required for GitHub App auth", envGitHubAppClientID, envGitHubAppID)
	}
	if keyPath != "" && keyInline != "" {
		return nil, fmt.Errorf("set only one of %s and %s", envGitHubAppPrivateKeyPath, envGitHubAppPrivateKey)
	}

	var keyPEM []byte
	switch {
	case keyPath != "":
		data, err := os.ReadFile(keyPath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", envGitHubAppPrivateKeyPath, err)
		}
		keyPEM = data
	case keyInline != "":
		keyPEM = []byte(strings.ReplaceAll(keyInline, `\n`, "\n"))
	default:
		return nil, fmt.Errorf("%s or %s is required for GitHub App auth", envGitHubAppPrivateKeyPath, envGitHubAppPrivateKey)
	}

	return &GitHubApp{
		ClientID:      clientID,
		AppID:         appID,
		PrivateKeyPEM: keyPEM,
	}, nil
}
