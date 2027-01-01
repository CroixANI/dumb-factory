package store

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
)

type ReviewExcerpt struct {
	Round    int    `json:"round,omitempty"`
	Head     string `json:"head"`
	Fix      string `json:"fix,omitempty"`
	Findings string `json:"findings"`
	Approved bool   `json:"approved,omitempty"`
	CIRun    int64  `json:"ci_run,omitempty"`
}

type ReviewContextKey struct {
	Repository string `json:"repository"`
	PR         int    `json:"pr"`
	Issue      int    `json:"issue"`
	Branch     string `json:"branch"`
	Head       string `json:"head"`
}

type reviewContext struct {
	ReviewContextKey
	Rounds []ReviewExcerpt `json:"rounds"`
}

func (r *ReviewRecords) contextPath(pr int) string {
	return filepath.Join(r.dir, "history-"+strconv.Itoa(pr)+".json")
}

func (c reviewContext) valid(repo string) bool {
	if !strings.EqualFold(c.Repository, repo) || c.Branch == "" || c.Issue < 1 || !validReviewSHA(c.Head) || len(c.Rounds) == 0 || len(c.Rounds) > MaxReviewRounds {
		return false
	}
	for _, entry := range c.Rounds {
		if !validReviewSHA(entry.Head) || entry.Fix != "" && !validReviewSHA(entry.Fix) || len(entry.Findings) > 2048+len("…") {
			return false
		}
		if entry.CIRun != 0 {
			if entry.CIRun < 0 || entry.Round != 0 || entry.Fix == "" || entry.Approved {
				return false
			}
		} else if entry.Round < 1 || entry.Round > MaxReviewRounds || entry.Approved != (entry.Fix == "") {
			return false
		}
	}
	last := c.Rounds[len(c.Rounds)-1]
	if last.CIRun != 0 {
		return last.Fix == c.Head
	}
	return last.Approved && last.Head == c.Head
}

func (r *ReviewRecords) SaveReviewContext(key ReviewContextKey, rounds []ReviewExcerpt) error {
	end, err := r.begin(key.PR)
	if err != nil {
		return err
	}
	defer end()
	c := reviewContext{key, rounds}
	if !c.valid(r.Repository()) {
		return ErrReviewRecordInvalid
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return WriteFileAtomic(r.contextPath(key.PR), data)
}

func (r *ReviewRecords) LoadReviewContext(key ReviewContextKey) ([]ReviewExcerpt, error) {
	end, err := r.begin(key.PR)
	if err != nil {
		return nil, err
	}
	defer end()
	data, err := readReviewFile(r.contextPath(key.PR))
	if errors.Is(err, ErrReviewRecordMissing) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c reviewContext
	if json.Unmarshal(data, &c) != nil || !c.valid(r.Repository()) {
		return nil, ErrReviewRecordCorrupt
	}
	if c.ReviewContextKey != key {
		return nil, nil
	}
	return c.Rounds, nil
}
