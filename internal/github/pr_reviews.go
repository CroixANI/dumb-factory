package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/repoid"
)

const (
	reviewPageSize = 100
	maxReviewPages = 30
)

const ReviewStatePending = "PENDING"

type ReviewSubmission struct {
	ID          int64
	Author      PRActor
	State       string
	SubmittedAt time.Time
	CommitID    string
}

func (r ReviewSubmission) Submitted() bool {
	return !r.SubmittedAt.IsZero() && r.State != ReviewStatePending
}

type RateLimit struct {
	Remaining int
	ResetAt   time.Time
}

type PRReviews struct {
	Repo      string
	URL       string
	Number    int
	HeadSHA   string
	Viewer    string
	Reviews   []ReviewSubmission
	RateLimit *RateLimit
}

type reviewsPage struct {
	Errors []struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"errors"`
	Data *struct {
		Viewer *struct {
			Login string `json:"login"`
		} `json:"viewer"`
		RateLimit *struct {
			Remaining *int   `json:"remaining"`
			ResetAt   string `json:"resetAt"`
		} `json:"rateLimit"`
		Repository *struct {
			PullRequest *reviewsPRNode `json:"pullRequest"`
		} `json:"repository"`
	} `json:"data"`
}

type reviewsPRNode struct {
	Number     *int    `json:"number"`
	URL        *string `json:"url"`
	HeadRefOid *string `json:"headRefOid"`
	Repository *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Reviews *struct {
		TotalCount *int            `json:"totalCount"`
		PageInfo   pageInfo        `json:"pageInfo"`
		Nodes      []reviewNodeRaw `json:"nodes"`
	} `json:"reviews"`
}

type reviewNodeRaw struct {
	DatabaseID  *int64        `json:"databaseId"`
	State       string        `json:"state"`
	SubmittedAt *string       `json:"submittedAt"`
	Author      *historyActor `json:"author"`
	Commit      *struct {
		OID string `json:"oid"`
	} `json:"commit"`
}

type reviewsRead struct {
	c      *Client
	owner  string
	name   string
	repo   string
	number int
	where  string

	seen   bool
	out    PRReviews
	total  int
	ids    map[int64]bool
	cursor map[string]bool
}

func (c *Client) FetchPRReviews(ctx context.Context, repo string, number int) (PRReviews, error) {
	owner, name, err := repoid.ParsePath(repo)
	if err != nil {
		return PRReviews{}, fmt.Errorf("fetch PR reviews: %w", err)
	}
	if number <= 0 {
		return PRReviews{}, fmt.Errorf("fetch PR reviews: invalid pull request number %d", number)
	}
	r := &reviewsRead{
		c: c, owner: owner, name: name, repo: repo, number: number,
		where: fmt.Sprintf("reviews of %s#%d", repo, number),
		ids:   map[int64]bool{}, cursor: map[string]bool{},
	}
	cursor := ""
	for page := 1; page <= maxReviewPages; page++ {
		next, err := r.page(ctx, cursor, page)
		if err != nil {
			return PRReviews{}, err
		}
		if next == "" {
			if len(r.out.Reviews) != r.total {
				return PRReviews{}, fmt.Errorf("%s: read %d of %d reviews: %w", r.where, len(r.out.Reviews), r.total, ErrIncomplete)
			}
			return r.out, nil
		}
		cursor = next
	}
	return PRReviews{}, fmt.Errorf("%s: more than %d pages: %w", r.where, maxReviewPages, ErrIncomplete)
}

func (r *reviewsRead) page(ctx context.Context, cursor string, page int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	args := []string{"api", "graphql", "-f", "query=" + prReviewsQuery,
		"-f", "owner=" + r.owner, "-f", "name=" + r.name, "-F", "number=" + strconv.Itoa(r.number)}
	if cursor != "" {
		args = append(args, "-f", "endCursor="+cursor)
	}
	out, err := r.c.run(ctx, args...)
	if err != nil {
		return "", fmt.Errorf("%s: %w", r.where, classifyAPIError(err))
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var resp reviewsPage
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return "", fmt.Errorf("%s: undecodable response: %w", r.where, ErrIncomplete)
	}
	for _, e := range resp.Errors {
		if strings.EqualFold(e.Type, "RATE_LIMITED") {
			return "", fmt.Errorf("%s: %s: %w", r.where, e.Message, ErrRateLimited)
		}
	}
	if len(resp.Errors) > 0 || resp.Data == nil || resp.Data.Repository == nil || resp.Data.Repository.PullRequest == nil {
		return "", fmt.Errorf("%s: response has errors or no pull request: %w", r.where, ErrIncomplete)
	}
	if resp.Data.Viewer == nil || resp.Data.Viewer.Login == "" {
		return "", fmt.Errorf("%s: viewer missing: %w", r.where, ErrIncomplete)
	}
	pr := resp.Data.Repository.PullRequest
	if err := r.verify(resp.Data.Viewer.Login, pr); err != nil {
		return "", err
	}
	if rl := resp.Data.RateLimit; rl != nil && rl.Remaining != nil {
		if reset, err := time.Parse(time.RFC3339, rl.ResetAt); err == nil {
			r.out.RateLimit = &RateLimit{Remaining: *rl.Remaining, ResetAt: reset.UTC()}
		}
	}
	return r.collect(pr, page)
}

func (r *reviewsRead) verify(viewer string, pr *reviewsPRNode) error {
	if pr.Number == nil || pr.URL == nil || pr.HeadRefOid == nil || pr.Repository == nil || pr.Repository.NameWithOwner == "" {
		return fmt.Errorf("%s: pull request identity missing: %w", r.where, ErrIncomplete)
	}
	urlRepo, urlNumber, err := ParsePRURL(*pr.URL)
	if *pr.Number != r.number || err != nil || urlNumber != r.number || !strings.EqualFold(urlRepo, r.repo) ||
		!strings.EqualFold(pr.Repository.NameWithOwner, r.repo) {
		return fmt.Errorf("%s: response is for another pull request: %w", r.where, ErrInconsistent)
	}
	head := strings.ToLower(strings.TrimSpace(*pr.HeadRefOid))
	if !git.IsCommitID(head) {
		return fmt.Errorf("%s: head %q is not a commit: %w", r.where, *pr.HeadRefOid, ErrInconsistent)
	}
	if !r.seen {
		r.seen = true
		r.out = PRReviews{Repo: pr.Repository.NameWithOwner, URL: *pr.URL, Number: r.number, HeadSHA: head, Viewer: viewer}
		return nil
	}
	if viewer != r.out.Viewer || *pr.URL != r.out.URL || head != r.out.HeadSHA {
		return fmt.Errorf("%s: viewer, pull request or head changed during the read: %w", r.where, ErrInconsistent)
	}
	return nil
}

func (r *reviewsRead) collect(pr *reviewsPRNode, page int) (string, error) {
	conn := pr.Reviews
	if conn == nil || conn.TotalCount == nil || *conn.TotalCount < 0 {
		return "", fmt.Errorf("%s: valid review count missing: %w", r.where, ErrIncomplete)
	}
	if page == 1 {
		r.total = *conn.TotalCount
	} else if *conn.TotalCount != r.total {
		return "", fmt.Errorf("%s: review count changed from %d to %d during the read: %w", r.where, r.total, *conn.TotalCount, ErrInconsistent)
	}
	next, err := (&connection[reviewNodeRaw]{PageInfo: conn.PageInfo, Nodes: conn.Nodes}).nextCursor("reviews", page)
	if err != nil {
		return "", err
	}
	if len(conn.Nodes) > reviewPageSize {
		return "", fmt.Errorf("%s: page of %d nodes exceeds %d: %w", r.where, len(conn.Nodes), reviewPageSize, ErrInconsistent)
	}
	for _, n := range conn.Nodes {
		review, err := n.review()
		if err != nil {
			return "", fmt.Errorf("%s: %w", r.where, err)
		}
		if r.ids[review.ID] {
			return "", fmt.Errorf("%s: review %d appears twice: %w", r.where, review.ID, ErrInconsistent)
		}
		r.ids[review.ID] = true
		r.out.Reviews = append(r.out.Reviews, review)
	}
	if len(r.out.Reviews) > r.total {
		return "", fmt.Errorf("%s: %d reviews exceed the count of %d: %w", r.where, len(r.out.Reviews), r.total, ErrInconsistent)
	}
	if next == "" {
		return "", nil
	}
	if len(conn.Nodes) == 0 || r.cursor[next] {
		return "", fmt.Errorf("%s: pagination does not progress: %w", r.where, ErrInconsistent)
	}
	r.cursor[next] = true
	return next, nil
}

func (n reviewNodeRaw) review() (ReviewSubmission, error) {
	if n.DatabaseID == nil || *n.DatabaseID <= 0 || n.State == "" {
		return ReviewSubmission{}, fmt.Errorf("review evidence incomplete: %w", ErrIncomplete)
	}
	r := ReviewSubmission{ID: *n.DatabaseID, State: strings.ToUpper(n.State)}
	if author, ok := n.Author.actor(); ok {
		r.Author = author
	}
	if n.Commit != nil {
		if oid := strings.ToLower(strings.TrimSpace(n.Commit.OID)); git.IsCommitID(oid) {
			r.CommitID = oid
		}
	}
	if n.SubmittedAt != nil {
		at, err := parseHistoryTime(*n.SubmittedAt, "review submission")
		if err != nil {
			return ReviewSubmission{}, err
		}
		r.SubmittedAt = at
	}
	return r, nil
}
