package bot

import (
	"regexp"
	"strings"
)

var (
	ownerPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
	repoPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

// normalizeRepo accepts owner/repo and GitHub URLs. It returns the canonical
// lowercase owner/repo form.
func normalizeRepo(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	lower := strings.ToLower(s)
	for _, prefix := range []string{"https://github.com/", "http://github.com/", "github.com/"} {
		if strings.HasPrefix(lower, prefix) {
			s = s[len(prefix):]
			break
		}
	}
	s = strings.Trim(s, "/")
	if strings.HasSuffix(strings.ToLower(s), ".git") {
		s = strings.TrimRight(s[:len(s)-4], "/")
	}
	parts := strings.Split(s, "/")
	if len(parts) != 2 {
		return "", false
	}
	owner, repo := parts[0], parts[1]
	if !ownerPattern.MatchString(owner) || !repoPattern.MatchString(repo) {
		return "", false
	}
	if repo == "." || repo == ".." {
		return "", false
	}
	return strings.ToLower(owner) + "/" + strings.ToLower(repo), true
}
