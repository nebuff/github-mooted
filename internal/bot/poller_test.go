package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nebuff/mooted-go"

	"github.com/nebuff/github-watch/internal/github"
	"github.com/nebuff/github-watch/internal/store"
)

type recordedGHRequest struct {
	ifNoneMatch string
	path        string
	page        string
	userAgent   string
}

func newStoreWithWatch(t *testing.T, channelIDs ...int64) (*store.Store, *fakeAPI) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	for _, channelID := range channelIDs {
		if _, err := st.AddWatch(42, channelID, "octocat/hello-world", 7); err != nil {
			t.Fatalf("AddWatch(%d): %v", channelID, err)
		}
	}
	return st, newFakeAPI()
}

func TestPollerPublishesEventsAndSurvivesRestart(t *testing.T) {
	const (
		repo        = "octocat/hello-world"
		displayRepo = "octocat/Hello-World"
	)
	baseTime := time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)
	now := baseTime
	nowFn := func() time.Time { return now }
	ctx := context.Background()

	oldEvent := testGHEvent(t, "100", "PushEvent", "old-user", "User", displayRepo, github.PushPayload{
		Ref:     "refs/heads/main",
		Before:  strings.Repeat("0", 40),
		Head:    strings.Repeat("9", 40),
		Size:    1,
		Commits: []github.PushCommit{{SHA: strings.Repeat("9", 40), Message: "Old commit"}},
	})
	baselineMap := testGHEventMap(t, oldEvent)

	var mu sync.Mutex
	events := []map[string]any{baselineMap}
	etag := `"v1"`
	var requests []recordedGHRequest
	getRequests := func() []recordedGHRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]recordedGHRequest(nil), requests...)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, recordedGHRequest{
			ifNoneMatch: r.Header.Get("If-None-Match"),
			path:        r.URL.Path,
			page:        r.URL.Query().Get("page"),
			userAgent:   r.Header.Get("User-Agent"),
		})
		if r.Header.Get("If-None-Match") == etag {
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(events)
	}))
	defer srv.Close()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	api := newFakeAPI()
	for _, channelID := range []int64{100, 200} {
		if _, err := st.AddWatch(42, channelID, repo, 7); err != nil {
			t.Fatal(err)
		}
	}
	gh := github.NewClient(github.Options{BaseURL: srv.URL, UserAgent: "github-watch-test", MinRequestInterval: 0, Now: nowFn})
	b := New(api, st, gh, Options{Logger: discardLogger(), PollInterval: 5 * time.Minute, Now: nowFn})

	// First poll records the baseline and posts nothing.
	if err := b.PollRepo(ctx, repo); err != nil {
		t.Fatalf("baseline PollRepo: %v", err)
	}
	if sent := api.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("baseline posted %d messages, want 0", len(sent))
	}
	state := st.RepoState(repo)
	if !state.Initialized || state.LastEventID != "100" || state.ETag != `"v1"` || !state.LastPolledAt.Equal(baseTime) {
		t.Fatalf("baseline state = %+v", state)
	}
	reqs := getRequests()
	if len(reqs) != 1 {
		t.Fatalf("baseline requests = %d, want 1", len(reqs))
	}
	if reqs[0].path != "/repos/octocat/hello-world/events" || reqs[0].ifNoneMatch != "" || reqs[0].page != "" || reqs[0].userAgent != "github-watch-test" {
		t.Errorf("baseline request = %+v", reqs[0])
	}

	// A poll with If-None-Match that gets 304 keeps the cursor and posts nothing.
	if err := b.PollRepo(ctx, repo); err != nil {
		t.Fatalf("304 PollRepo: %v", err)
	}
	reqs = getRequests()
	if len(reqs) != 2 || reqs[1].ifNoneMatch != `"v1"` {
		t.Fatalf("304 request = %+v", reqs)
	}
	if sent := api.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("304 posted %d messages, want 0", len(sent))
	}
	if state = st.RepoState(repo); state.LastEventID != "100" || state.ETag != `"v1"` {
		t.Fatalf("state after 304 = %+v", state)
	}

	beforeSingle := strings.Repeat("1", 40)
	singleSHA := strings.Repeat("c", 40)
	singleURL := "https://github.com/octocat/Hello-World/commit/" + singleSHA
	singleEvent := testGHEvent(t, "104", "PushEvent", "alice", "User", displayRepo, github.PushPayload{
		Ref:          "refs/heads/main",
		Before:       beforeSingle,
		Head:         singleSHA,
		Size:         1,
		DistinctSize: 1,
		Commits:      []github.PushCommit{{SHA: singleSHA, Message: "Initial commit", URL: singleURL}},
	})
	beforeMulti := strings.Repeat("a", 40)
	headMulti := strings.Repeat("b", 40)
	multiEvent := testGHEvent(t, "105", "PushEvent", "alice", "User", displayRepo, github.PushPayload{
		Ref:    "refs/heads/main",
		Before: beforeMulti,
		Head:   headMulti,
		Size:   2,
		Commits: []github.PushCommit{
			{SHA: strings.Repeat("d", 40), Message: "Fix login bug"},
			{SHA: strings.Repeat("e", 40), Message: "Add tests"},
		},
	})
	releaseEvent := testGHEvent(t, "106", "ReleaseEvent", "alice", "User", displayRepo, github.ReleasePayload{
		Action: "published",
		Release: github.Release{
			TagName: "v1.2.0",
			Name:    "Version 1.2.0",
			HTMLURL: "https://github.com/octocat/Hello-World/releases/tag/v1.2.0",
		},
	})
	issueEvent := testGHEvent(t, "107", "IssuesEvent", "bob", "User", displayRepo, github.IssuesPayload{
		Action: "opened",
		Issue: github.Issue{
			Number:  12,
			Title:   "Login fails",
			HTMLURL: "https://github.com/octocat/Hello-World/issues/12",
			User:    &github.User{Login: "bob", Type: "User"},
		},
	})
	prEvent := testGHEvent(t, "108", "PullRequestEvent", "alice", "User", displayRepo, github.PullRequestPayload{
		Action: "closed",
		Number: 7,
		PullRequest: github.PullRequest{
			Number:  7,
			Title:   "Fix login",
			HTMLURL: "https://github.com/octocat/Hello-World/pull/7",
			Merged:  true,
			User:    &github.User{Login: "bob", Type: "User"},
		},
	})
	starEvent := testGHEvent(t, "109", "WatchEvent", "carol", "User", displayRepo, github.WatchPayload{Action: "started"})
	botPush := testGHEvent(t, "103", "PushEvent", "dependabot[bot]", "Bot", displayRepo, github.PushPayload{
		Ref:     "refs/heads/main",
		Before:  beforeMulti,
		Head:    headMulti,
		Size:    1,
		Commits: []github.PushCommit{{SHA: strings.Repeat("f", 40), Message: "Bump dependencies"}},
	})
	botRelease := testGHEvent(t, "102", "ReleaseEvent", "github-actions[bot]", "Bot", displayRepo, github.ReleasePayload{
		Action:  "published",
		Release: github.Release{TagName: "v0.9.0", Name: "Bot release", HTMLURL: "https://github.com/octocat/Hello-World/releases/tag/v0.9.0"},
	})
	skippedIssue := testGHEvent(t, "101", "IssuesEvent", "alice", "User", displayRepo, github.IssuesPayload{
		Action: "reopened",
		Issue:  github.Issue{Number: 12, Title: "Login fails", User: &github.User{Login: "bob", Type: "User"}},
	})

	events = []map[string]any{
		testGHEventMap(t, starEvent),
		testGHEventMap(t, prEvent),
		testGHEventMap(t, issueEvent),
		testGHEventMap(t, releaseEvent),
		testGHEventMap(t, multiEvent),
		testGHEventMap(t, singleEvent),
		testGHEventMap(t, botPush),
		testGHEventMap(t, botRelease),
		testGHEventMap(t, skippedIssue),
		baselineMap,
	}
	etag = `"v2"`

	if err := b.PollRepo(ctx, repo); err != nil {
		t.Fatalf("incremental PollRepo: %v", err)
	}
	wantContents := []string{
		"alice created commit Initial commit\n" +
			"ccccccc in octocat/Hello-World (main): " + singleURL + "\n" +
			"Compare: https://github.com/octocat/Hello-World/compare/" + beforeSingle + "..." + singleSHA,
		"alice pushed 2 commits to octocat/Hello-World (main)\n" +
			"ddddddd Fix login bug\n" +
			"eeeeeee Add tests\n" +
			"Compare: https://github.com/octocat/Hello-World/compare/" + beforeMulti + "..." + headMulti,
		"alice released Version 1.2.0 in octocat/Hello-World\n" +
			"Tag: v1.2.0\n" +
			"https://github.com/octocat/Hello-World/releases/tag/v1.2.0",
		"bob opened issue #12 in octocat/Hello-World: Login fails\n" +
			"https://github.com/octocat/Hello-World/issues/12",
		"alice merged pull request #7 in octocat/Hello-World: Fix login (by bob)\n" +
			"https://github.com/octocat/Hello-World/pull/7",
		"carol starred octocat/Hello-World\n" +
			"https://github.com/octocat/Hello-World",
	}
	sent := api.sentSnapshot()
	if len(sent) != len(wantContents)*2 {
		t.Fatalf("posted %d messages, want %d", len(sent), len(wantContents)*2)
	}
	for i, want := range wantContents {
		for j, wantChannel := range []int64{100, 200} {
			call := sent[i*2+j]
			if call.channelID != wantChannel {
				t.Errorf("sent[%d].channelID = %d, want %d", i*2+j, call.channelID, wantChannel)
			}
			if call.opts.Content != want {
				t.Errorf("sent[%d].content = %q\nwant %q", i*2+j, call.opts.Content, want)
			}
			if call.opts.IdempotencyKey == "" || len(call.opts.IdempotencyKey) > 100 {
				t.Errorf("sent[%d] idempotency key = %q", i*2+j, call.opts.IdempotencyKey)
			}
			if call.opts.AllowedMentions == nil || call.opts.AllowedMentions.Parse == nil || len(call.opts.AllowedMentions.Parse) != 0 {
				t.Errorf("sent[%d] allowed mentions = %+v, want no mentions", i*2+j, call.opts.AllowedMentions)
			}
		}
		if sent[i*2].opts.IdempotencyKey == sent[i*2+1].opts.IdempotencyKey {
			t.Errorf("same idempotency key used for both channels on event batch %d", i)
		}
	}
	state = st.RepoState(repo)
	if state.LastEventID != "109" || state.ETag != `"v2"` || !state.Initialized || state.FailureCount != 0 || !state.LastPolledAt.Equal(baseTime) {
		t.Errorf("state after events = %+v", state)
	}

	// A repeat poll hits the new ETag and posts nothing.
	if err := b.PollRepo(ctx, repo); err != nil {
		t.Fatalf("repeat PollRepo: %v", err)
	}
	reqs = getRequests()
	if len(reqs) != 4 || reqs[3].ifNoneMatch != `"v2"` {
		t.Fatalf("repeat request = %+v", reqs)
	}
	if len(api.sentSnapshot()) != len(wantContents)*2 {
		t.Fatalf("repeat poll posted extra messages")
	}
	if state = st.RepoState(repo); state.LastEventID != "109" {
		t.Fatalf("cursor after repeat poll = %q", state.LastEventID)
	}

	// A new Bot and Store opened from the same data directory keep the cursor.
	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	gh2 := github.NewClient(github.Options{BaseURL: srv.URL, UserAgent: "github-watch-test", MinRequestInterval: 0, Now: nowFn})
	b2 := New(api, reopened, gh2, Options{Logger: discardLogger(), PollInterval: 5 * time.Minute, Now: nowFn})
	if err := b2.PollRepo(ctx, repo); err != nil {
		t.Fatalf("reopened PollRepo: %v", err)
	}
	reqs = getRequests()
	if len(reqs) != 5 || reqs[4].ifNoneMatch != `"v2"` {
		t.Fatalf("reopened request = %+v", reqs)
	}
	if len(api.sentSnapshot()) != len(wantContents)*2 {
		t.Fatalf("reopened bot reposted old events")
	}

	newStar := testGHEvent(t, "110", "WatchEvent", "dave", "User", displayRepo, github.WatchPayload{Action: "started"})
	events = []map[string]any{testGHEventMap(t, newStar), testGHEventMap(t, starEvent)}
	etag = `"v3"`
	if err := b2.PollRepo(ctx, repo); err != nil {
		t.Fatalf("new event after restart PollRepo: %v", err)
	}
	sent = api.sentSnapshot()
	if len(sent) != (len(wantContents)+1)*2 {
		t.Fatalf("sent after restart = %d, want %d", len(sent), (len(wantContents)+1)*2)
	}
	wantNew := "dave starred octocat/Hello-World\nhttps://github.com/octocat/Hello-World"
	for _, call := range sent[len(wantContents)*2:] {
		if call.opts.Content != wantNew {
			t.Errorf("new event after restart content = %q, want %q", call.opts.Content, wantNew)
		}
	}
	state = reopened.RepoState(repo)
	if state.LastEventID != "110" || state.ETag != `"v3"` {
		t.Errorf("state after restart = %+v", state)
	}
	reqs = getRequests()
	if len(reqs) != 6 || reqs[5].ifNoneMatch != `"v2"` {
		t.Errorf("restart request = %+v", reqs)
	}
}

