package store

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func openTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open(%q): %v", dir, err)
	}
	return s
}

func TestStoreWatchLifecycle(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)

	if repos := s.WatchedRepos(); len(repos) != 0 {
		t.Fatalf("new store Repos = %v, want empty", repos)
	}
	added, err := s.AddWatch(42, 100, "OctoCat/Hello-World", 7)
	if err != nil || !added {
		t.Fatalf("AddWatch new = %v, %v; want true, nil", added, err)
	}
	added, err = s.AddWatch(42, 100, "octocat/hello-world", 7)
	if err != nil || added {
		t.Fatalf("AddWatch duplicate = %v, %v; want false, nil", added, err)
	}
	for _, watch := range []struct {
		communityID int64
		channelID   int64
		repo        string
	}{
		{42, 200, "octocat/hello-world"},
		{42, 100, "golang/go"},
		{43, 100, "golang/go"},
	} {
		added, err = s.AddWatch(watch.communityID, watch.channelID, watch.repo, 8)
		if err != nil || !added {
			t.Fatalf("AddWatch(%+v) = %v, %v; want true, nil", watch, added, err)
		}
	}
	if _, err := s.AddWatch(0, 100, "golang/go", 7); err == nil {
		t.Error("AddWatch accepted community ID 0")
	}
	if _, err := s.AddWatch(42, 100, "not-a-repo", 7); err == nil {
		t.Error("AddWatch accepted an invalid repository")
	}

	watches, err := s.ListWatches(42, 100)
	if err != nil {
		t.Fatalf("ListWatches: %v", err)
	}
	want := []string{"golang/go", "octocat/hello-world"}
	if !reflect.DeepEqual(watches, want) {
		t.Errorf("ListWatches = %v, want %v", watches, want)
	}
	if channels := s.ChannelsForRepo("OCTOCAT/hello-world"); !reflect.DeepEqual(channels, []int64{100, 200}) {
		t.Errorf("ChannelsForRepo = %v, want [100 200]", channels)
	}
	if repos := s.WatchedRepos(); !reflect.DeepEqual(repos, []string{"golang/go", "octocat/hello-world"}) {
		t.Errorf("WatchedRepos = %v", repos)
	}

	removed, err := s.RemoveWatch(42, 100, "octocat/hello-world")
	if err != nil || !removed {
		t.Fatalf("RemoveWatch = %v, %v; want true, nil", removed, err)
	}
	removed, err = s.RemoveWatch(42, 100, "octocat/hello-world")
	if err != nil || removed {
		t.Fatalf("RemoveWatch missing = %v, %v; want false, nil", removed, err)
	}
	if channels := s.ChannelsForRepo("octocat/hello-world"); !reflect.DeepEqual(channels, []int64{200}) {
		t.Errorf("ChannelsForRepo after remove = %v, want [200]", channels)
	}

	reopened := openTestStore(t, dir)
	watches, err = reopened.ListWatches(42, 100)
	if err != nil {
		t.Fatalf("reopened ListWatches: %v", err)
	}
	if !reflect.DeepEqual(watches, []string{"golang/go"}) {
		t.Errorf("reopened ListWatches = %v, want [golang/go]", watches)
	}
	watches, err = reopened.ListWatches(43, 100)
	if err != nil {
		t.Fatalf("reopened ListWatches other community: %v", err)
	}
	if !reflect.DeepEqual(watches, []string{"golang/go"}) {
		t.Errorf("reopened other community ListWatches = %v", watches)
	}
}

