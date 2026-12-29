package bot

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nebuff/github-watch/internal/github"
)

const testRepo = "octocat/Hello-World"

func TestFormatEventPushSingleAndMultiple(t *testing.T) {
	before := strings.Repeat("1", 40)
	singleHead := strings.Repeat("2", 40)
	singleURL := "https://github.com/octocat/Hello-World/commit/" + singleHead
	singleEvent := testGHEvent(t, "1", "PushEvent", "alice", "User", testRepo, github.PushPayload{
		Ref:          "refs/heads/main",
		Before:       before,
		Head:         singleHead,
		Size:         1,
		DistinctSize: 1,
		Commits: []github.PushCommit{{
			SHA:     singleHead,
			Message: "Fix login bug\n\nMore detail",
			URL:     singleURL,
		}},
	})
	wantSingle := "alice created commit Fix login bug\n" +
		"2222222 in octocat/Hello-World (main): " + singleURL + "\n" +
		"Compare: https://github.com/octocat/Hello-World/compare/" + before + "..." + singleHead
	if got, ok := FormatEvent(singleEvent, ""); !ok || got != wantSingle {
		t.Errorf("single commit format = %q, %v\nwant %q", got, ok, wantSingle)
	}

	multiBefore := strings.Repeat("a", 40)
	multiHead := strings.Repeat("b", 40)
	multiEvent := testGHEvent(t, "2", "PushEvent", "alice", "User", testRepo, github.PushPayload{
		Ref:    "refs/heads/main",
		Before: multiBefore,
		Head:   multiHead,
		Size:   2,
		Commits: []github.PushCommit{
			{SHA: strings.Repeat("d", 40), Message: "Fix login bug"},
			{SHA: strings.Repeat("e", 40), Message: "Add tests\nwith details"},
		},
	})
	wantMulti := "alice pushed 2 commits to octocat/Hello-World (main)\n" +
		"ddddddd Fix login bug\n" +
		"eeeeeee Add tests\n" +
		"Compare: https://github.com/octocat/Hello-World/compare/" + multiBefore + "..." + multiHead
	if got, ok := FormatEvent(multiEvent, ""); !ok || got != wantMulti {
		t.Errorf("multi commit format = %q, %v\nwant %q", got, ok, wantMulti)
	}
}

func TestFormatEventPushTagAndBranchCreation(t *testing.T) {
	head := strings.Repeat("3", 40)
	zero := strings.Repeat("0", 40)

	tagEvent := testGHEvent(t, "10", "PushEvent", "alice", "User", testRepo, github.PushPayload{
		Ref:    "refs/tags/v1.0.0",
		Before: zero,
		Head:   head,
		Size:   0,
	})
	wantTag := "alice tagged v1.0.0 in octocat/Hello-World\nhttps://github.com/octocat/Hello-World/releases/tag/v1.0.0"
	if got, ok := FormatEvent(tagEvent, ""); !ok || got != wantTag {
		t.Errorf("tag push format = %q, %v\nwant %q", got, ok, wantTag)
	}

	branchEvent := testGHEvent(t, "11", "PushEvent", "alice", "User", testRepo, github.PushPayload{
		Ref:    "refs/heads/feature/x",
		Before: zero,
		Head:   head,
		Size:   1,
		Commits: []github.PushCommit{{
			SHA:     head,
			Message: "Start feature",
		}},
	})
	wantBranch := "alice created commit Start feature\n" +
		"3333333 in octocat/Hello-World (feature/x): https://github.com/octocat/Hello-World/commit/" + head + "\n" +
		"Commits: https://github.com/octocat/Hello-World/commits/feature/x"
	if got, ok := FormatEvent(branchEvent, ""); !ok || got != wantBranch {
		t.Errorf("branch creation format = %q, %v\nwant %q", got, ok, wantBranch)
	}
}

