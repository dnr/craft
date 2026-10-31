package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/shurcooL/githubv4"
)

// ReviewToSend contains all the new comments to send in a review.
type ReviewToSend struct {
	NewThreads []NewThreadInfo
	Replies    []ReplyInfo
	Body       string // PR-level comment (at most one)
	Event      githubv4.PullRequestReviewEvent
	Pending    bool // Leave the review pending instead of submitting it (Event is ignored)
}

type NewThreadInfo struct {
	Path      string
	Line      int
	StartLine *int // Start line for multi-line comments (nil for single line)
	Side      DiffSide
	Body      string
}

type ReplyInfo struct {
	ThreadPath     string
	ThreadLine     int
	Body           string
	FirstCommentID string // Node ID of the first comment in the thread, used to find the thread
}

// CollectNewComments extracts new comments from a PullRequest into a ReviewToSend.
// Returns an error for new comments that can't be sent.
func CollectNewComments(pr *PullRequest) (*ReviewToSend, error) {
	review := &ReviewToSend{
		Event: githubv4.PullRequestReviewEventComment,
	}

	for _, thread := range pr.ReviewThreads {
		if len(thread.Comments) == 0 {
			continue
		}

		// Thread IDs aren't round-tripped through serialization, but comment IDs
		// are, so the first comment's ID distinguishes new threads from existing ones.
		firstComment := thread.Comments[0]
		if firstComment.ID != "" {
			for _, c := range thread.Comments {
				if c.IsNew {
					review.Replies = append(review.Replies, ReplyInfo{
						ThreadPath:     thread.Path,
						ThreadLine:     thread.Line,
						Body:           c.Body,
						FirstCommentID: firstComment.ID,
					})
				}
			}
			continue
		}

		if !firstComment.IsNew {
			continue
		}
		where := fmt.Sprintf("%s:%d", thread.Path, thread.Line)
		switch {
		case len(thread.Comments) > 1:
			return nil, fmt.Errorf("%s: replies to a new comment can't be sent; combine them into one comment", where)
		case thread.IsOutdated:
			return nil, fmt.Errorf("%s: new comments in the outdated section can't be sent; move it next to the code", thread.Path)
		case thread.SubjectType == SubjectTypeFile:
			return nil, fmt.Errorf("%s: new file-level comments aren't supported", where)
		}
		review.NewThreads = append(review.NewThreads, NewThreadInfo{
			Path:      thread.Path,
			Line:      thread.Line,
			StartLine: thread.StartLine,
			Side:      thread.DiffSide,
			Body:      firstComment.Body,
		})
	}

	// Check for new issue comments (PR-level)
	for _, c := range pr.IssueComments {
		if c.IsNew {
			if review.Body != "" {
				return nil, fmt.Errorf("only one new PR-level comment is supported per review")
			}
			review.Body = c.Body
		}
	}

	return review, nil
}

// IsEmpty returns true if there are no comments to send.
func (r *ReviewToSend) IsEmpty() bool {
	return len(r.NewThreads) == 0 && len(r.Replies) == 0 && r.Body == ""
}

// Summary returns a human-readable summary of what will be sent.
func (r *ReviewToSend) Summary() string {
	return fmt.Sprintf("%d new thread(s), %d reply/replies, PR-level comment: %v",
		len(r.NewThreads), len(r.Replies), r.Body != "")
}

// PrintDryRun prints what would be sent without sending.
func (r *ReviewToSend) PrintDryRun() {
	fmt.Println("\n━━━━━ DRY RUN ━━━━━")
	for _, t := range r.NewThreads {
		fmt.Printf("\nNew thread on %s:%d (%s):\n  %s\n", t.Path, t.Line, t.Side, t.Body)
	}
	for _, reply := range r.Replies {
		fmt.Printf("\nReply in thread %s:%d:\n  %s\n", reply.ThreadPath, reply.ThreadLine, reply.Body)
	}
	if r.Body != "" {
		fmt.Printf("\nPR-level comment:\n  %s\n", r.Body)
	}
	if r.Pending {
		fmt.Printf("\nReview left pending\n")
	} else {
		fmt.Printf("\nReview event: %s\n", r.Event)
	}
}

// ErrPendingReviewExists is returned when there's an existing pending review
// and new threads need to be created.
var ErrPendingReviewExists = errors.New("pending review exists")

// Send sends the review to GitHub. threadIDs maps comment node IDs to the IDs
// of the threads containing them, and must cover every reply's FirstCommentID.
// If discardPendingReview is true and there's an existing pending review with
// new threads to add, the existing review will be discarded.
func (r *ReviewToSend) Send(ctx context.Context, client *GitHubClient, prNodeID, headRefOID string, threadIDs map[string]string, discardPendingReview bool) error {
	// Resolve threads up front so we fail before changing anything
	replyThreadIDs := make([]string, len(r.Replies))
	for i, reply := range r.Replies {
		id, ok := threadIDs[reply.FirstCommentID]
		if !ok {
			return fmt.Errorf("thread at %s:%d not found on GitHub (was it deleted?)", reply.ThreadPath, reply.ThreadLine)
		}
		replyThreadIDs[i] = id
	}

	fmt.Print("Getting/creating pending review... ")
	existingReviewID, hasPending, err := client.getPendingReview(ctx, prNodeID)
	if err != nil {
		return fmt.Errorf("checking for pending review: %w", err)
	}

	var reviewID githubv4.ID
	switch {
	case len(r.NewThreads) > 0:
		// Due to a GitHub bug, new threads must be created atomically with
		// the review, not added to an existing review.
		if hasPending {
			if !discardPendingReview {
				fmt.Println()
				return fmt.Errorf("%w: you have an existing pending review; use --discard-pending-review to discard it, or submit/discard it in the GitHub UI first", ErrPendingReviewExists)
			}
			fmt.Print("discarding existing... ")
			if err := client.deletePendingReview(ctx, existingReviewID); err != nil {
				return fmt.Errorf("discarding pending review: %w", err)
			}
		}
		reviewID, err = client.startReviewWithThreads(ctx, prNodeID, headRefOID, r.NewThreads)
		if err != nil {
			return fmt.Errorf("creating review with threads: %w", err)
		}
	case hasPending:
		reviewID = existingReviewID
	default:
		reviewID, err = client.startReviewWithThreads(ctx, prNodeID, headRefOID, nil)
		if err != nil {
			return fmt.Errorf("creating review: %w", err)
		}
	}
	fmt.Println("done")

	for i, reply := range r.Replies {
		fmt.Printf("Adding reply in thread %s:%d... ", reply.ThreadPath, reply.ThreadLine)
		if err := client.addReviewThreadReply(ctx, reviewID, replyThreadIDs[i], reply.Body); err != nil {
			return fmt.Errorf("adding reply: %w", err)
		}
		fmt.Println("done")
	}

	if r.Pending {
		if r.Body != "" {
			fmt.Print("Setting review body... ")
			if err := client.updateReviewBody(ctx, reviewID, r.Body); err != nil {
				return fmt.Errorf("setting review body: %w", err)
			}
			fmt.Println("done")
		}
		return nil
	}

	fmt.Printf("Submitting review (%s)... ", r.Event)
	if err := client.submitReview(ctx, reviewID, r.Event, r.Body); err != nil {
		return fmt.Errorf("submitting review: %w", err)
	}
	fmt.Println("done")
	return nil
}
