package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCollectNewCommentsRejectsUnsendable(t *testing.T) {
	newComment := ReviewComment{IsNew: true, Body: "x"}
	tests := []struct {
		name   string
		thread ReviewThread
		errMsg string
	}{
		{
			name:   "reply to new thread",
			thread: ReviewThread{Path: "a.go", Line: 1, Comments: []ReviewComment{newComment, newComment}},
			errMsg: "replies to a new comment",
		},
		{
			name:   "new thread in outdated section",
			thread: ReviewThread{Path: "a.go", Line: 9, IsOutdated: true, Comments: []ReviewComment{newComment}},
			errMsg: "outdated section",
		},
		{
			name:   "new file-level thread",
			thread: ReviewThread{Path: "a.go", Line: 1, SubjectType: SubjectTypeFile, Comments: []ReviewComment{newComment}},
			errMsg: "file-level",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := CollectNewComments(&PullRequest{ReviewThreads: []ReviewThread{tt.thread}})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.errMsg)
		})
	}
}

func TestCollectNewCommentsReplyInOutdatedThread(t *testing.T) {
	// Replies in the outdated section are fine
	pr := &PullRequest{ReviewThreads: []ReviewThread{{
		Path: "a.go", Line: 9, IsOutdated: true,
		Comments: []ReviewComment{{ID: "PRRC_1"}, {IsNew: true, Body: "reply"}},
	}}}
	review, err := CollectNewComments(pr)
	require.NoError(t, err)
	require.Len(t, review.Replies, 1)
	assert.Equal(t, "PRRC_1", review.Replies[0].FirstCommentID)
}

func TestSendFailsEarlyForUnknownThread(t *testing.T) {
	review := &ReviewToSend{Replies: []ReplyInfo{{ThreadPath: "a.go", ThreadLine: 3, FirstCommentID: "PRRC_gone"}}}
	// nil client: must fail before making any API calls
	err := review.Send(context.Background(), nil, "PR_1", "abc", map[string]string{}, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "a.go:3")
}