func TestFormatEventPushSkipsNoiseAndEmptyEvents(t *testing.T) {
	head := strings.Repeat("4", 40)
	zero := strings.Repeat("0", 40)
	valid := github.PushPayload{
		Ref:     "refs/heads/main",
		Before:  strings.Repeat("5", 40),
		Head:    head,
		Size:    1,
		Commits: []github.PushCommit{{SHA: head, Message: "Work"}},
	}
	botSender := valid
	botSender.Sender = &github.User{Login: "github-actions[bot]", Type: "Bot"}
	deletion := github.PushPayload{Ref: "refs/heads/main", Before: strings.Repeat("5", 40), Head: zero, Size: 0}
	noCommits := github.PushPayload{Ref: "refs/heads/main", Before: strings.Repeat("5", 40), Head: head, Size: 0}
	tagDelete := github.PushPayload{Ref: "refs/tags/v1.0.0", Before: head, Head: zero}

	tests := []struct {
		name  string
		event github.Event
	}{
		{"bot actor", testGHEvent(t, "20", "PushEvent", "dependabot[bot]", "Bot", testRepo, valid)},
		{"bot sender", testGHEvent(t, "21", "PushEvent", "alice", "User", testRepo, botSender)},
		{"branch deletion", testGHEvent(t, "22", "PushEvent", "alice", "User", testRepo, deletion)},
		{"no commits", testGHEvent(t, "23", "PushEvent", "alice", "User", testRepo, noCommits)},
		{"tag deletion", testGHEvent(t, "24", "PushEvent", "alice", "User", testRepo, tagDelete)},
		{"no actor", testGHEvent(t, "25", "PushEvent", "", "User", testRepo, valid)},
		{
			"invalid payload",
			github.Event{ID: "26", Type: "PushEvent", Repo: github.Repo{Name: testRepo}, Payload: json.RawMessage("{")},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := FormatEvent(tc.event, ""); ok {
				t.Errorf("FormatEvent = %q, true; want skipped", got)
			}
		})
	}
}

func TestFormatEventPushLimitsLongPosts(t *testing.T) {
	before := strings.Repeat("6", 40)
	head := strings.Repeat("7", 40)
	commits := make([]github.PushCommit, 0, 80)
	for i := 0; i < 80; i++ {
		commits = append(commits, github.PushCommit{
			SHA:     strings.Repeat("8", 40),
			Message: strings.Repeat("x", 150) + "\nbody line",
		})
	}
	event := testGHEvent(t, "30", "PushEvent", "alice", "User", testRepo, github.PushPayload{
		Ref:     "refs/heads/main",
		Before:  before,
		Head:    head,
		Size:    len(commits),
		Commits: commits,
	})
	got, ok := FormatEvent(event, "")
	if !ok {
		t.Fatal("FormatEvent skipped a valid push")
	}
	if count := utf8.RuneCountInString(got); count > maxMessageRunes {
		t.Errorf("message has %d runes, want <= %d", count, maxMessageRunes)
	}
	if !strings.Contains(got, strings.Repeat("x", 97)+"...") {
		t.Error("commit message was not truncated with an ellipsis")
	}
	if strings.Contains(got, "\nbody line") {
		t.Error("commit message kept text after the first line")
	}
	if !strings.Contains(got, "more commits.") || !strings.Contains(got, "Compare: ") {
		t.Errorf("long push is missing the truncation note or compare link:\n%s", got)
	}
}

func TestFormatEventRelease(t *testing.T) {
	payload := github.ReleasePayload{
		Action: "published",
		Release: github.Release{
			TagName: "v1.2.0",
			Name:    "Version 1.2.0",
			HTMLURL: "https://github.com/octocat/Hello-World/releases/tag/v1.2.0",
			Author:  &github.User{Login: "alice", Type: "User"},
		},
	}
	event := testGHEvent(t, "40", "ReleaseEvent", "alice", "User", testRepo, payload)
	want := "alice released Version 1.2.0 in octocat/Hello-World\n" +
		"Tag: v1.2.0\n" +
		"https://github.com/octocat/Hello-World/releases/tag/v1.2.0"
	if got, ok := FormatEvent(event, ""); !ok || got != want {
		t.Errorf("release format = %q, %v\nwant %q", got, ok, want)
	}

	fallback := github.ReleasePayload{
		Action:  "released",
		Release: github.Release{TagName: "v2.0.0"},
	}
	event = testGHEvent(t, "41", "ReleaseEvent", "alice", "User", testRepo, fallback)
	want = "alice released v2.0.0 in octocat/Hello-World\n" +
		"Tag: v2.0.0\n" +
		"https://github.com/octocat/Hello-World/releases/tag/v2.0.0"
	if got, ok := FormatEvent(event, ""); !ok || got != want {
		t.Errorf("fallback release format = %q, %v\nwant %q", got, ok, want)
	}

	edited := payload
	edited.Action = "edited"
	draft := payload
	draft.Release.Draft = true
	botAuthor := payload
	botAuthor.Release.Author = &github.User{Login: "release-bot[bot]", Type: "Bot"}
	emptyTag := payload
	emptyTag.Release.TagName = ""

	tests := []struct {
		name  string
		event github.Event
	}{
		{"edited", testGHEvent(t, "42", "ReleaseEvent", "alice", "User", testRepo, edited)},
		{"draft", testGHEvent(t, "43", "ReleaseEvent", "alice", "User", testRepo, draft)},
		{"bot actor", testGHEvent(t, "44", "ReleaseEvent", "github-actions[bot]", "Bot", testRepo, payload)},
		{"bot author", testGHEvent(t, "45", "ReleaseEvent", "alice", "User", testRepo, botAuthor)},
		{"empty tag", testGHEvent(t, "46", "ReleaseEvent", "alice", "User", testRepo, emptyTag)},
		{
			"invalid payload",
			github.Event{ID: "47", Type: "ReleaseEvent", Repo: github.Repo{Name: testRepo}, Payload: json.RawMessage("[")},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := FormatEvent(tc.event, ""); ok {
				t.Errorf("FormatEvent = %q, true; want skipped", got)
			}
		})
	}
}

