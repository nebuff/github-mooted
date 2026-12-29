package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nebuff/mooted-go"

	"github.com/nebuff/github-watch/internal/github"
)

const (
	customIDPickChannel = "ghw:pick_channel"
	customIDWatchModal  = "ghw:watch_modal"

	helpText = `GitHub Watch commands:
/watch owner/repo [channel] - Add a repository. Uses this channel if you do not pick one.
/unwatch owner/repo - Remove a repository from this channel.
/watchlist - List repositories watched in this channel.
/help - Show this help.`

	invalidRepoText     = "Use owner/repo, for example octocat/Hello-World."
	channelPickText     = "Pick a text channel in this community."
	watchSavedText      = "I could not save that watch. Please try again."
	useInServerText     = "Use this in a community channel."
	repoCheckFailedText = "I could not check GitHub for that repository. Please try again."

	watchCheckTimeout = 10 * time.Second
)

var errNotTextChannel = errors.New("not a text channel in this community")

// Commands returns the slash commands that GitHub Watch registers.
func Commands() []mooted.Command {
	return []mooted.Command{
		{
			Name:        "watch",
			Description: "Watch a GitHub repository in a channel",
			Contexts:    []int{mooted.CommandContextServer},
			Options: []mooted.CommandOption{
				{
					Name:        "repository",
					Description: "Repository name as owner/repo",
					Type:        mooted.CommandOptionString,
					Required:    true,
				},
				{
					Name:        "channel",
					Description: "Channel for updates (default: this channel)",
					Type:        mooted.CommandOptionChannel,
				},
			},
		},
		{
			Name:        "unwatch",
			Description: "Stop watching a GitHub repository in this channel",
			Contexts:    []int{mooted.CommandContextServer},
			Options: []mooted.CommandOption{
				{
					Name:        "repository",
					Description: "Repository name as owner/repo",
					Type:        mooted.CommandOptionString,
					Required:    true,
				},
			},
		},
		{
			Name:        "watchlist",
			Description: "List GitHub repositories watched in this channel",
			Contexts:    []int{mooted.CommandContextServer},
		},
		{
			Name:        "help",
			Description: "Show GitHub Watch commands and help",
			Contexts:    []int{mooted.CommandContextServer},
		},
	}
}

// HandleGatewayEvent handles one Mooted gateway event. Interaction errors are
// logged and returned as nil so the gateway loop keeps running.
func (b *Bot) HandleGatewayEvent(ctx context.Context, event mooted.Event) error {
	if event.Type != mooted.EventInteractionCreate {
		return nil
	}
	var interaction mooted.Interaction
	if err := event.Decode(&interaction); err != nil {
		b.log.Error("decode interaction", "err", err)
		return nil
	}
	if err := b.handleInteraction(ctx, &interaction); err != nil {
		b.log.Error("handle interaction", "type", interaction.Type, "name", interaction.Name, "err", err)
	}
	return nil
}

func (b *Bot) handleInteraction(ctx context.Context, interaction *mooted.Interaction) error {
	switch interaction.Type {
	case mooted.InteractionApplicationCommand:
		return b.handleCommand(ctx, interaction)
	case mooted.InteractionMessageComponent:
		return b.handleComponent(ctx, interaction)
	case mooted.InteractionModalSubmit:
		return b.handleModal(ctx, interaction)
	default:
		return nil
	}
}

func (b *Bot) handleCommand(ctx context.Context, interaction *mooted.Interaction) error {
	switch strings.ToLower(interaction.Name) {
	case "watch":
		return b.commandWatch(ctx, interaction)
	case "unwatch":
		return b.commandUnwatch(ctx, interaction)
	case "watchlist":
		return b.commandWatchlist(ctx, interaction)
	case "help":
		return b.commandHelp(ctx, interaction)
	default:
		b.reply(ctx, interaction.ID, "Unknown command. Use /help to see GitHub Watch commands.")
		return nil
	}
}