func TestStorePersistsCursorAndBackoff(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	const repo = "octocat/hello-world"
	if _, err := s.AddWatch(42, 100, repo, 7); err != nil {
		t.Fatal(err)
	}

	baselineAt := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	if err := s.RecordPollSuccess(repo, PollUpdate{
		PolledAt:    baselineAt,
		ETag:        `"v1"`,
		Initialized: true,
		Advance:     true,
		EventID:     "100",
	}); err != nil {
		t.Fatalf("RecordPollSuccess baseline: %v", err)
	}
	state := s.RepoState(repo)
	if !state.Initialized || state.LastEventID != "100" || state.ETag != `"v1"` || !state.LastPolledAt.Equal(baselineAt) || state.FailureCount != 0 || !state.BackoffUntil.IsZero() {
		t.Fatalf("baseline state = %+v", state)
	}

	// A 304-style update with no new ETag and no cursor advance keeps both.
	if err := s.RecordPollSuccess(repo, PollUpdate{PolledAt: baselineAt.Add(time.Minute)}); err != nil {
		t.Fatalf("RecordPollSuccess 304: %v", err)
	}
	state = s.RepoState(repo)
	if state.LastEventID != "100" || state.ETag != `"v1"` {
		t.Fatalf("state after 304-style update = %+v", state)
	}

	if err := s.RecordPollSuccess(repo, PollUpdate{
		PolledAt: baselineAt.Add(2 * time.Minute),
		ETag:     `"v2"`,
		Advance:  true,
		EventID:  "105",
	}); err != nil {
		t.Fatalf("RecordPollSuccess new event: %v", err)
	}
	failAt := baselineAt.Add(3 * time.Minute)
	until := failAt.Add(10 * time.Minute)
	if err := s.RecordPollFailure(repo, failAt, until); err != nil {
		t.Fatalf("RecordPollFailure: %v", err)
	}
	state = s.RepoState(repo)
	if !state.Initialized || state.LastEventID != "105" || state.ETag != `"v2"` {
		t.Errorf("failure changed cursor fields: %+v", state)
	}
	if state.FailureCount != 1 || !state.LastPolledAt.Equal(failAt) || !state.BackoffUntil.Equal(until) {
		t.Errorf("failure metadata = %+v", state)
	}

	reopened := openTestStore(t, dir)
	state = reopened.RepoState(repo)
	if !state.Initialized || state.LastEventID != "105" || state.ETag != `"v2"` || state.FailureCount != 1 || !state.LastPolledAt.Equal(failAt) || !state.BackoffUntil.Equal(until) {
		t.Errorf("reopened state = %+v", state)
	}
	info, err := os.Stat(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("data file permissions = %o, want 600", perm)
	}

	if err := reopened.RecordPollSuccess(repo, PollUpdate{
		PolledAt: failAt.Add(11 * time.Minute),
		ETag:     `"v3"`,
		Advance:  true,
		EventID:  "110",
	}); err != nil {
		t.Fatalf("RecordPollSuccess recovery: %v", err)
	}
	state = reopened.RepoState(repo)
	if state.LastEventID != "110" || state.ETag != `"v3"` || state.FailureCount != 0 || !state.BackoffUntil.IsZero() {
		t.Errorf("recovered state = %+v", state)
	}
}

func TestStoreBaselineWithNoEvents(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	const repo = "octocat/empty"
	if _, err := s.AddWatch(42, 100, repo, 7); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)
	if err := s.RecordPollSuccess(repo, PollUpdate{
		PolledAt:    at,
		ETag:        `"empty"`,
		Initialized: true,
		Advance:     true,
		EventID:     "",
	}); err != nil {
		t.Fatal(err)
	}
	state := openTestStore(t, dir).RepoState(repo)
	if !state.Initialized || state.LastEventID != "" || state.ETag != `"empty"` {
		t.Fatalf("empty baseline state = %+v", state)
	}
}

func TestStoreRetainsStateAfterUnwatch(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	const repo = "golang/go"
	if _, err := s.AddWatch(42, 100, repo, 7); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	if err := s.RecordPollSuccess(repo, PollUpdate{PolledAt: at, ETag: `"v1"`, Initialized: true, Advance: true, EventID: "77"}); err != nil {
		t.Fatal(err)
	}
	if removed, err := s.RemoveWatch(42, 100, repo); err != nil || !removed {
		t.Fatalf("RemoveWatch = %v, %v", removed, err)
	}
	if state := s.RepoState(repo); state.LastEventID != "77" || state.ETag != `"v1"` || !state.Initialized {
		t.Errorf("state after last unwatch = %+v", state)
	}
	if repos := s.WatchedRepos(); len(repos) != 0 {
		t.Errorf("WatchedRepos after unwatch = %v, want empty", repos)
	}
	if added, err := s.AddWatch(42, 200, repo, 7); err != nil || !added {
		t.Fatalf("AddWatch again = %v, %v", added, err)
	}
	if state := s.RepoState(repo); state.LastEventID != "77" {
		t.Errorf("cursor after rewatch = %q, want 77", state.LastEventID)
	}
}

func TestStoreRejectsCorruptFileWithoutOverwrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, fileName)
	corrupt := []byte("{broken")
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("Open succeeded with corrupt data")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(corrupt) {
		t.Errorf("corrupt file was overwritten: %q", after)
	}
}