func TestFormatEventIssues(t *testing.T) {
	issueURL := "https://github.com/octocat/Hello-World/issues/12"
	issue := github.Issue{
		Number:  12,
		Title:   "Login fails",
		HTMLURL: issueURL,
		User:    &github.User{Login: "bob", Type: "User"},
	}

	opened := testGHEvent(t, "50", "IssuesEvent", "bob", "User", testRepo, github.IssuesPayload{Action: "opened", Issue: issue})
	wantOpened := "bob opened issue #12 in octocat/Hello-World: Login fails\n" + issueURL
	if got, ok := FormatEvent(opened, ""); !ok || got != wantOpened {
		t.Errorf("opened issue format = %q, %v\nwant %q", got, ok, wantOpened)
	}

	closedByOther := testGHEvent(t, "51", "IssuesEvent", "alice", "User", testRepo, github.IssuesPayload{Action: "closed", Issue: issue})
	wantClosedByOther := "alice closed issue #12 in octocat/Hello-World: Login fails (by bob)\n" + issueURL
	if got, ok := FormatEvent(closedByOther, ""); !ok || got != wantClosedByOther {
		t.Errorf("closed issue format = %q, %v\nwant %q", got, ok, wantClosedByOther)
	}

	closedByAuthor := testGHEvent(t, "52", "IssuesEvent", "bob", "User", testRepo, github.IssuesPayload{Action: "closed", Issue: issue})
	wantClosedByAuthor := "bob closed issue #12 in octocat/Hello-World: Login fails\n" + issueURL
	if got, ok := FormatEvent(closedByAuthor, ""); !ok || got != wantClosedByAuthor {
		t.Errorf("closed by author format = %q, %v\nwant %q", got, ok, wantClosedByAuthor)
	}

	fallbackLink := issue
	fallbackLink.HTMLURL = ""
	event := testGHEvent(t, "53", "IssuesEvent", "bob", "User", testRepo, github.IssuesPayload{Action: "opened", Issue: fallbackLink})
	if got, ok := FormatEvent(event, ""); !ok || !strings.HasSuffix(got, "\n"+issueURL) {
		t.Errorf("fallback issue link = %q, %v", got, ok)
	}

	reopened := testGHEvent(t, "54", "IssuesEvent", "bob", "User", testRepo, github.IssuesPayload{Action: "reopened", Issue: issue})
	noTitleIssue := issue
	noTitleIssue.Title = "  \n "
	noTitle := testGHEvent(t, "55", "IssuesEvent", "bob", "User", testRepo, github.IssuesPayload{Action: "opened", Issue: noTitleIssue})
	for name, event := range map[string]github.Event{"reopened": reopened, "empty title": noTitle} {
		if got, ok := FormatEvent(event, ""); ok {
			t.Errorf("%s: FormatEvent = %q, true; want skipped", name, got)
		}
	}
}

