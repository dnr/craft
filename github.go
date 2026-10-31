package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	"github.com/shurcooL/githubv4"
	"golang.org/x/oauth2"
)

// GitHubClient wraps the GitHub GraphQL client.
type GitHubClient struct {
	client *githubv4.Client
}

// NewGitHubClient creates a new GitHub GraphQL client with the given token.
func NewGitHubClient(token string) *GitHubClient {
	src := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token})
	httpClient := oauth2.NewClient(context.Background(), src)
	return &GitHubClient{client: githubv4.NewClient(httpClient)}
}

// getGitHubToken reads the GitHub token from GITHUB_TOKEN or the gh CLI.
func getGitHubToken() (string, error) {
	if token := os.Getenv("GITHUB_TOKEN"); token != "" {
		return token, nil
	}
	token, err := runCmd("", "gh", "auth", "token", "--hostname", "github.com")
	if err != nil {
		return "", fmt.Errorf("no GITHUB_TOKEN and could not get token from gh: %w", err)
	}
	return token, nil
}

// GraphQL response types for reuse across queries

type gqlPageInfo struct {
	HasNextPage githubv4.Boolean
	EndCursor   githubv4.String
}

type gqlConnection[T any] struct {
	PageInfo gqlPageInfo
	Nodes    []T
}

type gqlActor struct {
	Login     githubv4.String
	AvatarURL githubv4.URI `graphql:"avatarUrl"`
	URL       githubv4.URI `graphql:"url"`
}

type gqlReviewComment struct {
	ID         githubv4.ID
	DatabaseID int64
	Body       githubv4.String
	CreatedAt  githubv4.DateTime
	UpdatedAt  githubv4.DateTime
	Author     gqlActor
}

type gqlReviewThread struct {
	ID                githubv4.ID
	IsResolved        githubv4.Boolean
	IsOutdated        githubv4.Boolean
	Path              githubv4.String
	DiffSide          githubv4.String
	Line              githubv4.Int
	StartLine         *githubv4.Int
	OriginalLine      githubv4.Int
	OriginalStartLine *githubv4.Int
	SubjectType       githubv4.String
	Comments          gqlConnection[gqlReviewComment] `graphql:"comments(first: 100)"`
}

type gqlIssueComment struct {
	ID         githubv4.ID
	DatabaseID int64
	Body       githubv4.String
	CreatedAt  githubv4.DateTime
	UpdatedAt  githubv4.DateTime
	Author     gqlActor
}

type gqlReview struct {
	ID          githubv4.ID
	DatabaseID  int64
	State       githubv4.String
	Body        githubv4.String
	SubmittedAt *githubv4.DateTime
	CreatedAt   githubv4.DateTime
	Author      gqlActor
}

// allNodes returns the nodes of conn plus those of all following pages,
// fetched with fetchPage.
func allNodes[T any](conn gqlConnection[T], fetchPage func(cursor githubv4.String) (gqlConnection[T], error)) ([]T, error) {
	nodes := conn.Nodes
	for conn.PageInfo.HasNextPage {
		var err error
		conn, err = fetchPage(conn.PageInfo.EndCursor)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, conn.Nodes...)
	}
	return nodes, nil
}

// withCursor returns a copy of vars with $cursor set.
func withCursor(vars map[string]any, cursor githubv4.String) map[string]any {
	vars = maps.Clone(vars)
	vars["cursor"] = cursor
	return vars
}

// idString returns the string form of a node ID.
func idString(id githubv4.ID) string {
	s, _ := id.(string)
	return s
}

