package bot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nebuff/mooted-go"

	"github.com/nebuff/github-watch/internal/github"
	"github.com/nebuff/github-watch/internal/store"
)

const (
	// MinPollInterval is the shortest allowed delay between polls of one repo.
	MinPollInterval = 60 * time.Second
	// DefaultPollInterval is used when no GitHub authentication is configured.
	DefaultPollInterval = 5 * time.Minute

	maxEventPages = 10
	pollTick      = 2 * time.Second
	maxBackoff    = 24 * time.Hour
)

// RunPoller polls due repositories until ctx ends. Poll errors are logged and
// retried with backoff; they do not stop the loop.
func (b *Bot) RunPoller(ctx context.Context) {
	ticker := time.NewTicker(pollTick)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return
		}
		now := b.now()
		repo, due, ok := b.nextDue(now)
		if ok && !due.After(now) {
			if err := b.PollRepo(ctx, repo); err != nil {
				if ctx.Err() != nil {
					return
				}
				// A store write failure leaves the repo due; pause briefly so
				// the loop cannot spin.
				select {
				case <-ctx.Done():
					return
				case <-time.After(pollTick):
				}
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// PollRepo fetches new events for one repository and posts them to every
// channel that watches it. The saved cursor advances only after all posts for
// the poll succeed.
func (b *Bot) PollRepo(ctx context.Context, repo string) error {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if len(b.store.ChannelsForRepo(repo)) == 0 {
		return nil
	}
	state := b.store.RepoState(repo)
	batch, err := b.fetchNewEvents(ctx, repo, state)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		failures, backoff, until := b.recordFailure(repo, err)
		attrs := []any{
			"repo", repo,
			"failure", failures,
			"backoff", backoff.Round(time.Second).String(),
			"until", until.UTC().Format(time.RFC3339),
			"err", err,
		}
		var rateErr *github.RateLimitError
		if errors.As(err, &rateErr) && rateErr.RateLimited {
			attrs = append(attrs, "status", rateErr.StatusCode)
			b.log.Warn("GitHub rate limit; backing off", attrs...)
		} else {
			b.log.Warn("GitHub poll failed; backing off", attrs...)
		}
		return err
	}

	if batch.notModified {
		if err := b.store.RecordPollSuccess(repo, store.PollUpdate{PolledAt: b.now(), ETag: batch.etag}); err != nil {
			b.log.Error("save poll state failed", "repo", repo, "err", err)
			return err
		}
		return nil
	}

	if !state.Initialized {
		update := store.PollUpdate{
			PolledAt:    b.now(),
			ETag:        batch.etag,
			Initialized: true,
			Advance:     true,
			EventID:     batch.newestID,
		}
		if err := b.store.RecordPollSuccess(repo, update); err != nil {
			b.log.Error("save poll baseline failed", "repo", repo, "err", err)
			return err
		}
		b.log.Info("tracking repository", "repo", repo, "latest_event", batch.newestID)
		return nil
	}

	for i := len(batch.events) - 1; i >= 0; i-- {
		event := batch.events[i]
		content, ok := FormatEvent(event, repo)
		if !ok {
			b.log.Debug("skipped GitHub event", "repo", repo, "event", event.ID, "type", event.Type)
			continue
		}
		channels := b.store.ChannelsForRepo(repo)
		if len(channels) == 0 {
			return nil
		}
		for _, channelID := range channels {
			if err := b.postEvent(ctx, channelID, repo, event.ID, content); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				failures, backoff, until := b.recordFailure(repo, err)
				b.log.Error("GitHub event post failed; backing off",
					"repo", repo,
					"event", event.ID,
					"channel", channelID,
					"failure", failures,
					"backoff", backoff.Round(time.Second).String(),
					"until", until.UTC().Format(time.RFC3339),
					"err", err,
				)
				return fmt.Errorf("post %s event %s to channel %d: %w", repo, event.ID, channelID, err)
			}
			b.log.Info("posted GitHub event", "repo", repo, "event", event.ID, "type", event.Type, "channel", channelID)
		}
	}

	update := store.PollUpdate{PolledAt: b.now(), ETag: batch.etag}
	if len(batch.events) > 0 && batch.newestID != "" {
		update.Advance = true
		update.EventID = batch.newestID
	}
	if err := b.store.RecordPollSuccess(repo, update); err != nil {
		b.log.Error("save poll cursor failed", "repo", repo, "err", err)
		return err
	}
	return nil
}

type pollBatch struct {
	notModified bool
	etag        string
	events      []github.Event // unseen events, newest first
	newestID    string
}

