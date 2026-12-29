// Package store keeps watches and poll cursors in a small JSON file.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	schemaVersion = 1
	fileName      = "githubwatch.json"
)

// Watch links one repository to one Mooted channel in a community.
type Watch struct {
	CommunityID int64     `json:"community_id"`
	ChannelID   int64     `json:"channel_id"`
	Repo        string    `json:"repo"`
	AddedBy     int64     `json:"added_by,omitempty"`
	AddedAt     time.Time `json:"added_at,omitzero"`
}

// RepoState is the saved polling state for one repository.
type RepoState struct {
	Initialized  bool      `json:"initialized,omitempty"`
	LastEventID  string    `json:"last_event_id,omitempty"`
	ETag         string    `json:"etag,omitempty"`
	LastPolledAt time.Time `json:"last_polled_at,omitzero"`
	BackoffUntil time.Time `json:"backoff_until,omitzero"`
	FailureCount int       `json:"failure_count,omitempty"`
}

// PollUpdate describes a successful poll result.
type PollUpdate struct {
	// PolledAt is when the poll finished.
	PolledAt time.Time
	// ETag replaces the saved ETag when it is not empty.
	ETag string
	// Initialized marks the repository baseline as established.
	Initialized bool
	// Advance replaces LastEventID with EventID. EventID may be empty when a
	// baseline poll found no events.
	Advance bool
	EventID string
}

type snapshot struct {
	Version int                  `json:"version"`
	Watches []Watch              `json:"watches"`
	Repos   map[string]RepoState `json:"repos"`
}

// Store is a concurrency-safe JSON file store.
type Store struct {
	mu      sync.RWMutex
	path    string
	watches []Watch
	repos   map[string]RepoState
}

// Open loads the store in dataDir. It creates the directory and starts empty
// when no data file exists yet.
func Open(dataDir string) (*Store, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, errors.New("store: data directory is empty")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("store: create data directory: %w", err)
	}
	s := &Store{
		path:  filepath.Join(dataDir, fileName),
		repos: make(map[string]RepoState),
	}

	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: read %s: %w", s.path, err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, fmt.Errorf("store: %s is empty", s.path)
	}

	var snap snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, fmt.Errorf("store: parse %s: %w", s.path, err)
	}
	if snap.Version != 0 && snap.Version != schemaVersion {
		return nil, fmt.Errorf("store: unsupported data version %d", snap.Version)
	}

	seen := make(map[string]bool, len(snap.Watches))
	for _, watch := range snap.Watches {
		watch.Repo = normalizeRepo(watch.Repo)
		if watch.CommunityID <= 0 || watch.ChannelID <= 0 || !validRepo(watch.Repo) {
			return nil, fmt.Errorf("store: invalid watch in %s", s.path)
		}
		key := watchKey(watch.CommunityID, watch.ChannelID, watch.Repo)
		if seen[key] {
			continue
		}
		seen[key] = true
		s.watches = append(s.watches, watch)
	}
	sortWatches(s.watches)

	for repo, state := range snap.Repos {
		repo = normalizeRepo(repo)
		if !validRepo(repo) {
			return nil, fmt.Errorf("store: invalid repository state in %s", s.path)
		}
		if state.FailureCount < 0 {
			state.FailureCount = 0
		}
		s.repos[repo] = state
	}
	for _, watch := range s.watches {
		if _, ok := s.repos[watch.Repo]; !ok {
			s.repos[watch.Repo] = RepoState{}
		}
	}
	return s, nil
}

