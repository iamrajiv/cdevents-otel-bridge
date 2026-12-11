/*
Package scm holds the small amount of source-control knowledge the bridge
needs: how to turn a repository reference into a browsable URL and how to
build a compare link between two commits on the common hosting providers.

Repository references arrive in many forms ("github.com/org/repo",
"https://github.com/org/repo.git", "git@github.com:org/repo.git"). NormalizeURL
reduces them all to "https://host/path" without the .git suffix, which is the
form OpenTelemetry's vcs.repository.url.full attribute expects.
*/
package scm

import (
	"net/url"
	"strings"
)

func NormalizeURL(repository string) string {
	repo := strings.TrimSpace(repository)
	if repo == "" {
		return ""
	}

	if strings.HasPrefix(repo, "git@") {
		repo = strings.TrimPrefix(repo, "git@")
		repo = strings.Replace(repo, ":", "/", 1)
		repo = "https://" + repo
	}

	if !strings.Contains(repo, "://") {
		if !strings.Contains(repo, ".") || strings.HasPrefix(repo, "/") {
			return ""
		}
		repo = "https://" + repo
	}

	parsed, err := url.Parse(repo)
	if err != nil || parsed.Host == "" {
		return ""
	}
	if parsed.Scheme == "http" || parsed.Scheme == "ssh" || parsed.Scheme == "git" {
		parsed.Scheme = "https"
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	parsed.Path = strings.TrimSuffix(strings.TrimRight(parsed.Path, "/"), ".git")

	return parsed.String()
}

func RepositoryName(repository string) string {
	normalized := NormalizeURL(repository)
	if normalized == "" {
		return ""
	}
	parsed, err := url.Parse(normalized)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) == 0 || parts[len(parts)-1] == "" {
		return ""
	}
	return parts[len(parts)-1]
}

func CompareURL(repository, base, head string) string {
	if base == "" || head == "" || base == head {
		return ""
	}

	normalized := NormalizeURL(repository)
	if normalized == "" {
		return ""
	}
	parsed, err := url.Parse(normalized)
	if err != nil {
		return ""
	}

	host := strings.ToLower(parsed.Host)
	switch {
	case host == "github.com" || strings.HasPrefix(host, "github."):
		return normalized + "/compare/" + base + "..." + head
	case strings.Contains(host, "gitlab"):
		return normalized + "/-/compare/" + base + "..." + head
	case host == "bitbucket.org":
		return normalized + "/branches/compare/" + head + ".." + base
	case strings.Contains(host, "gitea") || strings.Contains(host, "codeberg") || strings.Contains(host, "forgejo"):
		return normalized + "/compare/" + base + "..." + head
	case strings.Contains(host, "dev.azure.com") || strings.Contains(host, "visualstudio.com"):
		return normalized + "/branchCompare?baseVersion=GC" + base + "&targetVersion=GC" + head
	}
	return ""
}