func (b *Bot) fetchNewEvents(ctx context.Context, repo string, state store.RepoState) (*pollBatch, error) {
	fetched, err := b.gh.FetchEvents(ctx, repo, state.ETag, 1)
	if err != nil {
		return nil, err
	}
	if fetched.NotModified {
		return &pollBatch{notModified: true, etag: fetched.ETag}, nil
	}
	if len(fetched.Events) == 0 {
		return &pollBatch{etag: fetched.ETag}, nil
	}
	newestID := fetched.Events[0].ID
	if !state.Initialized {
		return &pollBatch{etag: fetched.ETag, newestID: newestID}, nil
	}

	cursor := state.LastEventID
	var collected []github.Event
	seen := make(map[string]bool)
	found := false
	current := fetched
	pagesFetched := 1
	for {
		for _, event := range current.Events {
			if cursor != "" && event.ID == cursor {
				found = true
				break
			}
			if event.ID != "" && seen[event.ID] {
				continue
			}
			seen[event.ID] = true
			collected = append(collected, event)
		}
		if found || len(current.Events) < github.PerPage {
			break
		}
		if pagesFetched >= maxEventPages {
			return nil, fmt.Errorf("github: more than %d new events for %s; retrying later", maxEventPages*github.PerPage, repo)
		}
		pagesFetched++
		next, err := b.gh.FetchEvents(ctx, repo, "", pagesFetched)
		if err != nil {
			return nil, err
		}
		if next.NotModified {
			return nil, fmt.Errorf("github: unexpected 304 on page %d for %s", pagesFetched, repo)
		}
		if len(next.Events) == 0 {
			break
		}
		current = next
	}
	return &pollBatch{etag: fetched.ETag, events: collected, newestID: newestID}, nil
}

func (b *Bot) postEvent(ctx context.Context, channelID int64, repo, eventID, content string) error {
	_, err := b.api.SendMessage(ctx, channelID, mooted.MessageOptions{
		Content:         content,
		AllowedMentions: mooted.NoMentions(),
		IdempotencyKey:  idempotencyKey(repo, eventID, channelID),
	})
	return err
}

func idempotencyKey(repo, eventID string, channelID int64) string {
	sum := sha256.Sum256([]byte(repo + "\x00" + eventID + "\x00" + strconv.FormatInt(channelID, 10)))
	return "ghw-" + hex.EncodeToString(sum[:20])
}

func (b *Bot) nextDue(now time.Time) (string, time.Time, bool) {
	repos := b.store.WatchedRepos()
	var chosen string
	var earliest time.Time
	found := false
	for _, repo := range repos {
		state := b.store.RepoState(repo)
		due := state.LastPolledAt.Add(b.pollInterval)
		if state.LastPolledAt.IsZero() {
			due = time.Time{}
		}
		if state.BackoffUntil.After(due) {
			due = state.BackoffUntil
		}
		if !due.After(now) {
			return repo, due, true
		}
		if !found || due.Before(earliest) {
			chosen = repo
			earliest = due
			found = true
		}
	}
	return chosen, earliest, found
}

func (b *Bot) recordFailure(repo string, err error) (int, time.Duration, time.Time) {
	now := b.now()
	failures := b.store.RepoState(repo).FailureCount + 1
	backoff := failureBackoff(err, failures, now)
	until := now.Add(backoff)
	if saveErr := b.store.RecordPollFailure(repo, now, until); saveErr != nil {
		b.log.Error("save poll backoff failed", "repo", repo, "err", saveErr)
	}
	return failures, backoff, until
}

func failureBackoff(err error, failures int, now time.Time) time.Duration {
	if failures < 1 {
		failures = 1
	}
	var rateErr *github.RateLimitError
	if errors.As(err, &rateErr) {
		if rateErr.RetryAfter > 0 {
			return capDuration(rateErr.RetryAfter, maxBackoff)
		}
		if rateErr.HasRemaining && rateErr.Remaining == 0 && !rateErr.ResetAt.IsZero() {
			if wait := rateErr.ResetAt.Sub(now); wait > 0 {
				return capDuration(wait+time.Second, maxBackoff)
			}
		}
		return expBackoff(time.Minute, failures, time.Hour)
	}
	var httpErr *github.HTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.StatusCode {
		case http.StatusNotFound:
			return expBackoff(15*time.Minute, failures, 2*time.Hour)
		case http.StatusUnauthorized, http.StatusForbidden:
			return expBackoff(5*time.Minute, failures, time.Hour)
		default:
			return expBackoff(time.Minute, failures, 30*time.Minute)
		}
	}
	var apiErr *mooted.APIError
	if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
		return capDuration(apiErr.RetryAfter, maxBackoff)
	}
	return expBackoff(time.Minute, failures, 30*time.Minute)
}

func expBackoff(base time.Duration, failures int, limit time.Duration) time.Duration {
	if failures < 1 {
		failures = 1
	}
	delay := base
	for i := 1; i < failures; i++ {
		if delay >= limit/2 {
			return limit
		}
		delay *= 2
	}
	if delay > limit {
		return limit
	}
	return delay
}

func capDuration(d, limit time.Duration) time.Duration {
	if d > limit {
		return limit
	}
	if d < 0 {
		return 0
	}
	return d
}
