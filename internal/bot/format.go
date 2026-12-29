package bot

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/nebuff/github-watch/internal/github"
)

const (
	maxMessageRunes       = 3900
	maxCommitMessageRunes = 100
	maxTitleRunes         = 160
	maxReleaseNameRunes   = 120
)

// FormatEvent turns one GitHub event into a plain-English message. It returns
// false when the event is unsupported, is bot noise, or has no useful content.
func FormatEvent(event github.Event, fallbackRepo string) (string, bool) {
	repo := strings.Trim(strings.TrimSpace(event.Repo.Name), "/")
	if repo == "" {
		repo = strings.Trim(strings.TrimSpace(fallbackRepo), "/")
	}
	if repo == "" {
		return "", false
	}

	switch event.Type {
	case "PushEvent":
		return formatPush(event, repo)
	case "ReleaseEvent":
		return formatRelease(event, repo)
	case "IssuesEvent":
		return formatIssue(event, repo)
	case "PullRequestEvent":
		return formatPullRequest(event, repo)
	case "WatchEvent":
		return formatWatch(event, repo)
	default:
		return "", false
	}
}

func formatPush(event github.Event, repo string) (string, bool) {
	var payload github.PushPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return "", false
	}
	if isBotEvent(event, payload.Sender) {
		return "", false
	}
	actor := actorLogin(event, payload.Sender)
	if actor == "" {
		return "", false
	}

	ref := strings.TrimSpace(payload.Ref)
	if strings.HasPrefix(ref, "refs/tags/") {
		tag := strings.TrimSpace(strings.TrimPrefix(ref, "refs/tags/"))
		if tag == "" || isZeroSHA(payload.Head) {
			return "", false
		}
		link := fmt.Sprintf("https://github.com/%s/releases/tag/%s", repo, escapePath(tag))
		return fmt.Sprintf("%s tagged %s in %s\n%s", actor, oneLine(tag), repo, link), true
	}

	branch := strings.TrimSpace(strings.TrimPrefix(ref, "refs/heads/"))
	if branch == "" {
		branch = strings.TrimSpace(strings.TrimPrefix(ref, "refs/"))
	}
	if branch == "" {
		return "", false
	}
	head := strings.TrimSpace(payload.Head)
	if isZeroSHA(head) {
		if len(payload.Commits) == 0 {
			return "", false
		}
		head = payload.Commits[0].SHA
	}

	count := payload.Size
	if count < 0 {
		count = 0
	}
	if count == 0 {
		count = len(payload.Commits)
	}
	if count == 0 {
		return "", false
	}

	if count == 1 && len(payload.Commits) == 1 {
		commit := payload.Commits[0]
		message := commitSummary(commit.Message)
		sha := shortSHA(commit.SHA)
		if sha == "" {
			sha = "(no sha)"
		}
		commitURL := strings.TrimSpace(commit.URL)
		if commitURL == "" && strings.TrimSpace(commit.SHA) != "" {
			commitURL = fmt.Sprintf("https://github.com/%s/commit/%s", repo, strings.TrimSpace(commit.SHA))
		}
		lines := []string{fmt.Sprintf("%s created commit %s", actor, message)}
		if commitURL != "" {
			lines = append(lines, fmt.Sprintf("%s in %s (%s): %s", sha, repo, branch, commitURL))
		} else {
			lines = append(lines, fmt.Sprintf("%s in %s (%s)", sha, repo, branch))
		}
		lines = append(lines, compareLine(repo, branch, payload.Before, head))
		return strings.Join(lines, "\n"), true
	}

	header := fmt.Sprintf("%s pushed %d commit%s to %s (%s)", actor, count, plural(count), repo, branch)
	footer := compareLine(repo, branch, payload.Before, head)
	lines := []string{header}
	used := 0
	shown := 0
	budget := maxMessageRunes - utf8.RuneCountInString(header) - utf8.RuneCountInString(footer) - 2
	for i, commit := range payload.Commits {
		sha := shortSHA(commit.SHA)
		if sha == "" {
			sha = "(no sha)"
		}
		line := sha + " " + commitSummary(commit.Message)
		reserve := 0
		if i < len(payload.Commits)-1 {
			reserve = 40
		}
		lineLen := utf8.RuneCountInString(line) + 1
		if used+lineLen+reserve > budget {
			break
		}
		lines = append(lines, line)
		used += lineLen
		shown++
	}
	if shown < len(payload.Commits) {
		more := len(payload.Commits) - shown
		lines = append(lines, fmt.Sprintf("... and %d more commit%s.", more, plural(more)))
	}
	lines = append(lines, footer)
	return strings.Join(lines, "\n"), true
}

