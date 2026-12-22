package github

import (
	"encoding/json"
	"fmt"
	"time"
)

type PRPromotionEvent struct {
	ID, Type, Label string
	Actor           PRActor
	At              time.Time
	LastEditedAt    time.Time
}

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
