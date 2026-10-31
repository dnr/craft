package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseGitHubRemote(t *testing.T) {
	for _, url := range []string{
		"git@github.com:owner/repo.git",
		"git@github.com:owner/repo",
		"ssh://git@github.com/owner/repo.git",
		"https://github.com/owner/repo.git",
		"https://github.com/owner/repo/",
	} {
		owner, repo, err := ParseGitHubRemote(url)
		if assert.NoError(t, err, url) {
			assert.Equal(t, "owner", owner, url)
			assert.Equal(t, "repo", repo, url)
		}
	}

	for _, url := range []string{
		"https://gitlab.com/owner/repo.git",
		"https://github.com/owner",
		"https://github.com/owner/repo/extra",
	} {
		_, _, err := ParseGitHubRemote(url)
		assert.Error(t, err, url)
	}
}
