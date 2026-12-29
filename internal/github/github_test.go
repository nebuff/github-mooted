package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

const eventsPayload = `[
  {
    "id": "101",
    "type": "PushEvent",
    "actor": {"id": 1, "login": "alice", "display_login": "alice", "type": "User"},
    "repo": {"id": 9, "name": "octocat/Hello-World", "url": "https://api.github.com/repos/octocat/Hello-World"},
    "payload": {
      "ref": "refs/heads/main",
      "before": "1111111111111111111111111111111111111111",
      "head": "2222222222222222222222222222222222222222",
      "size": 1,
      "distinct_size": 1,
      "commits": [{
        "sha": "2222222222222222222222222222222222222222",
        "message": "Fix login",
        "url": "https://github.com/octocat/Hello-World/commit/2222222222222222222222222222222222222222"
      }]
    }
  },
  {
    "id": "102",
    "type": "ReleaseEvent",
    "actor": {"login": "alice", "type": "User"},
    "repo": {"name": "octocat/Hello-World"},
    "payload": {
      "action": "published",
      "release": {
        "tag_name": "v1.2.0",
        "name": "Version 1.2.0",
        "html_url": "https://github.com/octocat/Hello-World/releases/tag/v1.2.0",
        "draft": false,
        "author": {"login": "alice", "type": "User"}
      }
    }
  },
  {
    "id": "103",
    "type": "IssuesEvent",
    "actor": {"login": "bob", "type": "User"},
    "repo": {"name": "octocat/Hello-World"},
    "payload": {
      "action": "opened",
      "issue": {
        "number": 12,
        "title": "Login fails",
        "html_url": "https://github.com/octocat/Hello-World/issues/12",
        "user": {"login": "bob", "type": "User"}
      }
    }
  },
  {
    "id": "104",
    "type": "PullRequestEvent",
    "actor": {"login": "alice", "type": "User"},
    "repo": {"name": "octocat/Hello-World"},
    "payload": {
      "action": "closed",
      "number": 7,
      "pull_request": {
        "number": 7,
        "title": "Fix login",
        "html_url": "https://github.com/octocat/Hello-World/pull/7",
        "merged": true,
        "user": {"login": "bob", "type": "User"},
        "merged_by": {"login": "alice", "type": "User"}
      }
    }
  }
]`

func newTestClient(serverURL, token string, now func() time.Time) *Client {
	return NewClient(Options{
		BaseURL:            serverURL,
		Token:              token,
		UserAgent:          "github-watch-test",
		MinRequestInterval: 0,
		Now:                now,
	})
}

