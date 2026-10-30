package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// VCS abstracts version control operations for git and jj.
type VCS interface {
	// Name returns "git" or "jj"
	Name() string

	// Root returns the repository root directory
	Root() string

	// HasUncommittedChanges returns true if there are uncommitted changes
	HasUncommittedChanges() (bool, error)

	// FetchPRBranch fetches the PR branch from the remote
	FetchPRBranch(remote string, prNumber int) error

	// FetchBaseBranch fetches the PR's base branch into its remote-tracking ref
	FetchBaseBranch(remote, branch string) error

	// ForkPoint returns the merge base of commit and the remote-tracking branch
	// remote/branch, i.e. the commit the PR diff should be computed against.
	ForkPoint(commit, remote, branch string) (string, error)

	// CreateAndSwitchBranch creates a local branch for the PR and switches to it.
	// If the branch exists, it resets it to the fetched PR head.
	CreateAndSwitchBranch(prNumber int, commitOID string) error

	// Commit creates a commit with the given message.
	// In jj, this creates a new change on top of the current one.
	Commit(message string) error

	// GetRemoteURL returns the URL of the given remote
	GetRemoteURL(remote string) (string, error)

	// GetCurrentBranch returns the current branch name (or bookmark in jj)
	GetCurrentBranch() (string, error)

	// GetConfigValue returns a git/jj config value
	GetConfigValue(key string) (string, error)

	// GetModifiedFiles returns files modified between commit and HEAD/current
	GetModifiedFiles(commit string) ([]string, error)

	// GetFileDiff returns unified diff for a file between commit and HEAD/current
	GetFileDiff(commit, path string) (string, error)

	// GetFileAtCommit returns file content at a specific commit
	GetFileAtCommit(commit, path string) (string, error)

	// ListFiles returns all tracked files in the repository
	ListFiles() ([]string, error)
}

// DetectVCS detects whether the current directory is a git or jj repo.
func DetectVCS(dir string) (VCS, error) {
	// Check for jj first (it can colocate with git)
	if _, err := os.Stat(filepath.Join(dir, ".jj")); err == nil {
		return &JJRepo{root: dir}, nil
	}

	// Check for git
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err == nil {
		return &GitRepo{root: strings.TrimSpace(string(out))}, nil
	}

	return nil, fmt.Errorf("not a git or jj repository")
}

// GitRepo implements VCS for git repositories.
type GitRepo struct {
	root string
}

func (g *GitRepo) Name() string { return "git" }
func (g *GitRepo) Root() string { return g.root }