func TestPollerHandlesRateLimitAndKeepsCursor(t *testing.T) {
	const (
		repo        = "octocat/hello-world"
		displayRepo = "octocat/Hello-World"
	)
	var clockMu sync.Mutex
	clock := time.Date(2030, 2, 3, 4, 5, 6, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		clock = clock.Add(d)
		clockMu.Unlock()
	}
	reset := clock.Add(10 * time.Minute)
	ctx := context.Background()

	baselineMap := testGHEventMap(t, testGHEvent(t, "500", "PushEvent", "old-user", "User", displayRepo, github.PushPayload{
		Ref: "refs/heads/main", Before: strings.Repeat("0", 40), Head: strings.Repeat("9", 40), Size: 1,
		Commits: []github.PushCommit{{SHA: strings.Repeat("9", 40), Message: "Old commit"}},
	}))
	newMap := testGHEventMap(t, testGHEvent(t, "501", "WatchEvent", "dave", "User", displayRepo, github.WatchPayload{Action: "started"}))

	var mu sync.Mutex
	step := 0
	var ifNoneMatches []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		ifNoneMatches = append(ifNoneMatches, r.Header.Get("If-None-Match"))
		step++
		switch step {
		case 1:
			w.Header().Set("ETag", `"v1"`)
			_ = json.NewEncoder(w).Encode([]map[string]any{baselineMap})
		case 2:
			w.Header().Set("X-RateLimit-Limit", "60")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for 203.0.113.10."}`))
		default:
			w.Header().Set("ETag", `"v2"`)
			_ = json.NewEncoder(w).Encode([]map[string]any{newMap, baselineMap})
		}
	}))
	defer srv.Close()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	st, api := newStoreWithWatch(t, 100)
	gh := github.NewClient(github.Options{BaseURL: srv.URL, UserAgent: "github-watch-test", MinRequestInterval: 0, Now: nowFn})
	b := New(api, st, gh, Options{Logger: logger, PollInterval: 5 * time.Minute, Now: nowFn})

	if err := b.PollRepo(ctx, repo); err != nil {
		t.Fatalf("baseline PollRepo: %v", err)
	}
	failureAt := nowFn()
	err := b.PollRepo(ctx, repo)
	if err == nil {
		t.Fatal("PollRepo succeeded on a 403 rate limit")
	}
	var rateErr *github.RateLimitError
	if !errors.As(err, &rateErr) || rateErr.StatusCode != http.StatusForbidden || !rateErr.RateLimited {
		t.Fatalf("PollRepo error = %v, want 403 rate limit error", err)
	}
	if sent := api.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("rate-limited poll posted %d messages", len(sent))
	}
	state := st.RepoState(repo)
	if !state.Initialized || state.LastEventID != "500" || state.ETag != `"v1"` {
		t.Errorf("rate limit changed cursor or ETag: %+v", state)
	}
	wantBackoffUntil := reset.Add(time.Second)
	if state.FailureCount != 1 || !state.LastPolledAt.Equal(failureAt) || !state.BackoffUntil.Equal(wantBackoffUntil) {
		t.Errorf("rate limit backoff state = %+v, want failure 1 until %s", state, wantBackoffUntil)
	}
	logs := logBuf.String()
	for _, want := range []string{"GitHub rate limit; backing off", "repo=octocat/hello-world", "status=403"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log does not contain %q:\n%s", want, logs)
		}
	}
	dueRepo, due, ok := b.nextDue(nowFn())
	if !ok || dueRepo != repo || !due.Equal(wantBackoffUntil) || !due.After(nowFn()) {
		t.Errorf("nextDue = %q, %s, %v; want %q due at %s", dueRepo, due, ok, repo, wantBackoffUntil)
	}

	advance(11 * time.Minute)
	if err := b.PollRepo(ctx, repo); err != nil {
		t.Fatalf("PollRepo after rate limit reset: %v", err)
	}
	sent := api.sentSnapshot()
	if len(sent) != 1 || sent[0].channelID != 100 || sent[0].opts.Content != "dave starred octocat/Hello-World\nhttps://github.com/octocat/Hello-World" {
		t.Errorf("messages after recovery = %+v", sent)
	}
	state = st.RepoState(repo)
	if state.LastEventID != "501" || state.ETag != `"v2"` || state.FailureCount != 0 || !state.BackoffUntil.IsZero() {
		t.Errorf("state after recovery = %+v", state)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ifNoneMatches) != 3 || ifNoneMatches[0] != "" || ifNoneMatches[1] != `"v1"` || ifNoneMatches[2] != `"v1"` {
		t.Errorf("If-None-Match headers = %q, want empty then v1 across the failure", ifNoneMatches)
	}
}

