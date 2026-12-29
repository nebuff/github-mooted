// Package bot contains GitHub Watch commands, event formatting and polling.
package bot

import (
	"context"
	"log/slog"
	"time"

	"github.com/nebuff/mooted-go"

	"github.com/nebuff/github-watch/internal/github"
	"github.com/nebuff/github-watch/internal/store"
)

// API is the part of the Mooted client that GitHub Watch uses.
type API interface {
	GetChannel(ctx context.Context, channelID int64) (*mooted.Channel, error)
	SendMessage(ctx context.Context, channelID int64, opts mooted.MessageOptions) (*mooted.Message, error)
	ReplyToInteraction(ctx context.Context, interactionID string, opts mooted.ReplyOptions) (*mooted.Message, error)
	RespondWithModal(ctx context.Context, interactionID string, modal mooted.Modal) error
}

// GitHubAPI is the part of the GitHub client that the bot uses.
type GitHubAPI interface {
	FetchEvents(ctx context.Context, repo, etag string, page int) (*github.Page, error)
	CheckRepo(ctx context.Context, repo string) error
	AppInstallURL(ctx context.Context) (string, error)
}

// Options configures a Bot.
type Options struct {
	// Logger receives operational logs. Nil uses slog.Default.
	Logger *slog.Logger
	// PollInterval is the normal delay between polls of one repository. It is
	// raised to MinPollInterval when lower.
	PollInterval time.Duration
	// Now overrides the clock. It is used by tests.
	Now func() time.Time
}

// Bot handles Mooted interactions and polls GitHub for watched repositories.
type Bot struct {
	api          API
	store        *store.Store
	gh           GitHubAPI
	log          *slog.Logger
	pollInterval time.Duration
	now          func() time.Time
}

// New creates a Bot.
func New(api API, st *store.Store, gh GitHubAPI, opts Options) *Bot {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	interval := opts.PollInterval
	if interval <= 0 {
		interval = DefaultPollInterval
	}
	if interval < MinPollInterval {
		interval = MinPollInterval
	}
	return &Bot{
		api:          api,
		store:        st,
		gh:           gh,
		log:          logger,
		pollInterval: interval,
		now:          now,
	}
}

// AddWatch stores a repository watch and reports whether it was new. The
// poller picks up the repository on its next cycle.
func (b *Bot) AddWatch(communityID, channelID int64, repo string, addedBy int64) (bool, error) {
	return b.store.AddWatch(communityID, channelID, repo, addedBy)
}
