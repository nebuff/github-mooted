package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/nebuff/mooted-go"

	"github.com/nebuff/github-watch/internal/github"
	"github.com/nebuff/github-watch/internal/store"
)

type fakeWatchGitHub struct {
	checkErr        error
	installURL      string
	installErr      error
	checkedRepos    []string
	installURLCalls int
}

func (f *fakeWatchGitHub) FetchEvents(context.Context, string, string, int) (*github.Page, error) {
	return nil, errors.New("unexpected FetchEvents call")
}

func (f *fakeWatchGitHub) CheckRepo(_ context.Context, repo string) error {
	f.checkedRepos = append(f.checkedRepos, repo)
	return f.checkErr
}

func (f *fakeWatchGitHub) AppInstallURL(context.Context) (string, error) {
	f.installURLCalls++
	return f.installURL, f.installErr
}

func addCommandTestChannels(api *fakeAPI) {
	api.channels[100] = &mooted.Channel{ID: 100, CommunityID: 42, Name: "general", Kind: mooted.ChannelKindText}
	api.channels[200] = &mooted.Channel{ID: 200, CommunityID: 42, Name: "releases", Kind: mooted.ChannelKindText}
	api.channels[300] = &mooted.Channel{ID: 300, CommunityID: 99, Name: "other", Kind: mooted.ChannelKindText}
	api.channels[400] = &mooted.Channel{ID: 400, CommunityID: 42, Name: "voice", Kind: mooted.ChannelKindVoice}
}

func newCommandTestBot(t *testing.T) (*Bot, *fakeAPI, *store.Store) {
	t.Helper()
	return newCommandTestBotWithGitHub(t, nil)
}

func newCommandTestBotWithGitHub(t *testing.T, gh GitHubAPI) (*Bot, *fakeAPI, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	api := newFakeAPI()
	addCommandTestChannels(api)
	b := New(api, st, gh, Options{Logger: discardLogger()})
	return b, api, st
}

func commandInteraction(name string, communityID, channelID int64, options map[string]any) *mooted.Interaction {
	return &mooted.Interaction{
		ID:          "int-cmd",
		Type:        mooted.InteractionApplicationCommand,
		CommunityID: mooted.Ptr(communityID),
		ChannelID:   channelID,
		UserID:      7,
		Name:        name,
		Options:     options,
	}
}

func lastReply(t *testing.T, api *fakeAPI) replyCall {
	t.Helper()
	replies := api.replySnapshot()
	if len(replies) == 0 {
		t.Fatal("no interaction reply was sent")
	}
	return replies[len(replies)-1]
}

func checkWatch(t *testing.T, st *store.Store, communityID, channelID int64, want []string) {
	t.Helper()
	got, err := st.ListWatches(communityID, channelID)
	if err != nil {
		t.Fatalf("ListWatches: %v", err)
	}
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("watches for %d/%d = %v, want %v", communityID, channelID, got, want)
	}
}

func TestCommandsDefinition(t *testing.T) {
	commands := Commands()
	var names []string
	for _, command := range commands {
		names = append(names, command.Name)
		if !reflect.DeepEqual(command.Contexts, []int{mooted.CommandContextServer}) {
			t.Errorf("%s contexts = %v, want server only", command.Name, command.Contexts)
		}
	}
	if want := []string{"watch", "unwatch", "watchlist", "help"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("command names = %v, want %v", names, want)
	}
	watch := commands[0]
	if len(watch.Options) != 2 {
		t.Fatalf("watch options = %+v, want 2", watch.Options)
	}
	if watch.Options[0].Name != "repository" || watch.Options[0].Type != mooted.CommandOptionString || !watch.Options[0].Required {
		t.Errorf("repository option = %+v", watch.Options[0])
	}
	if watch.Options[1].Name != "channel" || watch.Options[1].Type != mooted.CommandOptionChannel || watch.Options[1].Required {
		t.Errorf("channel option = %+v", watch.Options[1])
	}
	unwatch := commands[1]
	if len(unwatch.Options) != 1 || unwatch.Options[0].Name != "repository" || !unwatch.Options[0].Required {
		t.Errorf("unwatch options = %+v", unwatch.Options)
	}
}