// FetchPullRequest fetches all PR data including review threads, comments, and reviews.
// Handles pagination for all collections.
func (c *GitHubClient) FetchPullRequest(ctx context.Context, owner, repo string, number int) (*PullRequest, error) {
	// Initial query for PR metadata and first page of everything
	var prQuery struct {
		Repository struct {
			PullRequest struct {
				ID            githubv4.ID
				Number        githubv4.Int
				Title         githubv4.String
				Body          githubv4.String
				State         githubv4.String
				IsDraft       githubv4.Boolean
				BaseRefName   githubv4.String
				HeadRefName   githubv4.String
				BaseRefOid    githubv4.GitObjectID
				HeadRefOid    githubv4.GitObjectID
				Author        gqlActor
				ReviewThreads gqlConnection[gqlReviewThread] `graphql:"reviewThreads(first: 100)"`
				Comments      gqlConnection[gqlIssueComment] `graphql:"comments(first: 100)"`
				Reviews       gqlConnection[gqlReview]       `graphql:"reviews(first: 100)"`
			} `graphql:"pullRequest(number: $number)"`
		} `graphql:"repository(owner: $owner, name: $name)"`
	}

	vars := map[string]any{
		"owner":  githubv4.String(owner),
		"name":   githubv4.String(repo),
		"number": githubv4.Int(number),
	}

	if err := c.client.Query(ctx, &prQuery, vars); err != nil {
		return nil, fmt.Errorf("GraphQL query failed: %w", err)
	}

	ghPR := prQuery.Repository.PullRequest

	// Fetch remaining pages of each collection
	allThreads, err := allNodes(ghPR.ReviewThreads, func(cursor githubv4.String) (gqlConnection[gqlReviewThread], error) {
		var q struct {
			Repository struct {
				PullRequest struct {
					ReviewThreads gqlConnection[gqlReviewThread] `graphql:"reviewThreads(first: 100, after: $cursor)"`
				} `graphql:"pullRequest(number: $number)"`
			} `graphql:"repository(owner: $owner, name: $name)"`
		}
		if err := c.client.Query(ctx, &q, withCursor(vars, cursor)); err != nil {
			return q.Repository.PullRequest.ReviewThreads, fmt.Errorf("fetching review threads page: %w", err)
		}
		return q.Repository.PullRequest.ReviewThreads, nil
	})
	if err != nil {
		return nil, err
	}

	allIssueComments, err := allNodes(ghPR.Comments, func(cursor githubv4.String) (gqlConnection[gqlIssueComment], error) {
		var q struct {
			Repository struct {
				PullRequest struct {
					Comments gqlConnection[gqlIssueComment] `graphql:"comments(first: 100, after: $cursor)"`
				} `graphql:"pullRequest(number: $number)"`
			} `graphql:"repository(owner: $owner, name: $name)"`
		}
		if err := c.client.Query(ctx, &q, withCursor(vars, cursor)); err != nil {
			return q.Repository.PullRequest.Comments, fmt.Errorf("fetching issue comments page: %w", err)
		}
		return q.Repository.PullRequest.Comments, nil
	})
	if err != nil {
		return nil, err
	}

	allReviews, err := allNodes(ghPR.Reviews, func(cursor githubv4.String) (gqlConnection[gqlReview], error) {
		var q struct {
			Repository struct {
				PullRequest struct {
					Reviews gqlConnection[gqlReview] `graphql:"reviews(first: 100, after: $cursor)"`
				} `graphql:"pullRequest(number: $number)"`
			} `graphql:"repository(owner: $owner, name: $name)"`
		}
		if err := c.client.Query(ctx, &q, withCursor(vars, cursor)); err != nil {
			return q.Repository.PullRequest.Reviews, fmt.Errorf("fetching reviews page: %w", err)
		}
		return q.Repository.PullRequest.Reviews, nil
	})
	if err != nil {
		return nil, err
	}

	// Convert to our model
	pr := &PullRequest{
		ID:            idString(ghPR.ID),
		Number:        int(ghPR.Number),
		Title:         string(ghPR.Title),
		Body:          string(ghPR.Body),
		State:         string(ghPR.State),
		IsDraft:       bool(ghPR.IsDraft),
		BaseRefName:   string(ghPR.BaseRefName),
		HeadRefName:   string(ghPR.HeadRefName),
		BaseRefOID:    string(ghPR.BaseRefOid),
		HeadRefOID:    string(ghPR.HeadRefOid),
		LastFetchedAt: time.Now(),
		Author:        convertActor(ghPR.Author),
	}

	for _, t := range allThreads {
		thread, err := c.convertReviewThread(ctx, t)
		if err != nil {
			return nil, err
		}
		pr.ReviewThreads = append(pr.ReviewThreads, thread)
	}
	for _, c := range allIssueComments {
		pr.IssueComments = append(pr.IssueComments, convertIssueComment(c))
	}
	for _, r := range allReviews {
		pr.Reviews = append(pr.Reviews, convertReview(r))
	}

	return pr, nil
}