// AddWatch adds a repository watch and reports whether it was new. The repo
// name is stored in lowercase so lookups ignore case.
func (s *Store) AddWatch(communityID, channelID int64, repo string, addedBy int64) (bool, error) {
	repo = normalizeRepo(repo)
	if communityID <= 0 || channelID <= 0 || !validRepo(repo) {
		return false, errors.New("store: invalid watch")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, watch := range s.watches {
		if watch.CommunityID == communityID && watch.ChannelID == channelID && watch.Repo == repo {
			return false, nil
		}
	}

	watches, repos := s.cloneLocked()
	watches = append(watches, Watch{
		CommunityID: communityID,
		ChannelID:   channelID,
		Repo:        repo,
		AddedBy:     addedBy,
		AddedAt:     time.Now().UTC(),
	})
	if _, ok := repos[repo]; !ok {
		repos[repo] = RepoState{}
	}
	if err := s.commitLocked(watches, repos); err != nil {
		return false, err
	}
	return true, nil
}

// RemoveWatch removes one repository watch and reports whether it existed.
func (s *Store) RemoveWatch(communityID, channelID int64, repo string) (bool, error) {
	repo = normalizeRepo(repo)
	if communityID <= 0 || channelID <= 0 || !validRepo(repo) {
		return false, errors.New("store: invalid watch")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	idx := -1
	for i, watch := range s.watches {
		if watch.CommunityID == communityID && watch.ChannelID == channelID && watch.Repo == repo {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false, nil
	}

	watches, repos := s.cloneLocked()
	watches = append(watches[:idx], watches[idx+1:]...)
	// Repo state is kept after the last unwatch. That keeps the event cursor
	// if the repository is watched again, and avoids a remove/add race.
	if err := s.commitLocked(watches, repos); err != nil {
		return false, err
	}
	return true, nil
}

// ListWatches returns the sorted repositories watched by one channel.
func (s *Store) ListWatches(communityID, channelID int64) ([]string, error) {
	if communityID <= 0 || channelID <= 0 {
		return nil, errors.New("store: invalid channel")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	repos := make([]string, 0)
	for _, watch := range s.watches {
		if watch.CommunityID == communityID && watch.ChannelID == channelID {
			repos = append(repos, watch.Repo)
		}
	}
	sort.Strings(repos)
	return repos, nil
}

// WatchedRepos returns the sorted unique repositories that have at least one
// watch.
func (s *Store) WatchedRepos() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	unique := make(map[string]bool)
	for _, watch := range s.watches {
		unique[watch.Repo] = true
	}
	repos := make([]string, 0, len(unique))
	for repo := range unique {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	return repos
}

// ChannelsForRepo returns the sorted unique channel IDs that watch repo.
func (s *Store) ChannelsForRepo(repo string) []int64 {
	repo = normalizeRepo(repo)
	s.mu.RLock()
	defer s.mu.RUnlock()

	unique := make(map[int64]bool)
	for _, watch := range s.watches {
		if watch.Repo == repo {
			unique[watch.ChannelID] = true
		}
	}
	channels := make([]int64, 0, len(unique))
	for channelID := range unique {
		channels = append(channels, channelID)
	}
	sort.Slice(channels, func(i, j int) bool { return channels[i] < channels[j] })
	return channels
}

// RepoState returns the saved polling state for repo.
func (s *Store) RepoState(repo string) RepoState {
	repo = normalizeRepo(repo)
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.repos[repo]
}

// RecordPollSuccess saves a successful poll without changing the event cursor
// unless update.Advance is true.
func (s *Store) RecordPollSuccess(repo string, update PollUpdate) error {
	repo = normalizeRepo(repo)
	if !validRepo(repo) {
		return errors.New("store: invalid repository")
	}
	if update.PolledAt.IsZero() {
		update.PolledAt = time.Now()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	watches, repos := s.cloneLocked()
	state := repos[repo]
	if update.ETag != "" {
		state.ETag = update.ETag
	}
	if update.Initialized {
		state.Initialized = true
	}
	if update.Advance {
		state.LastEventID = update.EventID
	}
	state.LastPolledAt = update.PolledAt.UTC()
	state.BackoffUntil = time.Time{}
	state.FailureCount = 0
	repos[repo] = state
	return s.commitLocked(watches, repos)
}

// RecordPollFailure saves retry metadata while keeping the event cursor, ETag
// and baseline marker unchanged.
func (s *Store) RecordPollFailure(repo string, at, backoffUntil time.Time) error {
	repo = normalizeRepo(repo)
	if !validRepo(repo) {
		return errors.New("store: invalid repository")
	}
	if at.IsZero() {
		at = time.Now()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	watches, repos := s.cloneLocked()
	state := repos[repo]
	state.LastPolledAt = at.UTC()
	state.BackoffUntil = backoffUntil.UTC()
	state.FailureCount++
	repos[repo] = state
	return s.commitLocked(watches, repos)
}

func (s *Store) cloneLocked() ([]Watch, map[string]RepoState) {
	watches := append([]Watch(nil), s.watches...)
	repos := make(map[string]RepoState, len(s.repos))
	for repo, state := range s.repos {
		repos[repo] = state
	}
	return watches, repos
}

func (s *Store) commitLocked(watches []Watch, repos map[string]RepoState) error {
	sortWatches(watches)
	snap := snapshot{
		Version: schemaVersion,
		Watches: watches,
		Repos:   repos,
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return fmt.Errorf("store: encode data: %w", err)
	}
	data = append(data, '\n')

	tmpPath := s.path + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("store: open temp file: %w", err)
	}
	removeTemp := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := f.Write(data); err != nil {
		removeTemp()
		return fmt.Errorf("store: write temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		removeTemp()
		return fmt.Errorf("store: sync temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("store: close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("store: replace data file: %w", err)
	}
	if dir, err := os.Open(filepath.Dir(s.path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	s.watches = watches
	s.repos = repos
	return nil
}

func normalizeRepo(repo string) string {
	return strings.ToLower(strings.TrimSpace(repo))
}

func validRepo(repo string) bool {
	if strings.ContainsAny(repo, " \t\r\n") {
		return false
	}
	parts := strings.Split(repo, "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] != ""
}

func watchKey(communityID, channelID int64, repo string) string {
	return fmt.Sprintf("%d/%d/%s", communityID, channelID, repo)
}

func sortWatches(watches []Watch) {
	sort.Slice(watches, func(i, j int) bool {
		if watches[i].CommunityID != watches[j].CommunityID {
			return watches[i].CommunityID < watches[j].CommunityID
		}
		if watches[i].ChannelID != watches[j].ChannelID {
			return watches[i].ChannelID < watches[j].ChannelID
		}
		return watches[i].Repo < watches[j].Repo
	})
}
