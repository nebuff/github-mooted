package bot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"

	"github.com/nebuff/mooted-go"

	"github.com/nebuff/github-watch/internal/github"
)

type sentCall struct {
	channelID int64
	opts      mooted.MessageOptions
}

type replyCall struct {
	interactionID string
	opts          mooted.ReplyOptions
}

type modalCall struct {
	interactionID string
	modal         mooted.Modal
}

type fakeAPI struct {
	mu              sync.Mutex
	channels        map[int64]*mooted.Channel
	sent            []sentCall
	sentByKey       map[string]*mooted.Message
	failSends       map[int64]int
	nextID          int64
	replies         []replyCall
	modals          []modalCall
	getChannelCalls int
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{
		channels:  make(map[int64]*mooted.Channel),
		sentByKey: make(map[string]*mooted.Message),
		failSends: make(map[int64]int),
		nextID:    400,
	}
}

func (f *fakeAPI) GetChannel(_ context.Context, channelID int64) (*mooted.Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getChannelCalls++
	channel, ok := f.channels[channelID]
	if !ok {
		return nil, &mooted.APIError{StatusCode: 404, Code: "NOT_FOUND", Message: "Channel not found"}
	}
	copy := *channel
	return &copy, nil
}

func (f *fakeAPI) SendMessage(_ context.Context, channelID int64, opts mooted.MessageOptions) (*mooted.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if remaining := f.failSends[channelID]; remaining > 0 {
		f.failSends[channelID] = remaining - 1
		return nil, errors.New("temporary send failure")
	}
	if opts.IdempotencyKey != "" {
		if existing, ok := f.sentByKey[opts.IdempotencyKey]; ok {
			copy := *existing
			return &copy, nil
		}
	}
	f.nextID++
	message := &mooted.Message{ID: f.nextID, ChannelID: channelID, Content: opts.Content}
	f.sent = append(f.sent, sentCall{channelID: channelID, opts: opts})
	if opts.IdempotencyKey != "" {
		f.sentByKey[opts.IdempotencyKey] = message
	}
	copy := *message
	return &copy, nil
}

func (f *fakeAPI) ReplyToInteraction(_ context.Context, interactionID string, opts mooted.ReplyOptions) (*mooted.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, replyCall{interactionID: interactionID, opts: opts})
	f.nextID++
	return &mooted.Message{ID: f.nextID, Content: opts.Content, Ephemeral: opts.Ephemeral}, nil
}

func (f *fakeAPI) RespondWithModal(_ context.Context, interactionID string, modal mooted.Modal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.modals = append(f.modals, modalCall{interactionID: interactionID, modal: modal})
	return nil
}

func (f *fakeAPI) sentSnapshot() []sentCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentCall(nil), f.sent...)
}

func (f *fakeAPI) replySnapshot() []replyCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]replyCall(nil), f.replies...)
}

func (f *fakeAPI) modalSnapshot() []modalCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]modalCall(nil), f.modals...)
}

func (f *fakeAPI) getChannelCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getChannelCalls
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func testGHEvent(t *testing.T, id, kind, login, actorType, repo string, payload any) github.Event {
	t.Helper()
	if actorType == "" {
		actorType = "User"
	}
	raw := json.RawMessage(`{}`)
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		raw = data
	}
	return github.Event{
		ID:      id,
		Type:    kind,
		Actor:   github.Actor{Login: login, Type: actorType},
		Repo:    github.Repo{Name: repo},
		Payload: raw,
	}
}

func testGHEventMap(t *testing.T, event github.Event) map[string]any {
	t.Helper()
	return map[string]any{
		"id":      event.ID,
		"type":    event.Type,
		"actor":   map[string]any{"login": event.Actor.Login, "type": event.Actor.Type},
		"repo":    map[string]any{"name": event.Repo.Name},
		"payload": json.RawMessage(event.Payload),
	}
}