func formatRelease(event github.Event, repo string) (string, bool) {
	var payload github.ReleasePayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return "", false
	}
	switch strings.ToLower(strings.TrimSpace(payload.Action)) {
	case "published", "released", "prereleased":
	default:
		return "", false
	}
	release := payload.Release
	if release.Draft {
		return "", false
	}
	if isBotEvent(event, payload.Sender) {
		return "", false
	}
	if release.Author != nil && isBotIdentity(release.Author.Login, release.Author.Type) {
		return "", false
	}

	actor := actorLogin(event, payload.Sender)
	if actor == "" && release.Author != nil {
		actor = oneLine(release.Author.Login)
	}
	if actor == "" {
		return "", false
	}
	tag := oneLine(release.TagName)
	name := truncateRunes(oneLine(release.Name), maxReleaseNameRunes)
	if name == "" {
		name = tag
	}
	if tag == "" || name == "" {
		return "", false
	}
	link := strings.TrimSpace(release.HTMLURL)
	if link == "" {
		link = fmt.Sprintf("https://github.com/%s/releases/tag/%s", repo, escapePath(tag))
	}
	lines := []string{
		fmt.Sprintf("%s released %s in %s", actor, name, repo),
		"Tag: " + tag,
		link,
	}
	return strings.Join(lines, "\n"), true
}

func formatIssue(event github.Event, repo string) (string, bool) {
	var payload github.IssuesPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return "", false
	}
	action := strings.ToLower(strings.TrimSpace(payload.Action))
	if action != "opened" && action != "closed" {
		return "", false
	}
	title := truncateRunes(oneLine(payload.Issue.Title), maxTitleRunes)
	if title == "" || payload.Issue.Number <= 0 {
		return "", false
	}
	actor := actorLogin(event, payload.Sender)
	if actor == "" {
		return "", false
	}
	link := strings.TrimSpace(payload.Issue.HTMLURL)
	if link == "" {
		link = fmt.Sprintf("https://github.com/%s/issues/%d", repo, payload.Issue.Number)
	}
	author := ""
	if payload.Issue.User != nil {
		author = oneLine(payload.Issue.User.Login)
	}
	subject := actor
	if action == "opened" && author != "" {
		subject = author
	}
	byline := ""
	if author != "" && author != subject {
		byline = fmt.Sprintf(" (by %s)", author)
	}
	line := fmt.Sprintf("%s %s issue #%d in %s: %s%s", subject, action, payload.Issue.Number, repo, title, byline)
	return line + "\n" + link, true
}

func formatPullRequest(event github.Event, repo string) (string, bool) {
	var payload github.PullRequestPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return "", false
	}
	action := strings.ToLower(strings.TrimSpace(payload.Action))
	if action != "opened" && action != "closed" {
		return "", false
	}
	pr := payload.PullRequest
	verb := "opened"
	if action == "closed" {
		if pr.Merged {
			verb = "merged"
		} else {
			verb = "closed"
		}
	}
	title := truncateRunes(oneLine(pr.Title), maxTitleRunes)
	number := pr.Number
	if number <= 0 {
		number = payload.Number
	}
	if title == "" || number <= 0 {
		return "", false
	}
	actor := actorLogin(event, payload.Sender)
	if actor == "" {
		return "", false
	}
	link := strings.TrimSpace(pr.HTMLURL)
	if link == "" {
		link = fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	}
	author := ""
	if pr.User != nil {
		author = oneLine(pr.User.Login)
	}
	subject := actor
	if verb == "opened" && author != "" {
		subject = author
	}
	byline := ""
	if author != "" && author != subject {
		byline = fmt.Sprintf(" (by %s)", author)
	}
	line := fmt.Sprintf("%s %s pull request #%d in %s: %s%s", subject, verb, number, repo, title, byline)
	return line + "\n" + link, true
}

func formatWatch(event github.Event, repo string) (string, bool) {
	var payload github.WatchPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return "", false
	}
	if strings.ToLower(strings.TrimSpace(payload.Action)) != "started" {
		return "", false
	}
	actor := actorLogin(event, payload.Sender)
	if actor == "" {
		return "", false
	}
	return fmt.Sprintf("%s starred %s\nhttps://github.com/%s", actor, repo, repo), true
}

func actorLogin(event github.Event, sender *github.User) string {
	if login := oneLine(event.Actor.Login); login != "" {
		return login
	}
	if sender != nil {
		return oneLine(sender.Login)
	}
	return ""
}

func isBotEvent(event github.Event, sender *github.User) bool {
	if isBotIdentity(event.Actor.Login, event.Actor.Type) {
		return true
	}
	return sender != nil && isBotIdentity(sender.Login, sender.Type)
}

func isBotIdentity(login, kind string) bool {
	if strings.EqualFold(strings.TrimSpace(kind), "bot") {
		return true
	}
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(login)), "[bot]")
}

func compareLine(repo, branch, before, head string) string {
	if !isZeroSHA(before) && !isZeroSHA(head) {
		return fmt.Sprintf("Compare: https://github.com/%s/compare/%s...%s", repo, strings.TrimSpace(before), strings.TrimSpace(head))
	}
	return fmt.Sprintf("Commits: https://github.com/%s/commits/%s", repo, escapePath(branch))
}

func commitSummary(message string) string {
	summary := truncateRunes(oneLine(message), maxCommitMessageRunes)
	if summary == "" {
		return "(no message)"
	}
	return summary
}

func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 3 {
		return string(runes[:max])
	}
	return string(runes[:max-3]) + "..."
}

func shortSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func isZeroSHA(sha string) bool {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return true
	}
	for _, r := range sha {
		if r != '0' {
			return false
		}
	}
	return true
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func escapePath(value string) string {
	parts := strings.Split(value, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}