func TestPollerRetriesWithoutDuplicatesAfterPostFailure(t *testing.T) {
	const (
		repo        = "octocat/hello-world"
		displayRepo = "octocat/Hello-World"
	)
	ctx := context.Background()
	oldMap := testGHEventMap(t, testGHEvent(t, "1", "WatchEvent", "old", "User", displayRepo, github.WatchPayload{Action: "started"}))
	newMap := testGHEventMap(t, testGHEvent(t, "2", "PushEvent", "alice", "User", displayRepo, github.PushPayload{
		Ref:     "refs/heads/main",
		Before:  strings.Repeat("1", 40),
		Head:    strings.Repeat("2", 40),
		Size:    1,
		Commits: []github.PushCommit{{SHA: strings.Repeat("2", 40), Message: "Fix bug"}},
	}))

	var mu sync.Mutex
	events := []map[string]any{oldMap}
	etag := `"v1"`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		_ = json.NewEncoder(w).Encode(events)
	}))
	defer srv.Close()

	st, api := newStoreWithWatch(t, 100, 200)
	api.failSends[200] = 1
	gh := github.NewClient(github.Options{BaseURL: srv.URL, UserAgent: "github-watch-test", MinRequestInterval: 0})
	b := New(api, st, gh, Options{Logger: discardLogger(), PollInterval: 5 * time.Minute})
	if err := b.PollRepo(ctx, repo); err != nil {
		t.Fatalf("baseline PollRepo: %v", err)
	}

	mu.Lock()
	events = []map[string]any{newMap, oldMap}
	etag = `"v2"`
	mu.Unlock()

	if err := b.PollRepo(ctx, repo); err == nil {
		t.Fatal("PollRepo succeeded while channel 200 failed")
	}
	state := st.RepoState(repo)
	if state.LastEventID != "1" || state.ETag != `"v1"` || state.FailureCount != 1 {
		t.Errorf("state after failed post = %+v, want kept cursor and ETag", state)
	}
	sent := api.sentSnapshot()
	if len(sent) != 1 || sent[0].channelID != 100 {
		t.Fatalf("sent after partial failure = %+v, want one message to channel 100", sent)
	}
	key := sent[0].opts.IdempotencyKey
	content := sent[0].opts.Content
	if !strings.HasPrefix(content, "alice created commit Fix bug\n") {
		t.Errorf("first post content = %q", content)
	}

	if err := b.PollRepo(ctx, repo); err != nil {
		t.Fatalf("retry PollRepo: %v", err)
	}
	state = st.RepoState(repo)
	if state.LastEventID != "2" || state.ETag != `"v2"` || state.FailureCount != 0 {
		t.Errorf("state after retry = %+v", state)
	}
	sent = api.sentSnapshot()
	if len(sent) != 2 {
		t.Fatalf("sent after retry = %d, want 2 total messages (no duplicate)", len(sent))
	}
	if sent[0].channelID != 100 || sent[1].channelID != 200 {
		t.Errorf("channels after retry = %d, %d; want 100, 200", sent[0].channelID, sent[1].channelID)
	}
	if sent[0].opts.IdempotencyKey != key || sent[1].opts.IdempotencyKey == key || sent[1].opts.IdempotencyKey == "" {
		t.Errorf("idempotency keys after retry = %q, %q; first key was %q", sent[0].opts.IdempotencyKey, sent[1].opts.IdempotencyKey, key)
	}
	if sent[0].opts.Content != content || sent[1].opts.Content != content {
		t.Errorf("retried content changed:\n%q\n%q", sent[0].opts.Content, sent[1].opts.Content)
	}
}

