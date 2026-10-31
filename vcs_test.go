package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gitTestRepo creates a git repo with one commit containing files.
func gitTestRepo(t *testing.T, files map[string]string) (dir, commit string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir = t.TempDir()
	git := func(args ...string) string {
		out, err := runCmd(dir, "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		require.NoError(t, err)
		return out
	}
	git("init", "-q")
	for name, content := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0644))
	}
	git("add", "-A")
	git("commit", "-q", "-m", "init")
	return dir, git("rev-parse", "HEAD")
}

func TestGitModifiedFilesIncludesWorkingTree(t *testing.T) {
	dir, commit := gitTestRepo(t, map[string]string{"a.go": "a\n", "b.go": "b\n"})
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.go"), []byte("changed\n"), 0644))

	files, err := (&GitRepo{root: dir}).GetModifiedFiles(commit)
	require.NoError(t, err)
	assert.Equal(t, []string{"a.go"}, files)
}

func TestGitFileAtCommitIsExact(t *testing.T) {
	content := "\tindented first line\nlast\n"
	dir, commit := gitTestRepo(t, map[string]string{"a.go": content})

	got, err := (&GitRepo{root: dir}).GetFileAtCommit(commit, "a.go")
	require.NoError(t, err)
	assert.Equal(t, content, got)
}

func TestDetectVCSFromSubdir(t *testing.T) {
	dir, _ := gitTestRepo(t, map[string]string{"sub/a.go": "a\n"})
	resolved, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)

	vcs, err := DetectVCS(filepath.Join(dir, "sub"))
	require.NoError(t, err)
	assert.Equal(t, "git", vcs.Name())
	assert.Equal(t, resolved, vcs.Root())

	if _, err := exec.LookPath("jj"); err != nil {
		return
	}
	_, err = runCmd(dir, "jj", "git", "init", "--colocate")
	require.NoError(t, err)
	vcs, err = DetectVCS(filepath.Join(dir, "sub"))
	require.NoError(t, err)
	assert.Equal(t, "jj", vcs.Name())
	assert.Equal(t, resolved, vcs.Root())
}