func (b *Bot) commandWatch(ctx context.Context, interaction *mooted.Interaction) error {
	repo, ok := normalizeRepo(optionString(interaction.Options, "repository"))
	if !ok {
		b.reply(ctx, interaction.ID, invalidRepoText)
		return nil
	}
	communityID, ok := interactionCommunity(interaction)
	if !ok {
		b.reply(ctx, interaction.ID, useInServerText)
		return nil
	}
	channelID := interaction.ChannelID
	if raw, exists := interaction.Options["channel"]; exists && raw != nil {
		id, ok := anyInt64(raw)
		if !ok || id <= 0 {
			b.reply(ctx, interaction.ID, channelPickText)
			return nil
		}
		channelID = id
	}
	channel, err := b.channelFor(ctx, interaction, communityID, channelID)
	if err != nil {
		b.log.Warn("channel lookup failed", "channel", channelID, "err", err)
		b.reply(ctx, interaction.ID, channelErrorMessage(err))
		return nil
	}
	b.addWatchAndReply(ctx, interaction, communityID, channel, repo)
	return nil
}

func (b *Bot) commandUnwatch(ctx context.Context, interaction *mooted.Interaction) error {
	repo, ok := normalizeRepo(optionString(interaction.Options, "repository"))
	if !ok {
		b.reply(ctx, interaction.ID, invalidRepoText)
		return nil
	}
	communityID, ok := interactionCommunity(interaction)
	if !ok {
		b.reply(ctx, interaction.ID, useInServerText)
		return nil
	}
	removed, err := b.store.RemoveWatch(communityID, interaction.ChannelID, repo)
	if err != nil {
		b.log.Error("remove watch", "repo", repo, "channel", interaction.ChannelID, "err", err)
		b.reply(ctx, interaction.ID, "I could not remove that watch. Please try again.")
		return nil
	}
	if removed {
		b.reply(ctx, interaction.ID, fmt.Sprintf("Stopped watching %s in this channel.", repo))
	} else {
		b.reply(ctx, interaction.ID, fmt.Sprintf("%s is not watched in this channel.", repo))
	}
	return nil
}

func (b *Bot) commandWatchlist(ctx context.Context, interaction *mooted.Interaction) error {
	communityID, ok := interactionCommunity(interaction)
	if !ok {
		b.reply(ctx, interaction.ID, useInServerText)
		return nil
	}
	repos, err := b.store.ListWatches(communityID, interaction.ChannelID)
	if err != nil {
		b.log.Error("list watches", "channel", interaction.ChannelID, "err", err)
		b.reply(ctx, interaction.ID, "I could not read the watch list. Please try again.")
		return nil
	}
	if len(repos) == 0 {
		b.reply(ctx, interaction.ID, "This channel does not watch any repositories. Use /watch owner/repo to add one.")
		return nil
	}
	b.reply(ctx, interaction.ID, formatWatchList(repos))
	return nil
}

func (b *Bot) commandHelp(ctx context.Context, interaction *mooted.Interaction) error {
	components := []mooted.Component{
		{
			Type: mooted.ComponentActionRow,
			Components: []mooted.Component{
				{
					Type:     mooted.ComponentButton,
					Style:    mooted.ButtonStylePrimary,
					Label:    "Pick a channel",
					CustomID: customIDPickChannel,
				},
			},
		},
	}
	b.replyWithComponents(ctx, interaction.ID, helpText, components)
	return nil
}

func (b *Bot) handleComponent(ctx context.Context, interaction *mooted.Interaction) error {
	if interaction.CustomID != customIDPickChannel {
		b.reply(ctx, interaction.ID, "That button is no longer active.")
		return nil
	}
	if _, ok := interactionCommunity(interaction); !ok {
		b.reply(ctx, interaction.ID, useInServerText)
		return nil
	}
	if err := b.api.RespondWithModal(ctx, interaction.ID, watchModal()); err != nil {
		return fmt.Errorf("open watch modal: %w", err)
	}
	return nil
}