func TestFormatEventPullRequests(t *testing.T) {
	prURL := "https://github.com/octocat/Hello-World/pull/7"
	pr := github.PullRequest{
		Number:  7,
		Title:   "Fix login",
		HTMLURL: prURL,
		User:    &github.User{Login: "bob", Type: "User"},
	}

	opened := testGHEvent(t, "60", "PullRequestEvent", "bob", "User", testRepo, github.PullRequestPayload{Action: "opened", Number: 7, PullRequest: pr})
	wantOpened := "bob opened pull request #7 in octocat/Hello-World: Fix login\n" + prURL
	if got, ok := FormatEvent(opened, ""); !ok || got != wantOpened {
		t.Errorf("opened PR format = %q, %v\nwant %q", got, ok, wantOpened)
	}

	mergedPR := pr
	mergedPR.Merged = true
	mergedByOther := testGHEvent(t, "61", "PullRequestEvent", "alice", "User", testRepo, github.PullRequestPayload{Action: "closed", Number: 7, PullRequest: mergedPR})
	wantMergedByOther := "alice merged pull request #7 in octocat/Hello-World: Fix login (by bob)\n" + prURL
	if got, ok := FormatEvent(mergedByOther, ""); !ok || got != wantMergedByOther {
		t.Errorf("merged PR format = %q, %v\nwant %q", got, ok, wantMergedByOther)
	}

	mergedByAuthor := testGHEvent(t, "62", "PullRequestEvent", "bob", "User", testRepo, github.PullRequestPayload{Action: "closed", Number: 7, PullRequest: mergedPR})
	wantMergedByAuthor := "bob merged pull request #7 in octocat/Hello-World: Fix login\n" + prURL
	if got, ok := FormatEvent(mergedByAuthor, ""); !ok || got != wantMergedByAuthor {
		t.Errorf("merged by author format = %q, %v\nwant %q", got, ok, wantMergedByAuthor)
	}

	closedUnmerged := testGHEvent(t, "63", "PullRequestEvent", "alice", "User", testRepo, github.PullRequestPayload{Action: "closed", Number: 7, PullRequest: pr})
	wantClosed := "alice closed pull request #7 in octocat/Hello-World: Fix login (by bob)\n" + prURL
	if got, ok := FormatEvent(closedUnmerged, ""); !ok || got != wantClosed {
		t.Errorf("closed PR format = %q, %v\nwant %q", got, ok, wantClosed)
	}

	synchronize := testGHEvent(t, "64", "PullRequestEvent", "bob", "User", testRepo, github.PullRequestPayload{Action: "synchronize", Number: 7, PullRequest: pr})
	noTitlePR := pr
	noTitlePR.Title = ""
	noTitle := testGHEvent(t, "65", "PullRequestEvent", "bob", "User", testRepo, github.PullRequestPayload{Action: "opened", Number: 7, PullRequest: noTitlePR})
	for name, event := range map[string]github.Event{"synchronize": synchronize, "empty title": noTitle} {
		if got, ok := FormatEvent(event, ""); ok {
			t.Errorf("%s: FormatEvent = %q, true; want skipped", name, got)
		}
	}
}

func TestFormatEventWatchAndUnsupportedEvents(t *testing.T) {
	starred := testGHEvent(t, "70", "WatchEvent", "carol", "User", testRepo, github.WatchPayload{Action: "started"})
	want := "carol starred octocat/Hello-World\nhttps://github.com/octocat/Hello-World"
	if got, ok := FormatEvent(starred, ""); !ok || got != want {
		t.Errorf("star format = %q, %v\nwant %q", got, ok, want)
	}

	fallback := testGHEvent(t, "71", "WatchEvent", "carol", "User", "", github.WatchPayload{Action: "started"})
	if got, ok := FormatEvent(fallback, testRepo); !ok || got != want {
		t.Errorf("fallback repo star = %q, %v", got, ok)
	}

	senderStar := testGHEvent(t, "72", "WatchEvent", "", "User", testRepo, github.WatchPayload{
		Action: "started",
		Sender: &github.User{Login: "dave", Type: "User"},
	})
	if got, ok := FormatEvent(senderStar, ""); !ok || !strings.HasPrefix(got, "dave starred ") {
		t.Errorf("star with sender fallback = %q, %v", got, ok)
	}

	notStarted := testGHEvent(t, "73", "WatchEvent", "carol", "User", testRepo, github.WatchPayload{Action: "stopped"})
	if got, ok := FormatEvent(notStarted, ""); ok {
		t.Errorf("stopped watch = %q, true; want skipped", got)
	}

	fork := testGHEvent(t, "74", "ForkEvent", "carol", "User", testRepo, map[string]any{"forkee": map[string]any{}})
	if got, ok := FormatEvent(fork, ""); ok {
		t.Errorf("fork event = %q, true; want skipped", got)
	}

	noRepo := testGHEvent(t, "75", "WatchEvent", "carol", "User", "", github.WatchPayload{Action: "started"})
	if got, ok := FormatEvent(noRepo, ""); ok {
		t.Errorf("event without repo = %q, true; want skipped", got)
	}
}

func TestNormalizeRepo(t *testing.T) {
	tests := []struct {
		in   string
		want string
		ok   bool
	}{
		{"octocat/Hello-World", "octocat/hello-world", true},
		{"https://github.com/OctoCat/Hello-World", "octocat/hello-world", true},
		{"https://github.com/OctoCat/Hello-World.git/", "octocat/hello-world", true},
		{"github.com/golang/go/", "golang/go", true},
		{"a/b", "a/b", true},
		{" owner/repo ", "owner/repo", true},
		{"", "", false},
		{"owner", "", false},
		{"owner/repo/extra", "", false},
		{"/repo", "", false},
		{"owner/", "", false},
		{"-owner/repo", "", false},
		{"owner-/repo", "", false},
		{"owner/.", "", false},
		{"owner/..", "", false},
		{"owner/re po", "", false},
		{"owner/repo?x=1", "", false},
		{"owner/repo#readme", "", false},
		{"git@github.com:owner/repo.git", "", false},
	}
	for _, tc := range tests {
		got, ok := normalizeRepo(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("normalizeRepo(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
