package main

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"
)

var getCmd = &cobra.Command{
	Use:   "get [pr-number]",
	Short: "Fetch a PR and set up for review",
	Long: `Fetches a pull request from GitHub, creates a local branch, and
serializes the PR review state into the source files.

If no PR number is given and you're already on a pr-N branch, it refreshes
that PR.

Examples:
  craft get 123        # Fetch PR #123
  craft get            # Refresh current PR`,
	RunE: runGet,
	Args: cobra.MaximumNArgs(1),
}

var (
	flagGetRemote string
	flagGetForce  bool
)

func init() {
	getCmd.Flags().StringVar(&flagGetRemote, "remote", "", "Git remote name (default: from config or 'origin')")
	getCmd.Flags().BoolVar(&flagGetForce, "force", false, "Force refresh even with uncommitted changes")
	rootCmd.AddCommand(getCmd)
}

func runGet(cmd *cobra.Command, args []string) error {
	// Detect VCS
	vcs, err := DetectVCS(".")
	if err != nil {
		return err
	}
	fmt.Printf("Using %s repository at %s\n", vcs.Name(), vcs.Root())

	// Determine remote and GitHub repo
	remote := resolveRemote(vcs, flagGetRemote)
	client, owner, repo, err := getGitHubClientAndRepo(vcs, remote)
	if err != nil {
		return err
	}
	fmt.Printf("GitHub repo: %s/%s\n", owner, repo)

	// Determine PR number
	var prNumber int
	if len(args) == 1 {
		prNumber, err = strconv.Atoi(args[0])
		if err != nil {
			return fmt.Errorf("invalid PR number: %s", args[0])
		}
	} else {
		prNumber, err = prNumberFromBranch(vcs)
		if err != nil {
			return err
		}
	}
	fmt.Printf("PR number: %d\n", prNumber)

	// Check for uncommitted changes
	if !flagGetForce {
		hasChanges, err := vcs.HasUncommittedChanges()
		if err != nil {
			return fmt.Errorf("checking for uncommitted changes: %w", err)
		}
		if hasChanges {
			return fmt.Errorf("uncommitted changes detected; commit/send first, or use --force to proceed anyway")
		}
	}

	// Fetch PR data from GitHub API
	fmt.Print("Fetching PR data from GitHub... ")
	pr, err := client.FetchPullRequest(cmd.Context(), owner, repo, prNumber)
	if err != nil {
		return fmt.Errorf("fetching PR: %w", err)
	}
	fmt.Println("done")
	fmt.Printf("PR: %s\n", pr.Title)
	fmt.Printf("Head: %s (%s)\n", pr.HeadRefName, shortOID(pr.HeadRefOID))

	// Fetch the PR branch from remote
	fmt.Print("Fetching PR branch... ")
	if err := vcs.FetchPRBranch(remote, prNumber); err != nil {
		return fmt.Errorf("fetching PR branch: %w", err)
	}
	fmt.Println("done")

	// GitHub's baseRefOid is the tip of the base branch at some point in time,
	// not the fork point, so diffing against it shows unrelated changes. Fetch
	// the base branch and compute the real merge base instead.
	fmt.Printf("Fetching base branch %s... ", pr.BaseRefName)
	if base, err := fetchForkPoint(vcs, remote, pr); err != nil {
		fmt.Printf("failed, using GitHub's base %s: %v\n", pr.BaseRefOID, err)
	} else {
		pr.BaseRefOID = base
		fmt.Printf("done, base %s\n", shortOID(base))
	}

	// Create/switch to local branch
	fmt.Print("Switching to local branch... ")
	if err := vcs.CreateAndSwitchBranch(prNumber, pr.HeadRefOID); err != nil {
		return fmt.Errorf("creating branch: %w", err)
	}
	fmt.Println("done")

	// Serialize PR state to files
	fmt.Print("Serializing PR state... ")
	opts := SerializeOptions{FS: DirFS(vcs.Root()), VCS: vcs}
	if err := Serialize(pr, opts); err != nil {
		return fmt.Errorf("serializing: %w", err)
	}
	fmt.Println("done")

	// Commit the changes
	fmt.Print("Committing... ")
	commitMsg := fmt.Sprintf("craft: PR #%d state\n\n%s", prNumber, pr.Title)
	if err := vcs.Commit(commitMsg); err != nil {
		return fmt.Errorf("committing: %w", err)
	}
	fmt.Println("done")

	// Summary
	fmt.Printf("\nReady for review on branch pr-%d\n", prNumber)
	fmt.Printf("  %d review threads\n", len(pr.ReviewThreads))
	fmt.Printf("  %d issue comments\n", len(pr.IssueComments))

	return nil
}

func fetchForkPoint(vcs VCS, remote string, pr *PullRequest) (string, error) {
	if err := vcs.FetchBaseBranch(remote, pr.BaseRefName); err != nil {
		return "", err
	}
	base, err := vcs.ForkPoint(pr.HeadRefOID, remote, pr.BaseRefName)
	if err != nil {
		return "", err
	}
	if base == "" {
		return "", fmt.Errorf("no common ancestor found")
	}
	return base, nil
}