// convertReviewThread converts a GraphQL thread to our model, fetching more comments if needed
func (c *GitHubClient) convertReviewThread(ctx context.Context, t gqlReviewThread) (ReviewThread, error) {
	thread := ReviewThread{
		ID:           idString(t.ID),
		Path:         string(t.Path),
		DiffSide:     DiffSide(t.DiffSide),
		Line:         int(t.Line),
		OriginalLine: int(t.OriginalLine),
		IsOutdated:   bool(t.IsOutdated),
		IsResolved:   bool(t.IsResolved),
		SubjectType:  SubjectType(t.SubjectType),
	}
	if t.StartLine != nil {
		sl := int(*t.StartLine)
		thread.StartLine = &sl
	}
	if t.OriginalStartLine != nil {
		osl := int(*t.OriginalStartLine)
		thread.OriginalStartLine = &osl
	}

	allComments, err := allNodes(t.Comments, func(cursor githubv4.String) (gqlConnection[gqlReviewComment], error) {
		var q struct {
			Node struct {
				PullRequestReviewThread struct {
					Comments gqlConnection[gqlReviewComment] `graphql:"comments(first: 100, after: $cursor)"`
				} `graphql:"... on PullRequestReviewThread"`
			} `graphql:"node(id: $id)"`
		}
		vars := map[string]any{"id": t.ID, "cursor": cursor}
		if err := c.client.Query(ctx, &q, vars); err != nil {
			return q.Node.PullRequestReviewThread.Comments, fmt.Errorf("fetching thread comments page: %w", err)
		}
		return q.Node.PullRequestReviewThread.Comments, nil
	})
	if err != nil {
		return thread, err
	}

	for _, c := range allComments {
		thread.Comments = append(thread.Comments, convertReviewComment(c))
	}
	return thread, nil
}

// Conversion helpers

func convertActor(a gqlActor) Actor {
	return Actor{
		Login:     string(a.Login),
		AvatarURL: a.AvatarURL.String(),
		URL:       a.URL.String(),
	}
}

func convertReviewComment(c gqlReviewComment) ReviewComment {
	return ReviewComment{
		ID:         idString(c.ID),
		DatabaseID: c.DatabaseID,
		Body:       string(c.Body),
		CreatedAt:  c.CreatedAt.Time,
		UpdatedAt:  c.UpdatedAt.Time,
		Author:     convertActor(c.Author),
	}
}

func convertIssueComment(c gqlIssueComment) IssueComment {
	return IssueComment{
		ID:         idString(c.ID),
		DatabaseID: c.DatabaseID,
		Body:       string(c.Body),
		CreatedAt:  c.CreatedAt.Time,
		UpdatedAt:  c.UpdatedAt.Time,
		Author:     convertActor(c.Author),
	}
}

func convertReview(r gqlReview) Review {
	review := Review{
		ID:         idString(r.ID),
		DatabaseID: r.DatabaseID,
		State:      ReviewState(r.State),
		Body:       string(r.Body),
		CreatedAt:  r.CreatedAt.Time,
		Author:     convertActor(r.Author),
	}
	if r.SubmittedAt != nil {
		t := r.SubmittedAt.Time
		review.SubmittedAt = &t
	}
	return review
}

// addReviewThreadReply adds a reply to an existing thread as part of a pending review.
func (c *GitHubClient) addReviewThreadReply(ctx context.Context, reviewID githubv4.ID, threadID, body string) error {
	var mutation struct {
		AddPullRequestReviewThreadReply struct {
			Comment struct {
				ID githubv4.ID
			}
		} `graphql:"addPullRequestReviewThreadReply(input: $input)"`
	}

	input := githubv4.AddPullRequestReviewThreadReplyInput{
		PullRequestReviewThreadID: githubv4.ID(threadID),
		Body:                      githubv4.String(body),
		PullRequestReviewID:       &reviewID,
	}

	if err := c.client.Mutate(ctx, &mutation, input, nil); err != nil {
		return fmt.Errorf("addPullRequestReviewThreadReply mutation failed: %w", err)
	}
	return nil
}

// getPendingReview checks if there's an existing pending review.
// Returns the review ID (if any), whether one exists, and any error.
func (c *GitHubClient) getPendingReview(ctx context.Context, prNodeID string) (githubv4.ID, bool, error) {
	var query struct {
		Node struct {
			PullRequest struct {
				Reviews struct {
					Nodes []struct {
						ID githubv4.ID
					}
				} `graphql:"reviews(first: 1, states: PENDING)"`
			} `graphql:"... on PullRequest"`
		} `graphql:"node(id: $id)"`
	}

	vars := map[string]any{
		"id": githubv4.ID(prNodeID),
	}

	if err := c.client.Query(ctx, &query, vars); err != nil {
		return nil, false, fmt.Errorf("checking for pending review: %w", err)
	}

	if nodes := query.Node.PullRequest.Reviews.Nodes; len(nodes) > 0 {
		return nodes[0].ID, true, nil
	}
	return nil, false, nil
}

// deletePendingReview deletes a pending review.
func (c *GitHubClient) deletePendingReview(ctx context.Context, reviewID githubv4.ID) error {
	var mutation struct {
		DeletePullRequestReview struct {
			PullRequestReview struct {
				ID githubv4.ID
			}
		} `graphql:"deletePullRequestReview(input: $input)"`
	}

	input := githubv4.DeletePullRequestReviewInput{
		PullRequestReviewID: reviewID,
	}

	return c.client.Mutate(ctx, &mutation, input, nil)
}