func TestWatchCommandCurrentChannel(t *testing.T) {
	b, api, st := newCommandTestBot(t)
	interaction := commandInteraction("watch", 42, 100, map[string]any{"repository": "OctoCat/Hello-World"})
	if err := b.handleInteraction(context.Background(), interaction); err != nil {
		t.Fatalf("handleInteraction: %v", err)
	}
	reply := lastReply(t, api)
	want := "Watching octocat/hello-world in #general. New events will post there."
	if reply.opts.Content != want || !reply.opts.Ephemeral {
		t.Errorf("reply = %+v, want %q ephemeral", reply.opts, want)
	}
	if reply.opts.AllowedMentions == nil || reply.opts.AllowedMentions.Parse == nil || len(reply.opts.AllowedMentions.Parse) != 0 {
		t.Errorf("reply allowed mentions = %+v, want no mentions", reply.opts.AllowedMentions)
	}
	checkWatch(t, st, 42, 100, []string{"octocat/hello-world"})
	if calls := api.getChannelCallCount(); calls != 1 {
		t.Errorf("GetChannel calls = %d, want 1", calls)
	}

	// A second call is idempotent and reports the existing watch.
	interaction.ID = "int-cmd-2"
	if err := b.handleInteraction(context.Background(), interaction); err != nil {
		t.Fatalf("second handleInteraction: %v", err)
	}
	reply = lastReply(t, api)
	if want := "octocat/hello-world is already watched in #general."; reply.opts.Content != want {
		t.Errorf("duplicate reply = %q, want %q", reply.opts.Content, want)
	}
	checkWatch(t, st, 42, 100, []string{"octocat/hello-world"})
}

func TestWatchCommandExplicitAndResolvedChannel(t *testing.T) {
	b, api, st := newCommandTestBot(t)
	interaction := commandInteraction("watch", 42, 100, map[string]any{
		"repository": "golang/go",
		"channel":    json.Number("200"),
	})
	if err := b.handleInteraction(context.Background(), interaction); err != nil {
		t.Fatalf("handleInteraction: %v", err)
	}
	if reply := lastReply(t, api); reply.opts.Content != "Watching golang/go in #releases. New events will post there." {
		t.Errorf("reply = %q", reply.opts.Content)
	}
	checkWatch(t, st, 42, 100, nil)
	checkWatch(t, st, 42, 200, []string{"golang/go"})
	if calls := api.getChannelCallCount(); calls != 1 {
		t.Errorf("GetChannel calls = %d, want 1", calls)
	}

	// One repository can be watched in more than one channel.
	second := commandInteraction("watch", 42, 200, map[string]any{
		"repository": "golang/go",
		"channel":    json.Number("100"),
	})
	if err := b.handleInteraction(context.Background(), second); err != nil {
		t.Fatalf("second handleInteraction: %v", err)
	}
	checkWatch(t, st, 42, 100, []string{"golang/go"})
	checkWatch(t, st, 42, 200, []string{"golang/go"})
	if channels := st.ChannelsForRepo("golang/go"); !reflect.DeepEqual(channels, []int64{100, 200}) {
		t.Errorf("ChannelsForRepo = %v, want [100 200]", channels)
	}

	// A resolved channel avoids a channel lookup, and one channel can watch many repos.
	resolvedBot, resolvedAPI, resolvedStore := newCommandTestBot(t)
	resolved := commandInteraction("watch", 42, 100, map[string]any{
		"repository": "rust-lang/rust",
		"channel":    json.Number("200"),
	})
	resolved.Resolved = &mooted.ResolvedData{Channels: map[string]mooted.Channel{
		"200": {ID: 200, CommunityID: 42, Name: "releases", Kind: mooted.ChannelKindText},
	}}
	if err := resolvedBot.handleInteraction(context.Background(), resolved); err != nil {
		t.Fatalf("resolved handleInteraction: %v", err)
	}
	if reply := lastReply(t, resolvedAPI); reply.opts.Content != "Watching rust-lang/rust in #releases. New events will post there." {
		t.Errorf("resolved reply = %q", reply.opts.Content)
	}
	if calls := resolvedAPI.getChannelCallCount(); calls != 0 {
		t.Errorf("GetChannel calls with resolved channel = %d, want 0", calls)
	}
	if _, err := resolvedStore.AddWatch(42, 200, "golang/go", 7); err != nil {
		t.Fatal(err)
	}
	checkWatch(t, resolvedStore, 42, 200, []string{"golang/go", "rust-lang/rust"})
}