func (b *Bot) handleModal(ctx context.Context, interaction *mooted.Interaction) error {
	if interaction.CustomID != customIDWatchModal {
		b.reply(ctx, interaction.ID, "That form is no longer active. Use /help to start again.")
		return nil
	}
	communityID, ok := interactionCommunity(interaction)
	if !ok {
		b.reply(ctx, interaction.ID, useInServerText)
		return nil
	}
	repo, ok := normalizeRepo(fieldString(interaction.Fields, "repository"))
	if !ok {
		b.reply(ctx, interaction.ID, invalidRepoText)
		return nil
	}
	channelID, ok := fieldChannelID(interaction.Fields["channel"])
	if !ok {
		b.reply(ctx, interaction.ID, channelPickText)
		return nil
	}
	channel, err := b.channelFor(ctx, interaction, communityID, channelID)
	if err != nil {
		b.log.Warn("channel lookup failed", "channel", channelID, "err", err)
		b.reply(ctx, interaction.ID, channelErrorMessage(err))
		return nil
	}
	b.addWatchAndReply(ctx, interaction, communityID, channel, repo)
	return nil
}

func (b *Bot) addWatchAndReply(ctx context.Context, interaction *mooted.Interaction, communityID int64, channel *mooted.Channel, repo string) {
	if b.gh != nil {
		checkCtx, cancel := context.WithTimeout(ctx, watchCheckTimeout)
		err := b.gh.CheckRepo(checkCtx, repo)
		cancel()
		if err != nil {
			if errors.Is(err, github.ErrAppNotInstalled) {
				b.replyAppInstallRequired(ctx, interaction, repo)
				return
			}
			b.log.Warn("GitHub repo check failed", "repo", repo, "err", err)
			b.reply(ctx, interaction.ID, repoCheckFailedText)
			return
		}
	}
	added, err := b.store.AddWatch(communityID, channel.ID, repo, interactionUserID(interaction))
	if err != nil {
		b.log.Error("add watch", "repo", repo, "channel", channel.ID, "err", err)
		b.reply(ctx, interaction.ID, watchSavedText)
		return
	}
	label := "this channel"
	if channel.Name != "" {
		label = "#" + channel.Name
	}
	if added {
		b.reply(ctx, interaction.ID, fmt.Sprintf("Watching %s in %s. New events will post there.", repo, label))
	} else {
		b.reply(ctx, interaction.ID, fmt.Sprintf("%s is already watched in %s.", repo, label))
	}
}

func (b *Bot) replyAppInstallRequired(ctx context.Context, interaction *mooted.Interaction, repo string) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		owner, name = repo, repo
	}
	installCtx, cancel := context.WithTimeout(ctx, watchCheckTimeout)
	installURL, err := b.gh.AppInstallURL(installCtx)
	cancel()
	if err != nil || strings.TrimSpace(installURL) == "" {
		if err != nil {
			b.log.Warn("GitHub App install URL lookup failed", "err", err)
		}
		b.reply(ctx, interaction.ID, fmt.Sprintf(
			"GitHub Watch requires its GitHub App installed on %s before it can watch this repository.\nInstall the app on the %s account and select %s. Ask the bot owner for the install link. Then run /watch %s again.",
			repo, owner, name, repo))
		return
	}
	b.reply(ctx, interaction.ID, fmt.Sprintf(
		"GitHub Watch requires its GitHub App installed on %s before it can watch this repository.\nInstall the app on the %s account and select %s:\n%s\nThen run /watch %s again.",
		repo, owner, name, installURL, repo))
}