func TestPollerFetchesBacklogAcrossPages(t *testing.T) {
	const (
		repo        = "octocat/hello-world"
		displayRepo = "octocat/Hello-World"
	)
	ctx := context.Background()
	oldMap := testGHEventMap(t, testGHEvent(t, "1000", "WatchEvent", "old", "User", displayRepo, github.WatchPayload{Action: "started"}))
	newEvents := make([]map[string]any, 0, 105)
	for id := 2105; id >= 2001; id-- {
		event := testGHEvent(t, strconv.Itoa(id), "WatchEvent", "u"+strconv.Itoa(id), "User", displayRepo, github.WatchPayload{Action: "started"})
		newEvents = append(newEvents, testGHEventMap(t, event))
	}

	type pageRequest struct {
		page        string
		ifNoneMatch string
	}
	var mu sync.Mutex
	incremental := false
	etag := `"v1"`
	var requests []pageRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, pageRequest{page: r.URL.Query().Get("page"), ifNoneMatch: r.Header.Get("If-None-Match")})
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if !incremental {
			w.Header().Set("ETag", `"v1"`)
			_ = json.NewEncoder(w).Encode([]map[string]any{oldMap})
			return
		}
		w.Header().Set("ETag", `"v2"`)
		switch r.URL.Query().Get("page") {
		case "", "1":
			_ = json.NewEncoder(w).Encode(newEvents[:100])
		case "2":
			second := append([]map[string]any(nil), newEvents[100:]...)
			second = append(second, oldMap)
			_ = json.NewEncoder(w).Encode(second)
		default:
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		}
	}))
	defer srv.Close()

	st, api := newStoreWithWatch(t, 100)
	gh := github.NewClient(github.Options{BaseURL: srv.URL, UserAgent: "github-watch-test", MinRequestInterval: 0})
	b := New(api, st, gh, Options{Logger: discardLogger(), PollInterval: 5 * time.Minute})
	if err := b.PollRepo(ctx, repo); err != nil {
		t.Fatalf("baseline PollRepo: %v", err)
	}
	mu.Lock()
	incremental = true
	etag = `"v2"`
	mu.Unlock()

	if err := b.PollRepo(ctx, repo); err != nil {
		t.Fatalf("backlog PollRepo: %v", err)
	}
	sent := api.sentSnapshot()
	if len(sent) != 105 {
		t.Fatalf("posted %d backlog messages, want 105", len(sent))
	}
	for i, call := range sent {
		want := "u" + strconv.Itoa(2001+i) + " starred octocat/Hello-World\nhttps://github.com/octocat/Hello-World"
		if call.channelID != 100 || call.opts.Content != want {
			t.Fatalf("sent[%d] = channel %d content %q; want %q", i, call.channelID, call.opts.Content, want)
		}
	}
	state := st.RepoState(repo)
	if state.LastEventID != "2105" || state.ETag != `"v2"` || state.FailureCount != 0 {
		t.Errorf("state after backlog = %+v", state)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 3 {
		t.Fatalf("requests = %+v, want 3", requests)
	}
	if requests[0].page != "" || requests[0].ifNoneMatch != "" {
		t.Errorf("baseline request = %+v", requests[0])
	}
	if requests[1].page != "" || requests[1].ifNoneMatch != `"v1"` {
		t.Errorf("page 1 request = %+v", requests[1])
	}
	if requests[2].page != "2" || requests[2].ifNoneMatch != "" {
		t.Errorf("page 2 request = %+v, want page 2 without If-None-Match", requests[2])
	}
}

