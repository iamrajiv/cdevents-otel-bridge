/*
Unit tests for repository URL normalization and compare links.
*/
package scm

import "testing"

func TestNormalizeURL(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"github.com/org/repo", "https://github.com/org/repo"},
		{"https://github.com/org/repo.git", "https://github.com/org/repo"},
		{"http://gitlab.example.com/group/sub/repo/", "https://gitlab.example.com/group/sub/repo"},
		{"git@github.com:org/repo.git", "https://github.com/org/repo"},
		{"ssh://git@bitbucket.org/team/repo.git", "https://bitbucket.org/team/repo"},
		{"https://user:token@github.com/org/repo?x=1#frag", "https://github.com/org/repo"},
		{"my-app", ""},
		{"/local/path", ""},
		{"", ""},
	}
	for _, tt := range tests {
		if got := NormalizeURL(tt.in); got != tt.want {
			t.Errorf("NormalizeURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestRepositoryName(t *testing.T) {
	if got := RepositoryName("git@github.com:org/checkout.git"); got != "checkout" {
		t.Errorf("RepositoryName = %q, want checkout", got)
	}
	if got := RepositoryName("not a repo"); got != "" {
		t.Errorf("RepositoryName = %q, want empty", got)
	}
}

func TestCompareURL(t *testing.T) {
	tests := []struct {
		repo, base, head, want string
	}{
		{"github.com/org/repo", "aaa", "bbb", "https://github.com/org/repo/compare/aaa...bbb"},
		{"https://gitlab.com/group/repo.git", "aaa", "bbb", "https://gitlab.com/group/repo/-/compare/aaa...bbb"},
		{"https://gitlab.example.internal/g/r", "aaa", "bbb", "https://gitlab.example.internal/g/r/-/compare/aaa...bbb"},
		{"https://bitbucket.org/team/repo", "aaa", "bbb", "https://bitbucket.org/team/repo/branches/compare/bbb..aaa"},
		{"https://codeberg.org/o/r", "aaa", "bbb", "https://codeberg.org/o/r/compare/aaa...bbb"},
		{"https://dev.azure.com/org/project/_git/repo", "aaa", "bbb", "https://dev.azure.com/org/project/_git/repo/branchCompare?baseVersion=GCaaa&targetVersion=GCbbb"},
		{"https://unknown.example.com/o/r", "aaa", "bbb", ""},
		{"github.com/org/repo", "aaa", "aaa", ""},
		{"github.com/org/repo", "", "bbb", ""},
		{"", "aaa", "bbb", ""},
	}
	for _, tt := range tests {
		if got := CompareURL(tt.repo, tt.base, tt.head); got != tt.want {
			t.Errorf("CompareURL(%q,%q,%q) = %q, want %q", tt.repo, tt.base, tt.head, got, tt.want)
		}
	}
}