// startReviewWithThreads creates a new pending review with threads and returns its ID.
// This works around a GitHub bug where adding threads to an existing review fails silently.
func (c *GitHubClient) startReviewWithThreads(ctx context.Context, prNodeID, commitOID string, threads []NewThreadInfo) (githubv4.ID, error) {
	var mutation struct {
		AddPullRequestReview struct {
			PullRequestReview struct {
				ID githubv4.ID
			}
		} `graphql:"addPullRequestReview(input: $input)"`
	}

	prID := githubv4.ID(prNodeID)
	commit := githubv4.GitObjectID(commitOID)

	input := githubv4.AddPullRequestReviewInput{
		PullRequestID: &prID,
		CommitOID:     &commit,
	}

	if len(threads) > 0 {
		draftThreads := make([]*githubv4.DraftPullRequestReviewThread, len(threads))
		for i, t := range threads {
			side := githubv4.DiffSide(t.Side)
			dt := &githubv4.DraftPullRequestReviewThread{
				Path: githubv4.String(t.Path),
				Line: githubv4.Int(t.Line),
				Body: githubv4.String(t.Body),
				Side: &side,
			}
			if t.StartLine != nil {
				startLine := githubv4.Int(*t.StartLine)
				dt.StartLine = &startLine
			}
			draftThreads[i] = dt
		}
		input.Threads = &draftThreads
	}

	if err := c.client.Mutate(ctx, &mutation, input, nil); err != nil {
		return nil, err
	}

	return mutation.AddPullRequestReview.PullRequestReview.ID, nil
}

// updateReviewBody sets the body of a pending review.
func (c *GitHubClient) updateReviewBody(ctx context.Context, reviewID githubv4.ID, body string) error {
	var mutation struct {
		UpdatePullRequestReview struct {
			PullRequestReview struct {
				ID githubv4.ID
			}
		} `graphql:"updatePullRequestReview(input: $input)"`
	}

	input := githubv4.UpdatePullRequestReviewInput{
		PullRequestReviewID: reviewID,
		Body:                githubv4.String(body),
	}

	return c.client.Mutate(ctx, &mutation, input, nil)
}

// submitReview submits a pending review with the given event type.
// The body is optional and becomes the top-level review comment.
func (c *GitHubClient) submitReview(ctx context.Context, reviewID githubv4.ID, event githubv4.PullRequestReviewEvent, body string) error {
	var mutation struct {
		SubmitPullRequestReview struct {
			PullRequestReview struct {
				ID githubv4.ID
			}
		} `graphql:"submitPullRequestReview(input: $input)"`
	}

	input := githubv4.SubmitPullRequestReviewInput{
		PullRequestReviewID: &reviewID,
		Event:               event,
	}

	if body != "" {
		bodyVal := githubv4.String(body)
		input.Body = &bodyVal
	}

	return c.client.Mutate(ctx, &mutation, input, nil)
}

// resolveRemote returns the remote name to use, from an explicit override,
// the craft.remoteName config, or "origin" as default.
func resolveRemote(vcs VCS, override string) string {
	if override != "" {
		return override
	}
	remote, _ := vcs.GetConfigValue("craft.remoteName")
	if remote == "" {
		return "origin"
	}
	return remote
}

// getGitHubClientAndRepo creates a GitHubClient and resolves the owner/repo
// from the given remote.
func getGitHubClientAndRepo(vcs VCS, remote string) (*GitHubClient, string, string, error) {
	token, err := getGitHubToken()
	if err != nil {
		return nil, "", "", fmt.Errorf("getting GitHub token: %w", err)
	}
	remoteURL, err := vcs.GetRemoteURL(remote)
	if err != nil {
		return nil, "", "", fmt.Errorf("getting remote URL: %w", err)
	}
	owner, repo, err := ParseGitHubRemote(remoteURL)
	if err != nil {
		return nil, "", "", err
	}
	return NewGitHubClient(token), owner, repo, nil
}

// ParseGitHubRemote extracts owner and repo from a GitHub remote URL.
func ParseGitHubRemote(url string) (owner, repo string, err error) {
	var path string
	found := false
	for _, prefix := range []string{"git@github.com:", "ssh://git@github.com/", "https://github.com/"} {
		if path, found = strings.CutPrefix(url, prefix); found {
			break
		}
	}
	if !found {
		return "", "", fmt.Errorf("not a GitHub URL: %s", url)
	}

	path = strings.TrimSuffix(strings.TrimSuffix(path, "/"), ".git")
	owner, repo, ok := strings.Cut(path, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", fmt.Errorf("invalid GitHub URL: %s", url)
	}
	return owner, repo, nil
}