func TestFetchEventsDecodesPayloadsAndSendsHeaders(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != "/repos/octocat/Hello-World/events" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.URL.Query().Get("per_page"); got != "100" {
			t.Errorf("per_page = %q, want 100", got)
		}
		if got := r.URL.Query().Get("page"); got != "" {
			t.Errorf("page = %q, want omitted for page 1", got)
		}
		if got := r.Header.Get("User-Agent"); got != "github-watch-test" {
			t.Errorf("User-Agent = %q", got)
		}
		if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Errorf("Accept = %q", got)
		}
		if got := r.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
			t.Errorf("X-GitHub-Api-Version = %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("Authorization = %q, want empty without token", got)
		}
		if got := r.Header.Get("If-None-Match"); got != `"old"` {
			t.Errorf("If-None-Match = %q, want the provided ETag", got)
		}
		w.Header().Set("ETag", `"events-v1"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(eventsPayload))
	}))
	defer ts.Close()

	page, err := newTestClient(ts.URL, "", nil).FetchEvents(context.Background(), "octocat/Hello-World", `"old"`, 1)
	if err != nil {
		t.Fatalf("FetchEvents: %v", err)
	}
	if page.NotModified || page.ETag != `"events-v1"` || len(page.Events) != 4 {
		t.Fatalf("page = %+v", page)
	}
	if page.Events[0].ID != "101" || page.Events[0].Type != "PushEvent" || page.Events[0].Actor.Login != "alice" || page.Events[0].Repo.Name != "octocat/Hello-World" {
		t.Errorf("push event = %+v", page.Events[0])
	}
	var push PushPayload
	if err := json.Unmarshal(page.Events[0].Payload, &push); err != nil {
		t.Fatalf("decode push payload: %v", err)
	}
	if push.Ref != "refs/heads/main" || push.Size != 1 || len(push.Commits) != 1 || push.Commits[0].Message != "Fix login" {
		t.Errorf("push payload = %+v", push)
	}
	if page.Events[1].ID != "102" || page.Events[1].Type != "ReleaseEvent" {
		t.Errorf("release event = %+v", page.Events[1])
	}
	var release ReleasePayload
	if err := json.Unmarshal(page.Events[1].Payload, &release); err != nil {
		t.Fatalf("decode release payload: %v", err)
	}
	if release.Action != "published" || release.Release.TagName != "v1.2.0" || release.Release.Name != "Version 1.2.0" || release.Release.HTMLURL == "" {
		t.Errorf("release payload = %+v", release)
	}
	if page.Events[2].ID != "103" || page.Events[2].Type != "IssuesEvent" {
		t.Errorf("issues event = %+v", page.Events[2])
	}
	var issue IssuesPayload
	if err := json.Unmarshal(page.Events[2].Payload, &issue); err != nil {
		t.Fatalf("decode issues payload: %v", err)
	}
	if issue.Action != "opened" || issue.Issue.Number != 12 || issue.Issue.Title != "Login fails" || issue.Issue.User == nil || issue.Issue.User.Login != "bob" {
		t.Errorf("issues payload = %+v", issue)
	}
	if page.Events[3].ID != "104" || page.Events[3].Type != "PullRequestEvent" {
		t.Errorf("pull request event = %+v", page.Events[3])
	}
	var pull PullRequestPayload
	if err := json.Unmarshal(page.Events[3].Payload, &pull); err != nil {
		t.Fatalf("decode pull request payload: %v", err)
	}
	if pull.Action != "closed" || !pull.PullRequest.Merged || pull.Number != 7 || pull.PullRequest.Title != "Fix login" || pull.PullRequest.User == nil || pull.PullRequest.User.Login != "bob" {
		t.Errorf("pull request payload = %+v", pull)
	}
}

func TestFetchEventsTokenAndPaginationHeaders(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer ghp_test" {
			t.Errorf("Authorization = %q, want Bearer token", got)
		}
		if got := r.Header.Get("If-None-Match"); got != "" {
			t.Errorf("If-None-Match = %q, want empty on page 2", got)
		}
		if got := r.URL.Query().Get("page"); got != "2" {
			t.Errorf("page = %q, want 2", got)
		}
		if got := r.URL.Query().Get("per_page"); got != "100" {
			t.Errorf("per_page = %q, want 100", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer ts.Close()

	page, err := newTestClient(ts.URL, "ghp_test", nil).FetchEvents(context.Background(), "octocat/Hello-World", `"ignored-on-page-2"`, 2)
	if err != nil {
		t.Fatalf("FetchEvents: %v", err)
	}
	if page.NotModified || len(page.Events) != 0 {
		t.Errorf("page = %+v, want empty 200 page", page)
	}
}

func TestFetchEventsETag304(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		etag := r.Header.Get("If-None-Match")
		seen = append(seen, etag)
		mu.Unlock()
		if etag == `"events-v1"` {
			w.Header().Set("ETag", `"events-v1"`)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if etag != "" {
			t.Errorf("unexpected If-None-Match %q", etag)
		}
		w.Header().Set("ETag", `"events-v1"`)
		_, _ = w.Write([]byte(`[{"id":"101","type":"PushEvent","actor":{"login":"alice"},"repo":{"name":"octocat/Hello-World"},"payload":{}}]`))
	}))
	defer ts.Close()

	client := newTestClient(ts.URL, "", nil)
	first, err := client.FetchEvents(context.Background(), "octocat/Hello-World", "", 1)
	if err != nil {
		t.Fatalf("first FetchEvents: %v", err)
	}
	if first.NotModified || first.ETag != `"events-v1"` || len(first.Events) != 1 {
		t.Fatalf("first page = %+v", first)
	}
	second, err := client.FetchEvents(context.Background(), "octocat/Hello-World", first.ETag, 1)
	if err != nil {
		t.Fatalf("second FetchEvents: %v", err)
	}
	if !second.NotModified || second.ETag != `"events-v1"` || len(second.Events) != 0 {
		t.Errorf("second page = %+v, want 304 with ETag", second)
	}
	third, err := client.FetchEvents(context.Background(), "octocat/Hello-World", `"events-v1"`, 1)
	if err != nil {
		t.Fatalf("third FetchEvents: %v", err)
	}
	if !third.NotModified {
		t.Errorf("third page = %+v, want 304", third)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 || seen[0] != "" || seen[1] != `"events-v1"` || seen[2] != `"events-v1"` {
		t.Errorf("If-None-Match headers = %q", seen)
	}
}

func TestFetchEventsRateLimit403(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	reset := now.Add(2 * time.Minute)
	var mu sync.Mutex
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			w.Header().Set("X-RateLimit-Limit", "60")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for 203.0.113.10."}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer ts.Close()

	client := newTestClient(ts.URL, "", func() time.Time { return now })
	_, err := client.FetchEvents(context.Background(), "octocat/Hello-World", `"events-v1"`, 1)
	var rateErr *RateLimitError
	if !errors.As(err, &rateErr) {
		t.Fatalf("error = %v, want *RateLimitError", err)
	}
	if rateErr.StatusCode != http.StatusForbidden || !rateErr.RateLimited || rateErr.Message == "" {
		t.Errorf("rate error = %+v", rateErr)
	}
	if !rateErr.HasRemaining || rateErr.Remaining != 0 || !rateErr.ResetAt.Equal(reset) || rateErr.RetryAfter != 0 {
		t.Errorf("rate headers = %+v", rateErr)
	}

	// The client should hold requests until just after the reset time.
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	_, err = client.FetchEvents(ctx, "octocat/Hello-World", `"events-v1"`, 1)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("FetchEvents during cooldown = %v, want context deadline", err)
	}

	now = reset.Add(2 * time.Second)
	ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	page, err := client.FetchEvents(ctx, "octocat/Hello-World", `"events-v1"`, 1)
	if err != nil {
		t.Fatalf("FetchEvents after reset: %v", err)
	}
	if page.NotModified || len(page.Events) != 0 {
		t.Errorf("page after reset = %+v", page)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
}

func TestFetchEventsRetryAfterTakesPriorityOverReset(t *testing.T) {
	now := time.Date(2030, 1, 2, 4, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "30")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(now.Add(time.Hour).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit."}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer ts.Close()

	client := newTestClient(ts.URL, "", func() time.Time { return now })
	_, err := client.FetchEvents(context.Background(), "octocat/Hello-World", "", 1)
	var rateErr *RateLimitError
	if !errors.As(err, &rateErr) || !rateErr.RateLimited || rateErr.RetryAfter != 30*time.Second {
		t.Fatalf("error = %v, rate error = %+v", err, rateErr)
	}

	now = now.Add(31 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := client.FetchEvents(ctx, "octocat/Hello-World", "", 1); err != nil {
		t.Fatalf("FetchEvents after Retry-After: %v", err)
	}
}

func TestFetchEventsForbiddenAndNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/octocat/private-repo/events":
			w.Header().Set("X-RateLimit-Remaining", "59")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Repository access blocked"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	defer ts.Close()

	client := newTestClient(ts.URL, "", nil)
	_, err := client.FetchEvents(context.Background(), "octocat/private-repo", "", 1)
	var rateErr *RateLimitError
	if !errors.As(err, &rateErr) {
		t.Fatalf("403 error = %v, want *RateLimitError", err)
	}
	if rateErr.RateLimited || rateErr.StatusCode != http.StatusForbidden || rateErr.Message != "Repository access blocked" {
		t.Errorf("403 error = %+v, want non-rate-limit forbidden", rateErr)
	}

	_, err = client.FetchEvents(context.Background(), "octocat/missing", "", 1)
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("404 error = %v, want *HTTPError", err)
	}
	if httpErr.StatusCode != http.StatusNotFound || httpErr.Message != "Not Found" {
		t.Errorf("404 error = %+v", httpErr)
	}
}