func TestFailureBackoff(t *testing.T) {
	now := time.Date(2030, 3, 4, 5, 6, 7, 0, time.UTC)
	tests := []struct {
		name     string
		err      error
		failures int
		want     time.Duration
	}{
		{"retry-after wins", &github.RateLimitError{StatusCode: 403, RateLimited: true, RetryAfter: 30 * time.Second}, 1, 30 * time.Second},
		{"reset when exhausted", &github.RateLimitError{StatusCode: 403, RateLimited: true, HasRemaining: true, Remaining: 0, ResetAt: now.Add(2 * time.Minute)}, 1, 2*time.Minute + time.Second},
		{"rate limit no hints first", &github.RateLimitError{StatusCode: 403, RateLimited: true}, 1, time.Minute},
		{"rate limit no hints third", &github.RateLimitError{StatusCode: 403, RateLimited: true}, 3, 4 * time.Minute},
		{"rate limit no hints capped", &github.RateLimitError{StatusCode: 403, RateLimited: true}, 10, time.Hour},
		{"not found first", &github.HTTPError{StatusCode: 404}, 1, 15 * time.Minute},
		{"not found second", &github.HTTPError{StatusCode: 404}, 2, 30 * time.Minute},
		{"unauthorized", &github.HTTPError{StatusCode: 401}, 1, 5 * time.Minute},
		{"server error", &github.HTTPError{StatusCode: 500}, 1, time.Minute},
		{"network or post error", errors.New("network down"), 1, time.Minute},
		{"mooted retry after", &mooted.APIError{StatusCode: 429, RetryAfter: 12 * time.Second}, 1, 12 * time.Second},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := failureBackoff(tc.err, tc.failures, now); got != tc.want {
				t.Errorf("failureBackoff = %s, want %s", got, tc.want)
			}
		})
	}
}
