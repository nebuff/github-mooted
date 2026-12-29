// Package github reads repository events from the GitHub REST API.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultBaseURL is the public GitHub REST API base URL.
	DefaultBaseURL = "https://api.github.com"
	// DefaultUserAgent is sent when no User-Agent is configured.
	DefaultUserAgent = "github-watch/1.0"
	// PerPage is the number of events requested from each page.
	PerPage = 100

	maxResponseBytes  = 4 << 20
	maxErrorBodyBytes = 64 << 10
)

// Options configures a GitHub API client.
type Options struct {
	// BaseURL overrides the GitHub API base URL. Tests use this for httptest.
	BaseURL string
	// Token is an optional GitHub token. It is sent as a Bearer token.
	Token string
	// App enables GitHub App authentication. When set, Token is ignored for
	// API requests and installation tokens are used instead.
	App *AppAuth
	// UserAgent is sent on every request. GitHub requires a non-empty value.
	UserAgent string
	// HTTPClient overrides the HTTP client.
	HTTPClient *http.Client
	// MinRequestInterval spaces requests so the hourly budget is not exceeded.
	// RecommendedRequestSpacing returns a safe value.
	MinRequestInterval time.Duration
	// Now overrides the clock. It is used by tests.
	Now func() time.Time
}

// Client calls the GitHub REST API. It is safe for concurrent use.
type Client struct {
	baseURL    string
	token      string
	app        *AppAuth
	userAgent  string
	httpClient *http.Client
	minGap     time.Duration
	now        func() time.Time

	mu            sync.Mutex
	nextRequest   time.Time
	cooldownUntil time.Time
}

// Page is one page of repository events.
type Page struct {
	Events      []Event
	ETag        string
	NotModified bool
}

// RateLimitError is returned for HTTP 403 and 429 responses. RateLimited is
// false for a plain 403 such as a private or missing repository.
type RateLimitError struct {
	StatusCode   int
	Message      string
	RateLimited  bool
	RetryAfter   time.Duration
	ResetAt      time.Time
	Remaining    int
	HasRemaining bool
}

// Error returns a short description of the response.
func (e *RateLimitError) Error() string {
	if e == nil {
		return "github: <nil RateLimitError>"
	}
	if e.Message != "" {
		return fmt.Sprintf("github: HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("github: HTTP %d", e.StatusCode)
}

// HTTPError is returned for GitHub responses other than 2xx, 304, 403 and 429.
type HTTPError struct {
	StatusCode int
	Message    string
}

// Error returns a short description of the response.
func (e *HTTPError) Error() string {
	if e == nil {
		return "github: <nil HTTPError>"
	}
	if e.Message != "" {
		return fmt.Sprintf("github: HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("github: HTTP %d", e.StatusCode)
}

// RecommendedRequestSpacing returns a request spacing that keeps the client
// under GitHub's hourly limit with a small safety margin.
func RecommendedRequestSpacing(authenticated bool) time.Duration {
	if authenticated {
		return time.Hour / 4500
	}
	return time.Hour / 55
}

// NewClient creates a GitHub API client.
func NewClient(opts Options) *Client {
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	userAgent := strings.TrimSpace(opts.UserAgent)
	if userAgent == "" {
		userAgent = DefaultUserAgent
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	minGap := opts.MinRequestInterval
	if minGap < 0 {
		minGap = 0
	}
	return &Client{
		baseURL:    baseURL,
		token:      strings.TrimSpace(opts.Token),
		app:        opts.App,
		userAgent:  userAgent,
		httpClient: httpClient,
		minGap:     minGap,
		now:        now,
	}
}

// CheckRepo checks that the configured GitHub App is installed on repo. It is
// a no-op when GitHub App auth is not configured.
func (c *Client) CheckRepo(ctx context.Context, repo string) error {
	if c.app == nil {
		return nil
	}
	_, err := c.app.installationForRepo(ctx, c, strings.TrimSpace(repo))
	return err
}

// AppInstallURL returns the public install page for the configured GitHub App.
// It returns an empty URL when GitHub App auth is not configured.
func (c *Client) AppInstallURL(ctx context.Context) (string, error) {
	if c.app == nil {
		return "", nil
	}
	return c.app.installURL(ctx, c)
}

// FetchEvents reads one page of repository events, newest first. Page 1 sends
// etag as If-None-Match and may return Page.NotModified. Other pages do not
// send If-None-Match.
func (c *Client) FetchEvents(ctx context.Context, repo, etag string, page int) (*Page, error) {
	parts := strings.Split(strings.TrimSpace(repo), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return nil, fmt.Errorf("github: invalid repository %q", repo)
	}
	if page < 1 {
		page = 1
	}
	authToken := c.token
	if c.app != nil {
		token, err := c.app.tokenForRepo(ctx, c, strings.TrimSpace(repo))
		if err != nil {
			return nil, err
		}
		authToken = token
	}
	if err := c.waitForSlot(ctx); err != nil {
		return nil, err
	}

	endpoint := c.baseURL + "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]) + "/events"
	query := url.Values{}
	query.Set("per_page", strconv.Itoa(PerPage))
	if page > 1 {
		query.Set("page", strconv.Itoa(page))
	}
	endpoint += "?" + query.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("github: build request: %w", err)
	}
	c.setRequestHeaders(req, authToken)
	if page == 1 && etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("github: fetch %s: %w", repo, err)
	}
	defer resp.Body.Close()

	now := c.now()
	info := c.observeRateLimit(resp.Header, now)

	switch {
	case resp.StatusCode == http.StatusNotModified:
		_, _ = io.Copy(io.Discard, resp.Body)
		c.cooldownIfExhausted(now, info)
		return &Page{NotModified: true, ETag: resp.Header.Get("ETag")}, nil

	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		body, err := readLimited(resp.Body, maxResponseBytes)
		if err != nil {
			return nil, fmt.Errorf("github: read events for %s: %w", repo, err)
		}
		var events []Event
		if len(bytes.TrimSpace(body)) > 0 {
			if err := json.Unmarshal(body, &events); err != nil {
				return nil, fmt.Errorf("github: decode events for %s: %w", repo, err)
			}
		}
		c.cooldownIfExhausted(now, info)
		return &Page{Events: events, ETag: resp.Header.Get("ETag")}, nil

	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		return nil, c.rateLimitError(resp, now, info)

	default:
		body, _ := readLimited(resp.Body, maxErrorBodyBytes)
		return nil, &HTTPError{
			StatusCode: resp.StatusCode,
			Message:    githubErrorMessage(body, resp.StatusCode),
		}
	}
}

func (c *Client) setRequestHeaders(req *http.Request, authToken string) {
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}
}

func (c *Client) apiRequest(ctx context.Context, method, endpoint, authToken string, body []byte, out any) error {
	if err := c.waitForSlot(ctx); err != nil {
		return err
	}
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return fmt.Errorf("github: build request: %w", err)
	}
	c.setRequestHeaders(req, authToken)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("github: request failed: %w", err)
	}
	defer resp.Body.Close()

	now := c.now()
	info := c.observeRateLimit(resp.Header, now)
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		data, err := readLimited(resp.Body, maxResponseBytes)
		if err != nil {
			return fmt.Errorf("github: read response: %w", err)
		}
		c.cooldownIfExhausted(now, info)
		if out != nil && len(bytes.TrimSpace(data)) > 0 {
			if err := json.Unmarshal(data, out); err != nil {
				return fmt.Errorf("github: decode response: %w", err)
			}
		}
		return nil
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		return c.rateLimitError(resp, now, info)
	default:
		data, _ := readLimited(resp.Body, maxErrorBodyBytes)
		return &HTTPError{
			StatusCode: resp.StatusCode,
			Message:    githubErrorMessage(data, resp.StatusCode),
		}
	}
}