func TestWatchCommandErrors(t *testing.T) {
	tests := []struct {
		name      string
		options   map[string]any
		community *int64
		want      string
	}{
		{"invalid repo", map[string]any{"repository": "not-a-repo"}, mooted.Ptr(int64(42)), invalidRepoText},
		{"bad channel type", map[string]any{"repository": "golang/go", "channel": "not-an-id"}, mooted.Ptr(int64(42)), channelPickText},
		{"other community", map[string]any{"repository": "golang/go", "channel": json.Number("300")}, mooted.Ptr(int64(42)), channelPickText},
		{"voice channel", map[string]any{"repository": "golang/go", "channel": json.Number("400")}, mooted.Ptr(int64(42)), channelPickText},
		{"missing channel", map[string]any{"repository": "golang/go", "channel": json.Number("999")}, mooted.Ptr(int64(42)), "I could not find that channel."},
		{"no community", map[string]any{"repository": "golang/go"}, nil, useInServerText},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, api, st := newCommandTestBot(t)
			interaction := commandInteraction("watch", 42, 100, tc.options)
			interaction.CommunityID = tc.community
			if err := b.handleInteraction(context.Background(), interaction); err != nil {
				t.Fatalf("handleInteraction: %v", err)
			}
			if reply := lastReply(t, api); reply.opts.Content != tc.want {
				t.Errorf("reply = %q, want %q", reply.opts.Content, tc.want)
			}
			checkWatch(t, st, 42, 100, nil)
			checkWatch(t, st, 42, 200, nil)
		})
	}
}

func TestWatchCommandRequiresGitHubAppInstall(t *testing.T) {
	gh := &fakeWatchGitHub{
		checkErr:   fmt.Errorf("%w on octocat/hello-world: github: HTTP 404: Not Found", github.ErrAppNotInstalled),
		installURL: "https://github.com/apps/mooted-github/installations/new",
	}
	b, api, st := newCommandTestBotWithGitHub(t, gh)
	ctx := context.Background()
	interaction := commandInteraction("watch", 42, 100, map[string]any{"repository": "OctoCat/Hello-World"})
	if err := b.handleInteraction(ctx, interaction); err != nil {
		t.Fatalf("handleInteraction: %v", err)
	}
	reply := lastReply(t, api)
	want := "GitHub Watch requires its GitHub App installed on octocat/hello-world before it can watch this repository.\n" +
		"Install the app on the octocat account and select hello-world:\n" +
		"https://github.com/apps/mooted-github/installations/new\n" +
		"Then run /watch octocat/hello-world again."
	if reply.opts.Content != want || !reply.opts.Ephemeral {
		t.Errorf("reply = %q, ephemeral=%v; want %q ephemeral", reply.opts.Content, reply.opts.Ephemeral, want)
	}
	checkWatch(t, st, 42, 100, nil)
	if !reflect.DeepEqual(gh.checkedRepos, []string{"octocat/hello-world"}) {
		t.Errorf("checked repos = %v, want [octocat/hello-world]", gh.checkedRepos)
	}
	if gh.installURLCalls != 1 {
		t.Errorf("AppInstallURL calls = %d, want 1", gh.installURLCalls)
	}
}

func TestWatchCommandAllowsInstalledRepo(t *testing.T) {
	gh := &fakeWatchGitHub{}
	b, api, st := newCommandTestBotWithGitHub(t, gh)
	if err := b.handleInteraction(context.Background(), commandInteraction("watch", 42, 100, map[string]any{"repository": "OctoCat/Hello-World"})); err != nil {
		t.Fatalf("handleInteraction: %v", err)
	}
	want := "Watching octocat/hello-world in #general. New events will post there."
	if got := lastReply(t, api).opts.Content; got != want {
		t.Errorf("reply = %q, want %q", got, want)
	}
	checkWatch(t, st, 42, 100, []string{"octocat/hello-world"})
	if !reflect.DeepEqual(gh.checkedRepos, []string{"octocat/hello-world"}) {
		t.Errorf("checked repos = %v, want [octocat/hello-world]", gh.checkedRepos)
	}
	if gh.installURLCalls != 0 {
		t.Errorf("AppInstallURL calls = %d, want 0", gh.installURLCalls)
	}
}

