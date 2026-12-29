package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nebuff/mooted-go"

	"github.com/nebuff/github-watch/internal/config"
	"github.com/nebuff/github-watch/internal/github"
	"github.com/nebuff/github-watch/internal/store"
)

func liveMootedEnv(t *testing.T) (string, string) {
	t.Helper()
	if err := config.LoadEnvFile("../../.env"); err != nil {
		t.Fatalf("load .env: %v", err)
	}
	token := strings.TrimSpace(os.Getenv("GITHUBWATCH_BOT_TOKEN"))
	base := strings.TrimSpace(os.Getenv("MOOTED_API_BASE"))
	if token == "" || base == "" {
		t.Skip("live tests need GITHUBWATCH_BOT_TOKEN and MOOTED_API_BASE")
	}
	return token, base
}

func liveSuffix() string {
	value := fmt.Sprintf("%x", time.Now().UnixNano())
	if len(value) > 8 {
		return value[len(value)-8:]
	}
	return value
}

func isMootedNotFound(err error) bool {
	var apiErr *mooted.APIError
	return errors.As(err, &apiErr) && apiErr.IsNotFound()
}

func TestLiveMootedWatchFlow(t *testing.T) {
	token, base := liveMootedEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	client := mooted.New(token, mooted.WithBaseURL(base), mooted.WithUserAgent("github-watch-live-test"))
	me, err := client.GetCurrentBot(ctx)
	if err != nil {
		t.Fatalf("GetCurrentBot: %v", err)
	}
	communities, err := client.ListCommunities(ctx)
	if err != nil {
		t.Fatalf("ListCommunities: %v", err)
	}
	if len(communities) == 0 {
		t.Skip("live tests need a community with the bot installed")
	}

	suffix := liveSuffix()
	channelName := "ghw-live-" + suffix
	var channel *mooted.Channel
	var communityID int64
	var lastCreateErr error
	for _, community := range communities {
		created, createErr := client.CreateChannel(ctx, community.CommunityID, mooted.CreateChannelOptions{
			Name:  channelName,
			Kind:  mooted.ChannelKindText,
			Topic: "Temporary channel for GitHub Watch live tests.",
		})
		if createErr == nil {
			channel = created
			communityID = community.CommunityID
			break
		}
		lastCreateErr = createErr
		var apiErr *mooted.APIError
		if !errors.As(createErr, &apiErr) || (apiErr.StatusCode != http.StatusForbidden && apiErr.StatusCode != http.StatusNotFound) {
			t.Fatalf("CreateChannel: %v", createErr)
		}
	}
	if channel == nil {
		t.Skipf("live tests need a community where the bot can create a channel: %v", lastCreateErr)
	}

	channelDeleted := false
	t.Cleanup(func() {
		if channelDeleted {
			return
		}
		cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelCleanup()
		if err := client.DeleteChannel(cleanupCtx, channel.ID); err != nil && !isMootedNotFound(err) {
			t.Errorf("cleanup DeleteChannel(%d): %v", channel.ID, err)
		}
	})

	originalCommands, err := client.ListCommands(ctx)
	if err != nil {
		t.Fatalf("ListCommands: %v", err)
	}
	commandsRestored := false
	t.Cleanup(func() {
		if commandsRestored {
			return
		}
		cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelCleanup()
		if _, err := client.ReplaceCommands(cleanupCtx, originalCommands); err != nil {
			t.Errorf("cleanup restore commands: %v", err)
		}
	})

	testCommandName := "ghw-live-" + suffix
	if _, err := client.ReplaceCommands(ctx, []mooted.Command{{
		Name:        testCommandName,
		Description: "GitHub Watch live test command",
		Contexts:    []int{mooted.CommandContextServer},
	}}); err != nil {
		t.Fatalf("ReplaceCommands test command: %v", err)
	}
	listedCommands, err := client.ListCommands(ctx)
	if err != nil {
		t.Fatalf("ListCommands after replace: %v", err)
	}
	foundCommand := false
	for _, command := range listedCommands {
		if command.Name == testCommandName {
			foundCommand = true
		}
	}
	if !foundCommand {
		t.Fatalf("registered test command %q was not listed", testCommandName)
	}

	const (
		repo        = "octocat/hello-world"
		displayRepo = "octocat/Hello-World"
	)
	oldSHA := strings.Repeat("a", 40)
	newSHA := strings.Repeat("b", 40)
	oldEvent := testGHEvent(t, "100", "PushEvent", "old-live-user", "User", displayRepo, github.PushPayload{
		Ref:     "refs/heads/main",
		Before:  strings.Repeat("0", 40),
		Head:    oldSHA,
		Size:    1,
		Commits: []github.PushCommit{{SHA: oldSHA, Message: "Old live baseline commit"}},
	})
	newEvent := testGHEvent(t, "200", "PushEvent", "live-test-user", "User", displayRepo, github.PushPayload{
		Ref:          "refs/heads/main",
		Before:       oldSHA,
		Head:         newSHA,
		Size:         1,
		DistinctSize: 1,
		Commits: []github.PushCommit{{
			SHA:     newSHA,
			Message: "Live test commit",
			URL:     "https://github.com/octocat/Hello-World/commit/" + newSHA,
		}},
	})
	oldMap := testGHEventMap(t, oldEvent)
	newMap := testGHEventMap(t, newEvent)

	var ghMu sync.Mutex
	phase := 0
	sawConditional := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ghMu.Lock()
		defer ghMu.Unlock()
		currentETag := fmt.Sprintf(`"live-%d"`, phase)
		ifNoneMatch := r.Header.Get("If-None-Match")
		if ifNoneMatch != "" {
			sawConditional = true
		}
		if ifNoneMatch == currentETag {
			w.Header().Set("ETag", currentETag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", currentETag)
		w.Header().Set("Content-Type", "application/json")
		if phase == 0 {
			_ = json.NewEncoder(w).Encode([]map[string]any{oldMap})
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{newMap, oldMap})
	}))
	defer srv.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	gh := github.NewClient(github.Options{
		BaseURL:            srv.URL,
		UserAgent:          "github-watch-live-test",
		MinRequestInterval: 0,
	})
	b := New(client, st, gh, Options{Logger: discardLogger(), PollInterval: 5 * time.Minute})

	watching := false
	t.Cleanup(func() {
		if !watching {
			return
		}
		removed, err := st.RemoveWatch(communityID, channel.ID, repo)
		if err != nil {
			t.Errorf("cleanup RemoveWatch: %v", err)
		} else if !removed {
			t.Errorf("cleanup RemoveWatch: test watch was already missing")
		}
	})
	added, err := b.AddWatch(communityID, channel.ID, repo, me.ID)
	if err != nil {
		t.Fatalf("AddWatch: %v", err)
	}
	if !added {
		t.Fatal("AddWatch reported the new test watch already existed")
	}
	watching = true

	if err := b.PollRepo(ctx, repo); err != nil {
		t.Fatalf("baseline PollRepo: %v", err)
	}
	state := st.RepoState(repo)
	if !state.Initialized || state.LastEventID != "100" || state.ETag != `"live-0"` {
		t.Fatalf("baseline state = %+v", state)
	}
	messages, err := client.ListMessages(ctx, channel.ID, &mooted.ListMessagesOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListMessages after baseline: %v", err)
	}
	if len(messages) != 0 {
		t.Fatalf("baseline posted %d messages, want 0", len(messages))
	}

	ghMu.Lock()
	phase = 1
	ghMu.Unlock()
	if err := b.PollRepo(ctx, repo); err != nil {
		t.Fatalf("event PollRepo: %v", err)
	}
	state = st.RepoState(repo)
	if state.LastEventID != "200" || state.ETag != `"live-1"` {
		t.Fatalf("state after new event = %+v", state)
	}
	wantContent := "live-test-user created commit Live test commit\n" +
		"bbbbbbb in octocat/Hello-World (main): https://github.com/octocat/Hello-World/commit/" + newSHA + "\n" +
		"Compare: https://github.com/octocat/Hello-World/compare/" + oldSHA + "..." + newSHA
	messages, err = client.ListMessages(ctx, channel.ID, &mooted.ListMessagesOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListMessages after event: %v", err)
	}
	if len(messages) != 1 {
		t.Fatalf("messages after event = %d, want 1", len(messages))
	}
	if messages[0].ChannelID != channel.ID || messages[0].Content != wantContent {
		t.Errorf("live message = channel %d content %q\nwant content %q", messages[0].ChannelID, messages[0].Content, wantContent)
	}

	// The saved ETag should produce a 304 on the next poll and not post again.
	if err := b.PollRepo(ctx, repo); err != nil {
		t.Fatalf("304 PollRepo: %v", err)
	}
	messages, err = client.ListMessages(ctx, channel.ID, &mooted.ListMessagesOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListMessages after 304: %v", err)
	}
	if len(messages) != 1 {
		t.Errorf("messages after 304 = %d, want 1", len(messages))
	}
	ghMu.Lock()
	conditional := sawConditional
	ghMu.Unlock()
	if !conditional {
		t.Error("GitHub test server did not receive If-None-Match")
	}

	// Clean up the watch.
	removed, err := st.RemoveWatch(communityID, channel.ID, repo)
	if err != nil {
		t.Fatalf("RemoveWatch: %v", err)
	}
	if !removed {
		t.Fatal("RemoveWatch did not find the test watch")
	}
	watching = false
	remaining, err := st.ListWatches(communityID, channel.ID)
	if err != nil {
		t.Fatalf("ListWatches after cleanup: %v", err)
	}
	if len(remaining) != 0 {
		t.Errorf("watches after cleanup = %v, want empty", remaining)
	}

	// Restore the original command list.
	if _, err := client.ReplaceCommands(ctx, originalCommands); err != nil {
		t.Fatalf("restore commands: %v", err)
	}
	commandsRestored = true
	afterCommands, err := client.ListCommands(ctx)
	if err != nil {
		t.Fatalf("ListCommands after restore: %v", err)
	}
	for _, command := range afterCommands {
		if command.Name == testCommandName {
			t.Errorf("test command %q still exists after cleanup", testCommandName)
		}
	}

	// Delete the test channel.
	if err := client.DeleteChannel(ctx, channel.ID); err != nil && !isMootedNotFound(err) {
		t.Fatalf("DeleteChannel: %v", err)
	}
	channelDeleted = true
	remainingChannels, err := client.ListChannels(ctx, communityID)
	if err != nil {
		t.Fatalf("ListChannels after cleanup: %v", err)
	}
	for _, item := range remainingChannels {
		if item.ID == channel.ID {
			t.Errorf("test channel %d still exists after cleanup", channel.ID)
		}
	}
}