func (c *Client) rateLimitError(resp *http.Response, now time.Time, info rateHeaderInfo) *RateLimitError {
	body, _ := readLimited(resp.Body, maxErrorBodyBytes)
	message := githubErrorMessage(body, resp.StatusCode)
	retryAfter, hasRetryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
	rateErr := &RateLimitError{
		StatusCode:   resp.StatusCode,
		Message:      message,
		RetryAfter:   retryAfter,
		ResetAt:      info.reset,
		Remaining:    info.remaining,
		HasRemaining: info.hasRemaining,
	}
	rateErr.RateLimited = resp.StatusCode == http.StatusTooManyRequests ||
		hasRetryAfter ||
		(info.hasRemaining && info.remaining == 0) ||
		strings.Contains(strings.ToLower(message), "rate limit")
	if rateErr.RateLimited {
		c.extendCooldown(now, rateErr)
	}
	return rateErr
}

type rateHeaderInfo struct {
	remaining    int
	hasRemaining bool
	reset        time.Time
}

func (c *Client) observeRateLimit(header http.Header, now time.Time) rateHeaderInfo {
	info := rateHeaderInfo{}
	if value := strings.TrimSpace(header.Get("X-RateLimit-Remaining")); value != "" {
		if n, err := strconv.Atoi(value); err == nil && n >= 0 {
			info.remaining = n
			info.hasRemaining = true
		}
	}
	if value := strings.TrimSpace(header.Get("X-RateLimit-Reset")); value != "" {
		if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
			info.reset = time.Unix(seconds, 0).UTC()
		}
	}
	return info
}

func (c *Client) cooldownIfExhausted(now time.Time, info rateHeaderInfo) {
	if info.hasRemaining && info.remaining == 0 && info.reset.After(now) {
		c.setCooldown(info.reset.Add(time.Second))
	}
}

func (c *Client) setCooldown(until time.Time) {
	c.mu.Lock()
	if until.After(c.cooldownUntil) {
		c.cooldownUntil = until
	}
	c.mu.Unlock()
}

func (c *Client) extendCooldown(now time.Time, rateErr *RateLimitError) {
	switch {
	case rateErr.RetryAfter > 0:
		c.setCooldown(now.Add(rateErr.RetryAfter))
	case rateErr.HasRemaining && rateErr.Remaining == 0 && rateErr.ResetAt.After(now):
		c.setCooldown(rateErr.ResetAt.Add(time.Second))
	default:
		c.setCooldown(now.Add(time.Minute))
	}
}

func (c *Client) waitForSlot(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	now := c.now()
	start := now
	if c.nextRequest.After(start) {
		start = c.nextRequest
	}
	if c.cooldownUntil.After(start) {
		start = c.cooldownUntil
	}
	c.nextRequest = start.Add(c.minGap)
	c.mu.Unlock()
	return sleepContext(ctx, start.Sub(now))
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("response is too large")
	}
	return data, nil
}

func githubErrorMessage(body []byte, status int) string {
	var payload struct {
		Message string `json:"message"`
	}
	if len(body) > 0 && json.Unmarshal(body, &payload) == nil && strings.TrimSpace(payload.Message) != "" {
		message := strings.TrimSpace(payload.Message)
		if len(message) > 512 {
			message = message[:512]
		}
		return message
	}
	return http.StatusText(status)
}

func parseRetryAfter(value string) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseFloat(value, 64); err == nil {
		if seconds < 0 {
			seconds = 0
		}
		return time.Duration(seconds * float64(time.Second)), true
	}
	if when, err := http.ParseTime(value); err == nil {
		wait := time.Until(when)
		if wait < 0 {
			wait = 0
		}
		return wait, true
	}
	return 0, false
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