func TestWatchCommandGitHubCheckFailures(t *testing.T) {
	tests := []struct {
		name               string
		gh                 *fakeWatchGitHub
		want               string
		wantInstallURLCall int
	}{
		{
			name: "check error",
			gh:   &fakeWatchGitHub{checkErr: errors.New("network down")},
			want: repoCheckFailedText,
		},
		{
			name: "install link error",
			gh: &fakeWatchGitHub{
				checkErr:   github.ErrAppNotInstalled,
				installErr: errors.New("GitHub unavailable"),
			},
			want: "GitHub Watch requires its GitHub App installed on octocat/hello-world before it can watch this repository.\n" +
				"Install the app on the octocat account and select hello-world. Ask the bot owner for the install link. Then run /watch octocat/hello-world again.",
			wantInstallURLCall: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, api, st := newCommandTestBotWithGitHub(t, tc.gh)
			if err := b.handleInteraction(context.Background(), commandInteraction("watch", 42, 100, map[string]any{"repository": "octocat/hello-world"})); err != nil {
				t.Fatalf("handleInteraction: %v", err)
			}
			if got := lastReply(t, api).opts.Content; got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
			checkWatch(t, st, 42, 100, nil)
			if tc.gh.installURLCalls != tc.wantInstallURLCall {
				t.Errorf("AppInstallURL calls = %d, want %d", tc.gh.installURLCalls, tc.wantInstallURLCall)
			}
		})
	}
}

