package github

import (
	"encoding/json"
	"fmt"
	"time"
)

// PRPromotionEvent records a label change, a Draft transition or another
// intervention relevant to completing a verified technical handoff.
type PRPromotionEvent struct {
	ID, Type, Label string
	Actor           PRActor
	// At is the event time, or the submission time of a pull request review.
	At time.Time
	// LastEditedAt is the review's most recent edit, when GitHub reports one.
	LastEditedAt time.Time
}

// Keep label and Draft events in one ordered connection so two events in the
// same second are ordered by the timeline itself.
const promotionTimelineFields = `
      promotionEvents: timelineItems(first: 100, itemTypes: [
        LABELED_EVENT, UNLABELED_EVENT, READY_FOR_REVIEW_EVENT, CONVERT_TO_DRAFT_EVENT,
        BASE_REF_CHANGED_EVENT, HEAD_REF_FORCE_PUSHED_EVENT, HEAD_REF_DELETED_EVENT, HEAD_REF_RESTORED_EVENT,
        CLOSED_EVENT, REOPENED_EVENT, COMMENT_DELETED_EVENT,
        REVIEW_REQUESTED_EVENT, REVIEW_REQUEST_REMOVED_EVENT, REVIEW_DISMISSED_EVENT, PULL_REQUEST_REVIEW
      ]) {
        totalCount: filteredCount
        pageInfo { hasNextPage }
        nodes {
          __typename
          ... on Node { id }
          ... on LabeledEvent { createdAt actor { __typename login } label { name } }
          ... on UnlabeledEvent { createdAt actor { __typename login } label { name } }
          ... on ReadyForReviewEvent { createdAt actor { __typename login } }
          ... on ConvertToDraftEvent { createdAt }
          ... on BaseRefChangedEvent { createdAt }
          ... on HeadRefForcePushedEvent { createdAt }
          ... on HeadRefDeletedEvent { createdAt }
          ... on HeadRefRestoredEvent { createdAt }
          ... on ClosedEvent { createdAt }
          ... on ReopenedEvent { createdAt }
          ... on CommentDeletedEvent { createdAt }
          ... on ReviewRequestedEvent { createdAt }
          ... on ReviewRequestRemovedEvent { createdAt }
          ... on ReviewDismissedEvent { createdAt }
          ... on PullRequestReview { submittedAt state lastEditedAt }
        }
      }`

type promotionEventNode struct {
	ID           string          `json:"id"`
	Type         string          `json:"__typename"`
	CreatedAt    string          `json:"createdAt"`
	SubmittedAt  string          `json:"submittedAt"`
	State        string          `json:"state"`
	LastEditedAt json.RawMessage `json:"lastEditedAt"`
	Actor        *historyActor   `json:"actor"`
	Label        *struct {
		Name string `json:"name"`
	} `json:"label"`
}

func decodePromotionEvents(conn *claimConn[promotionEventNode]) ([]PRPromotionEvent, error) {
	nodes, err := eligibilityNodes(conn, "promotion timeline")
	if err != nil {
		return nil, err
	}
	events := make([]PRPromotionEvent, 0, len(nodes))
	for _, n := range nodes {
		at := n.CreatedAt
		if n.Type == "PullRequestReview" {
			// A review draft can predate the escalation even though its
			// eventual submission intervened in the handoff.
			if n.State == "" || n.State == "PENDING" || n.SubmittedAt == "" {
				return nil, fmt.Errorf("promotion timeline review lacks a submission: %w", ErrIncomplete)
			}
			at = n.SubmittedAt
		}
		eventTime, err := parseHistoryTime(at, "promotion timeline event")
		if err != nil {
			return nil, err
		}
		e := PRPromotionEvent{ID: n.ID, Type: n.Type, At: eventTime}
		if n.ID == "" || n.Type == "" {
			return nil, fmt.Errorf("promotion timeline event identity missing: %w", ErrIncomplete)
		}
		switch n.Type {
		case "PullRequestReview":
			if len(n.LastEditedAt) == 0 {
				return nil, fmt.Errorf("promotion timeline review edit evidence missing: %w", ErrIncomplete)
			}
			if string(n.LastEditedAt) != "null" {
				var editedAt string
				if err := json.Unmarshal(n.LastEditedAt, &editedAt); err != nil {
					return nil, fmt.Errorf("promotion timeline review edit time: %w: %w", ErrIncomplete, err)
				}
				if e.LastEditedAt, err = parseHistoryTime(editedAt, "promotion timeline review edit"); err != nil {
					return nil, err
				}
			}
		case "LabeledEvent", "UnlabeledEvent":
			if n.Label == nil || n.Label.Name == "" {
				return nil, fmt.Errorf("promotion timeline label missing: %w", ErrIncomplete)
			}
			e.Label = n.Label.Name
			fallthrough
		case "ReadyForReviewEvent":
			var ok bool
			if e.Actor, ok = n.Actor.actor(); !ok {
				return nil, fmt.Errorf("promotion timeline actor missing: %w", ErrIncomplete)
			}
		}
		events = append(events, e)
	}
	if err := checkHistoryOrder(events, "promotion timeline event",
		func(e PRPromotionEvent) []string { return []string{e.ID} },
		func(e PRPromotionEvent) time.Time { return e.At }); err != nil {
		return nil, err
	}
	return events, nil
}