func (g *GitRepo) run(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = g.root
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), string(exitErr.Stderr))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (g *GitRepo) runNoOutput(args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Dir = g.root
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func (g *GitRepo) HasUncommittedChanges() (bool, error) {
	out, err := g.run("status", "--porcelain")
	if err != nil {
		return false, err
	}
	return out != "", nil
}

func (g *GitRepo) FetchPRBranch(remote string, prNumber int) error {
	// Fetch the PR head ref
	refspec := fmt.Sprintf("refs/pull/%d/head", prNumber)
	return g.runNoOutput("fetch", remote, refspec)
}

func (g *GitRepo) FetchBaseBranch(remote, branch string) error {
	refspec := fmt.Sprintf("+refs/heads/%s:refs/remotes/%s/%s", branch, remote, branch)
	return g.runNoOutput("fetch", remote, refspec)
}

func (g *GitRepo) ForkPoint(commit, remote, branch string) (string, error) {
	return g.run("merge-base", commit, fmt.Sprintf("refs/remotes/%s/%s", remote, branch))
}

func (g *GitRepo) CreateAndSwitchBranch(prNumber int, commitOID string) error {
	branchName := fmt.Sprintf("pr-%d", prNumber)
	return g.runNoOutput("switch", "-C", branchName, commitOID)
}

func (g *GitRepo) Commit(message string) error {
	// Stage all changes
	if err := g.runNoOutput("add", "-A"); err != nil {
		return err
	}
	// Commit (allow empty in case nothing changed)
	return g.runNoOutput("commit", "--allow-empty", "-m", message)
}

func (g *GitRepo) GetRemoteURL(remote string) (string, error) {
	return g.run("remote", "get-url", remote)
}

func (g *GitRepo) GetCurrentBranch() (string, error) {
	return g.run("rev-parse", "--abbrev-ref", "HEAD")
}

func (g *GitRepo) GetConfigValue(key string) (string, error) {
	return g.run("config", "--get", key)
}

func (g *GitRepo) GetModifiedFiles(commit string) ([]string, error) {
	out, err := g.run("diff", "--name-only", commit, "HEAD")
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	return strings.Split(out, "\n"), nil
}

func (g *GitRepo) GetFileDiff(commit, path string) (string, error) {
	return g.run("diff", "-U0", "-w", commit, "HEAD", "--", path)
}

func (g *GitRepo) GetFileAtCommit(commit, path string) (string, error) {
	return g.run("show", commit+":"+path)
}

func (g *GitRepo) ListFiles() ([]string, error) {
	out, err := g.run("ls-files")
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	return strings.Split(out, "\n"), nil
}

// JJRepo implements VCS for jj repositories.
type JJRepo struct {
	root string
}

func (j *JJRepo) Name() string { return "jj" }
func (j *JJRepo) Root() string { return j.root }

func (j *JJRepo) run(args ...string) (string, error) {
	cmd := exec.Command("jj", args...)
	cmd.Dir = j.root
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("jj %s: %s", strings.Join(args, " "), string(exitErr.Stderr))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (j *JJRepo) runNoOutput(args ...string) error {
	cmd := exec.Command("jj", args...)
	cmd.Dir = j.root
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// runGit runs a git command in the default workspace (where .git lives).
// This handles alternative jj workspaces that don't have a colocated .git.
func (j *JJRepo) runGit(args ...string) (string, error) {
	gitWorkdir, err := j.findGitWorkdir()
	if err != nil {
		return "", fmt.Errorf("finding git workdir: %w", err)
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = gitWorkdir
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), string(exitErr.Stderr))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// runGitNoOutput runs a git command in the default workspace with stdout/stderr visible.
func (j *JJRepo) runGitNoOutput(args ...string) error {
	gitWorkdir, err := j.findGitWorkdir()
	if err != nil {
		return fmt.Errorf("finding git workdir: %w", err)
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = gitWorkdir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func (j *JJRepo) HasUncommittedChanges() (bool, error) {
	// There is no such thing in jj.
	return false, nil
}

func (j *JJRepo) FetchPRBranch(remote string, prNumber int) error {
	refspec := fmt.Sprintf("refs/pull/%d/head:pr-%d", prNumber, prNumber)
	if err := j.runGitNoOutput("fetch", "--force", remote, refspec); err != nil {
		return err
	}
	return j.runNoOutput("git", "import")
}

func (j *JJRepo) FetchBaseBranch(remote, branch string) error {
	refspec := fmt.Sprintf("+refs/heads/%s:refs/remotes/%s/%s", branch, remote, branch)
	if err := j.runGitNoOutput("fetch", remote, refspec); err != nil {
		return err
	}
	return j.runNoOutput("git", "import")
}

func (j *JJRepo) ForkPoint(commit, remote, branch string) (string, error) {
	revset := fmt.Sprintf(`fork_point(%s | remote_bookmarks(exact:%q, exact:%q))`, commit, branch, remote)
	return j.run("log", "-r", revset, "--no-graph", "-T", "commit_id")
}

// findGitWorkdir returns the directory containing the colocated .git directory.
// In the default workspace, this is j.root. In alternative workspaces, we need
// to follow the .jj/repo file to find the default workspace.
func (j *JJRepo) findGitWorkdir() (string, error) {
	jjRepo := filepath.Join(j.root, ".jj", "repo")
	info, err := os.Lstat(jjRepo)
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", jjRepo, err)
	}

	if info.IsDir() {
		// We're in the default workspace
		return j.root, nil
	}

	// It's a file containing the path to the default workspace's .jj/repo
	content, err := os.ReadFile(jjRepo)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", jjRepo, err)
	}

	repoPath := strings.TrimSpace(string(content))
	// Strip the .jj/repo suffix to get the workspace root
	if !strings.HasSuffix(repoPath, filepath.Join(".jj", "repo")) {
		return "", fmt.Errorf("unexpected repo path format: %s", repoPath)
	}
	gitBase := strings.TrimSuffix(repoPath, filepath.Join(".jj", "repo"))
	gitBase = strings.TrimRight(gitBase, "/")
	// fmt.Println("Alternative workspace, using git directory at", gitBase)
	return gitBase, nil
}

func (j *JJRepo) CreateAndSwitchBranch(prNumber int, commitOID string) error {
	bookmarkName := fmt.Sprintf("pr-%d", prNumber)

	// Set or move the bookmark to the new change
	// First try to move existing bookmark, if that fails, create it
	if err := j.runNoOutput("bookmark", "set", "--allow-backwards", "-r", commitOID, bookmarkName); err != nil {
		// Bookmark might not exist, try create
		err = j.runNoOutput("bookmark", "create", "-r", commitOID, bookmarkName)
		if err != nil {
			return err
		}
	}

	// Create a new change at the commit
	if err := j.runNoOutput("new", "-m", "craft: pending review", commitOID); err != nil {
		return err
	}

	// Clean up old craft changes from previous get/send cycles
	abandonRevset := fmt.Sprintf(
		`bookmarks("%s"):: & mutable() & mine() & description(glob:"craft:*") ~ ::@`,
		bookmarkName)
	j.run("abandon", "-r", abandonRevset) // ignore errors - revset might match nothing

	return nil
}

func (j *JJRepo) Commit(message string) error {
	// In jj, we describe the current change and then create a new one
	if err := j.runNoOutput("describe", "-m", message); err != nil {
		return err
	}
	// Create a new empty change on top
	return j.runNoOutput("new")
}

func (j *JJRepo) GetRemoteURL(remote string) (string, error) {
	return j.runGit("remote", "get-url", remote)
}

func (j *JJRepo) GetCurrentBranch() (string, error) {
	// Get bookmarks pointing to current change
	return j.run("log", "-r", "heads(bookmarks(glob:'pr-*') & ..@)", "--no-graph",
		"-T", "bookmarks.map(|b| if(b.name().starts_with('pr-'),b.name())).join('')")
}

func (j *JJRepo) GetConfigValue(key string) (string, error) {
	// Try jj config first, fall back to git config
	out, err := j.run("config", "get", key)
	if err == nil {
		return out, nil
	}
	// Fall back to git config for things like craft.remoteName
	return j.runGit("config", "--get", key)
}

func (j *JJRepo) GetModifiedFiles(commit string) ([]string, error) {
	out, err := j.run("diff", "--summary", "--from", commit, "--to", "@")
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	// jj diff --summary format: "M path" or "A path" etc.
	var files []string
	for _, line := range strings.Split(out, "\n") {
		parts := strings.SplitN(line, " ", 2)
		if len(parts) == 2 {
			files = append(files, parts[1])
		}
	}
	return files, nil
}

func (j *JJRepo) GetFileDiff(commit, path string) (string, error) {
	return j.run("diff", "--git", "--context", "0", "-w", "--from", commit, "--to", "@", path)
}

func (j *JJRepo) GetFileAtCommit(commit, path string) (string, error) {
	return j.run("file", "show", "-r", commit, path)
}

func (j *JJRepo) ListFiles() ([]string, error) {
	out, err := j.run("file", "list")
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	return strings.Split(out, "\n"), nil
}


// prNumberFromBranch returns the PR number from the current pr-N branch.
func prNumberFromBranch(vcs VCS) (int, error) {
	branch, err := vcs.GetCurrentBranch()
	if err != nil {
		return 0, fmt.Errorf("getting current branch: %w", err)
	}
	if !strings.HasPrefix(branch, "pr-") {
		return 0, fmt.Errorf("not on a pr-N branch (current: %s)", branch)
	}
	n, err := strconv.Atoi(strings.TrimPrefix(branch, "pr-"))
	if err != nil {
		return 0, fmt.Errorf("invalid branch name: %s", branch)
	}
	return n, nil
}