func TestUnwatchAndWatchlistCommands(t *testing.T) {
	b, api, st := newCommandTestBot(t)
	ctx := context.Background()

	if err := b.handleInteraction(ctx, commandInteraction("watchlist", 42, 100, nil)); err != nil {
		t.Fatal(err)
	}
	if want := "This channel does not watch any repositories. Use /watch owner/repo to add one."; lastReply(t, api).opts.Content != want {
		t.Errorf("empty watchlist reply = %q, want %q", lastReply(t, api).opts.Content, want)
	}

	for _, repo := range []string{"octocat/hello-world", "golang/go"} {
		if _, err := st.AddWatch(42, 100, repo, 7); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.AddWatch(42, 200, "rust-lang/rust", 7); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddWatch(43, 100, "other/repo", 7); err != nil {
		t.Fatal(err)
	}

	if err := b.handleInteraction(ctx, commandInteraction("watchlist", 42, 100, nil)); err != nil {
		t.Fatal(err)
	}
	wantList := "Repositories watched in this channel:\n- golang/go\n- octocat/hello-world"
	if got := lastReply(t, api).opts.Content; got != wantList {
		t.Errorf("watchlist = %q, want %q", got, wantList)
	}

	if err := b.handleInteraction(ctx, commandInteraction("watchlist", 42, 200, nil)); err != nil {
		t.Fatal(err)
	}
	if got := lastReply(t, api).opts.Content; got != "Repositories watched in this channel:\n- rust-lang/rust" {
		t.Errorf("other channel watchlist = %q", got)
	}

	if err := b.handleInteraction(ctx, commandInteraction("unwatch", 42, 100, map[string]any{"repository": "OctoCat/Hello-World"})); err != nil {
		t.Fatal(err)
	}
	if want := "Stopped watching octocat/hello-world in this channel."; lastReply(t, api).opts.Content != want {
		t.Errorf("unwatch reply = %q, want %q", lastReply(t, api).opts.Content, want)
	}
	checkWatch(t, st, 42, 100, []string{"golang/go"})
	checkWatch(t, st, 42, 200, []string{"rust-lang/rust"})
	checkWatch(t, st, 43, 100, []string{"other/repo"})

	if err := b.handleInteraction(ctx, commandInteraction("unwatch", 42, 100, map[string]any{"repository": "octocat/hello-world"})); err != nil {
		t.Fatal(err)
	}
	if want := "octocat/hello-world is not watched in this channel."; lastReply(t, api).opts.Content != want {
		t.Errorf("missing unwatch reply = %q, want %q", lastReply(t, api).opts.Content, want)
	}
	if err := b.handleInteraction(ctx, commandInteraction("unwatch", 42, 100, map[string]any{"repository": "bad"})); err != nil {
		t.Fatal(err)
	}
	if got := lastReply(t, api).opts.Content; got != invalidRepoText {
		t.Errorf("invalid unwatch reply = %q, want %q", got, invalidRepoText)
	}
}

func TestHelpButtonAndModalFlow(t *testing.T) {
	b, api, st := newCommandTestBot(t)
	ctx := context.Background()

	if err := b.handleInteraction(ctx, commandInteraction("help", 42, 100, nil)); err != nil {
		t.Fatal(err)
	}
	help := lastReply(t, api)
	if help.opts.Content != helpText || !help.opts.Ephemeral {
		t.Errorf("help reply = %+v", help.opts)
	}
	if len(help.opts.Components) != 1 || help.opts.Components[0].Type != mooted.ComponentActionRow || len(help.opts.Components[0].Components) != 1 {
		t.Fatalf("help components = %+v", help.opts.Components)
	}
	button := help.opts.Components[0].Components[0]
	if button.Type != mooted.ComponentButton || button.Style != mooted.ButtonStylePrimary || button.Label != "Pick a channel" || button.CustomID != customIDPickChannel {
		t.Errorf("help button = %+v", button)
	}

	buttonInteraction := &mooted.Interaction{
		ID:            "int-btn",
		Type:          mooted.InteractionMessageComponent,
		CommunityID:   mooted.Ptr(int64(42)),
		ChannelID:     100,
		CustomID:      customIDPickChannel,
		ComponentType: mooted.ComponentButton,
	}
	if err := b.handleInteraction(ctx, buttonInteraction); err != nil {
		t.Fatalf("button handleInteraction: %v", err)
	}
	modals := api.modalSnapshot()
	if len(modals) != 1 || modals[0].interactionID != "int-btn" {
		t.Fatalf("modals = %+v", modals)
	}
	modal := modals[0].modal
	if modal.CustomID != customIDWatchModal || modal.Title != "Watch a repository" || len(modal.Components) != 2 {
		t.Fatalf("watch modal = %+v", modal)
	}
	repoField := modal.Components[0]
	if repoField.Type != mooted.ComponentLabel || repoField.Label != "Repository" || repoField.Component == nil ||
		repoField.Component.Type != mooted.ComponentTextInput || repoField.Component.CustomID != "repository" || repoField.Component.Style != mooted.TextInputStyleShort {
		t.Errorf("repository modal field = %+v", repoField)
	}
	channelField := modal.Components[1]
	if channelField.Type != mooted.ComponentLabel || channelField.Label != "Channel" || channelField.Component == nil ||
		channelField.Component.Type != mooted.ComponentChannelSelect || channelField.Component.CustomID != "channel" ||
		!reflect.DeepEqual(channelField.Component.ChannelTypes, []string{"text"}) {
		t.Errorf("channel modal field = %+v", channelField)
	}

	submit := &mooted.Interaction{
		ID:          "int-modal",
		Type:        mooted.InteractionModalSubmit,
		CommunityID: mooted.Ptr(int64(42)),
		ChannelID:   100,
		CustomID:    customIDWatchModal,
		Fields: map[string]any{
			"repository": "Rust-Lang/Rust",
			"channel":    []any{json.Number("200")},
		},
	}
	if err := b.handleInteraction(ctx, submit); err != nil {
		t.Fatalf("modal handleInteraction: %v", err)
	}
	want := "Watching rust-lang/rust in #releases. New events will post there."
	if got := lastReply(t, api).opts.Content; got != want {
		t.Errorf("modal reply = %q, want %q", got, want)
	}
	checkWatch(t, st, 42, 200, []string{"rust-lang/rust"})

	// A single channel ID is also accepted for the modal select field.
	single := &mooted.Interaction{
		ID:          "int-modal-single",
		Type:        mooted.InteractionModalSubmit,
		CommunityID: mooted.Ptr(int64(42)),
		ChannelID:   100,
		CustomID:    customIDWatchModal,
		Fields: map[string]any{
			"repository": "golang/go",
			"channel":    json.Number("200"),
		},
	}
	if err := b.handleInteraction(ctx, single); err != nil {
		t.Fatalf("single channel modal handleInteraction: %v", err)
	}
	checkWatch(t, st, 42, 200, []string{"golang/go", "rust-lang/rust"})
}

func TestHelpButtonAndModalErrors(t *testing.T) {
	b, api, _ := newCommandTestBot(t)
	ctx := context.Background()

	// The button needs a community.
	buttonNoCommunity := &mooted.Interaction{
		ID:            "int-btn-dm",
		Type:          mooted.InteractionMessageComponent,
		ChannelID:     100,
		CustomID:      customIDPickChannel,
		ComponentType: mooted.ComponentButton,
	}
	if err := b.handleInteraction(ctx, buttonNoCommunity); err != nil {
		t.Fatal(err)
	}
	if got := lastReply(t, api).opts.Content; got != useInServerText {
		t.Errorf("no-community button reply = %q, want %q", got, useInServerText)
	}
	if len(api.modalSnapshot()) != 0 {
		t.Error("no-community button opened a modal")
	}

	baseModal := func(fields map[string]any) *mooted.Interaction {
		return &mooted.Interaction{
			ID:          "int-modal",
			Type:        mooted.InteractionModalSubmit,
			CommunityID: mooted.Ptr(int64(42)),
			ChannelID:   100,
			CustomID:    customIDWatchModal,
			Fields:      fields,
		}
	}
	modalErrorTests := []struct {
		name        string
		interaction *mooted.Interaction
		want        string
	}{
		{"invalid repo", baseModal(map[string]any{"repository": "bad", "channel": []any{json.Number("200")}}), invalidRepoText},
		{"missing channel", baseModal(map[string]any{"repository": "golang/go", "channel": []any{}}), channelPickText},
		{"other community", baseModal(map[string]any{"repository": "golang/go", "channel": []any{json.Number("300")}}), channelPickText},
		{"voice channel", baseModal(map[string]any{"repository": "golang/go", "channel": []any{json.Number("400")}}), channelPickText},
		{"missing channel id", baseModal(map[string]any{"repository": "golang/go", "channel": []any{json.Number("999")}}), "I could not find that channel."},
		{"no community", func() *mooted.Interaction {
			in := baseModal(map[string]any{"repository": "golang/go", "channel": []any{json.Number("200")}})
			in.CommunityID = nil
			return in
		}(), useInServerText},
		{"unknown form", func() *mooted.Interaction {
			in := baseModal(nil)
			in.CustomID = "ghw:other"
			return in
		}(), "That form is no longer active. Use /help to start again."},
	}
	for _, tc := range modalErrorTests {
		t.Run(tc.name, func(t *testing.T) {
			if err := b.handleInteraction(ctx, tc.interaction); err != nil {
				t.Fatalf("handleInteraction: %v", err)
			}
			if got := lastReply(t, api).opts.Content; got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
		})
	}

	unknownButton := &mooted.Interaction{
		ID:            "int-unknown",
		Type:          mooted.InteractionMessageComponent,
		CommunityID:   mooted.Ptr(int64(42)),
		ChannelID:     100,
		CustomID:      "ghw:other",
		ComponentType: mooted.ComponentButton,
	}
	if err := b.handleInteraction(ctx, unknownButton); err != nil {
		t.Fatal(err)
	}
	if want := "That button is no longer active."; lastReply(t, api).opts.Content != want {
		t.Errorf("unknown button reply = %q, want %q", lastReply(t, api).opts.Content, want)
	}
}

func TestHandleGatewayEvent(t *testing.T) {
	b, api, st := newCommandTestBot(t)
	ctx := context.Background()

	data := `{"id":"int-gw","type":"APPLICATION_COMMAND","communityId":42,"channelId":100,"userId":7,"name":"watch","options":{"repository":"golang/go","channel":200}}`
	event := mooted.Event{ID: 1, Type: mooted.EventInteractionCreate, Data: json.RawMessage(data)}
	if err := b.HandleGatewayEvent(ctx, event); err != nil {
		t.Fatalf("HandleGatewayEvent: %v", err)
	}
	if got := lastReply(t, api).opts.Content; got != "Watching golang/go in #releases. New events will post there." {
		t.Errorf("gateway watch reply = %q", got)
	}
	checkWatch(t, st, 42, 200, []string{"golang/go"})

	repliesBefore := len(api.replySnapshot())
	if err := b.HandleGatewayEvent(ctx, mooted.Event{ID: 2, Type: mooted.EventMessageCreate, Data: json.RawMessage(`{"content":"hello"}`)}); err != nil {
		t.Fatalf("non-interaction event: %v", err)
	}
	if err := b.HandleGatewayEvent(ctx, mooted.Event{ID: 3, Type: mooted.EventInteractionCreate, Data: json.RawMessage(`{"id":`)}); err != nil {
		t.Fatalf("malformed interaction event returned error: %v", err)
	}
	if len(api.replySnapshot()) != repliesBefore {
		t.Error("non-interaction or malformed event sent a reply")
	}

	unknown := commandInteraction("nope", 42, 100, nil)
	if err := b.handleInteraction(ctx, unknown); err != nil {
		t.Fatal(err)
	}
	if got := lastReply(t, api).opts.Content; !strings.HasPrefix(got, "Unknown command.") {
		t.Errorf("unknown command reply = %q", got)
	}
}