func (b *Bot) channelFor(ctx context.Context, interaction *mooted.Interaction, communityID, channelID int64) (*mooted.Channel, error) {
	if channelID <= 0 {
		return nil, errNotTextChannel
	}
	if interaction.Resolved != nil {
		if channel, ok := interaction.Resolved.Channels[strconv.FormatInt(channelID, 10)]; ok {
			if channel.ID == channelID && channel.CommunityID == communityID && channel.Kind == mooted.ChannelKindText {
				copy := channel
				return &copy, nil
			}
		}
	}
	channel, err := b.api.GetChannel(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if channel.CommunityID != communityID || channel.Kind != mooted.ChannelKindText {
		return nil, errNotTextChannel
	}
	return channel, nil
}

func (b *Bot) reply(ctx context.Context, interactionID, content string) {
	b.replyWithComponents(ctx, interactionID, content, nil)
}

func (b *Bot) replyWithComponents(ctx context.Context, interactionID, content string, components []mooted.Component) {
	_, err := b.api.ReplyToInteraction(ctx, interactionID, mooted.ReplyOptions{
		Content:         content,
		Components:      components,
		AllowedMentions: mooted.NoMentions(),
		Ephemeral:       true,
	})
	if err != nil {
		b.log.Warn("interaction reply failed", "err", err)
	}
}

func watchModal() mooted.Modal {
	return mooted.Modal{
		CustomID: customIDWatchModal,
		Title:    "Watch a repository",
		Components: []mooted.Component{
			{
				Type:        mooted.ComponentLabel,
				Label:       "Repository",
				Description: "Use owner/repo, for example octocat/Hello-World.",
				Component: &mooted.Component{
					Type:        mooted.ComponentTextInput,
					CustomID:    "repository",
					Style:       mooted.TextInputStyleShort,
					Placeholder: "owner/repo",
					MaxLength:   mooted.Ptr(140),
				},
			},
			{
				Type:        mooted.ComponentLabel,
				Label:       "Channel",
				Description: "Updates for this repository post here.",
				Component: &mooted.Component{
					Type:         mooted.ComponentChannelSelect,
					CustomID:     "channel",
					Placeholder:  "Pick a text channel",
					ChannelTypes: []string{"text"},
					MinValues:    mooted.Ptr(1),
					MaxValues:    mooted.Ptr(1),
					Required:     mooted.Ptr(true),
				},
			},
		},
	}
}

func channelErrorMessage(err error) string {
	if errors.Is(err, errNotTextChannel) {
		return channelPickText
	}
	var apiErr *mooted.APIError
	if errors.As(err, &apiErr) {
		if apiErr.IsNotFound() {
			return "I could not find that channel."
		}
		return apiErr.UserMessage()
	}
	return "I could not check that channel. Please try again."
}

func interactionCommunity(interaction *mooted.Interaction) (int64, bool) {
	if interaction.DM || interaction.CommunityID == nil || *interaction.CommunityID <= 0 {
		return 0, false
	}
	return *interaction.CommunityID, true
}

func interactionUserID(interaction *mooted.Interaction) int64 {
	if interaction.UserID > 0 {
		return interaction.UserID
	}
	if interaction.User.ID > 0 {
		return interaction.User.ID
	}
	return interaction.AuthorizingUserID
}

func optionString(options map[string]any, name string) string {
	if options == nil {
		return ""
	}
	value, ok := options[name].(string)
	if !ok {
		return ""
	}
	return value
}

func anyInt64(value any) (int64, bool) {
	switch v := value.(type) {
	case json.Number:
		n, err := strconv.ParseInt(string(v), 10, 64)
		return n, err == nil
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n, err == nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) {
			return 0, false
		}
		return int64(v), true
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
			return 0, false
		}
		return int64(f), true
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	default:
		return 0, false
	}
}

func fieldString(fields map[string]any, name string) string {
	if fields == nil {
		return ""
	}
	value, ok := fields[name].(string)
	if !ok {
		return ""
	}
	return value
}

func fieldChannelID(value any) (int64, bool) {
	switch v := value.(type) {
	case []any:
		if len(v) == 0 {
			return 0, false
		}
		return anyInt64(v[0])
	case []int64:
		if len(v) == 0 {
			return 0, false
		}
		return v[0], true
	case []string:
		if len(v) == 0 {
			return 0, false
		}
		return anyInt64(v[0])
	default:
		return anyInt64(value)
	}
}

func formatWatchList(repos []string) string {
	const budget = 3500
	lines := []string{"Repositories watched in this channel:"}
	used := len(lines[0])
	for i, repo := range repos {
		line := "- " + repo
		if used+1+len(line) > budget {
			lines = append(lines, fmt.Sprintf("... and %d more.", len(repos)-i))
			break
		}
		lines = append(lines, line)
		used += 1 + len(line)
	}
	return strings.Join(lines, "\n")
}
