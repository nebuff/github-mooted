package github

import "encoding/json"

// Event is one item from GET /repos/{owner}/{repo}/events.
type Event struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Actor     Actor           `json:"actor"`
	Repo      Repo            `json:"repo"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt string          `json:"created_at"`
}

// Actor is the GitHub user or app that caused an event.
type Actor struct {
	ID           int64  `json:"id"`
	Login        string `json:"login"`
	DisplayLogin string `json:"display_login"`
	Type         string `json:"type"`
}

// Repo is the repository in an event. Name is the full "owner/repo" name.
type Repo struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

// User is a GitHub user or app mentioned inside an event payload.
type User struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// PushPayload is the payload of a PushEvent.
type PushPayload struct {
	Ref          string       `json:"ref"`
	Before       string       `json:"before"`
	Head         string       `json:"head"`
	Size         int          `json:"size"`
	DistinctSize int          `json:"distinct_size"`
	Commits      []PushCommit `json:"commits"`
	Sender       *User        `json:"sender"`
}

// PushCommit is one commit in a PushPayload.
type PushCommit struct {
	SHA      string `json:"sha"`
	Message  string `json:"message"`
	URL      string `json:"url"`
	Distinct bool   `json:"distinct"`
}

// ReleasePayload is the payload of a ReleaseEvent.
type ReleasePayload struct {
	Action  string  `json:"action"`
	Release Release `json:"release"`
	Sender  *User   `json:"sender"`
}

// Release is the release in a ReleasePayload.
type Release struct {
	TagName    string `json:"tag_name"`
	Name       string `json:"name"`
	HTMLURL    string `json:"html_url"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Author     *User  `json:"author"`
}

// IssuesPayload is the payload of an IssuesEvent.
type IssuesPayload struct {
	Action string `json:"action"`
	Issue  Issue  `json:"issue"`
	Sender *User  `json:"sender"`
}

// Issue is the issue in an IssuesPayload.
type Issue struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	HTMLURL string `json:"html_url"`
	State   string `json:"state"`
	User    *User  `json:"user"`
}

// PullRequestPayload is the payload of a PullRequestEvent.
type PullRequestPayload struct {
	Action      string      `json:"action"`
	Number      int         `json:"number"`
	PullRequest PullRequest `json:"pull_request"`
	Sender      *User       `json:"sender"`
}

// PullRequest is the pull request in a PullRequestPayload.
type PullRequest struct {
	Number   int    `json:"number"`
	Title    string `json:"title"`
	HTMLURL  string `json:"html_url"`
	State    string `json:"state"`
	Merged   bool   `json:"merged"`
	Draft    bool   `json:"draft"`
	User     *User  `json:"user"`
	MergedBy *User  `json:"merged_by"`
}

// WatchPayload is the payload of a WatchEvent.
type WatchPayload struct {
	Action string `json:"action"`
	Sender *User  `json:"sender"`
}
