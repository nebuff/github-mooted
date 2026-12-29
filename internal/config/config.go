// Package config loads GitHub Watch settings from environment variables.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nebuff/mooted-go"
)

const (
	envBotToken    = "GITHUBWATCH_BOT_TOKEN"
	envAPIBase     = "MOOTED_API_BASE"
	envGitHubToken = "GITHUB_TOKEN"

	defaultDataDir         = "data"
	untokenedPollEvery     = 5 * time.Minute
	authenticatedPollEvery = time.Minute
)

// Config holds the runtime settings for GitHub Watch.
type Config struct {
	MootedToken   string
	MootedBaseURL string
	GitHubToken   string
	DataDir       string
	PollInterval  time.Duration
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
// is required. MOOTED_API_BASE defaults to the public Mooted API.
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
	pollEvery := untokenedPollEvery
	if githubToken != "" {
		pollEvery = authenticatedPollEvery
	}
	return Config{
		MootedToken:   token,
		MootedBaseURL: baseURL,
		GitHubToken:   githubToken,
		DataDir:       defaultDataDir,
		PollInterval:  pollEvery,
	}, nil
}
