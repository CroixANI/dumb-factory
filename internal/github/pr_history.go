package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/git"
)

// ErrInconsistent reports that a GitHub history read contradicted itself
// (a changed viewer, repository, pull request, head or count, a repeated
// cursor or item, or out-of-order data). The history may have been rewritten
// while it was read; callers must not act on any of it.
var ErrInconsistent = errors.New("inconsistent GitHub result")

// Bounds of one history read. A history beyond them is refused instead of
// truncated, so a caller never mistakes a prefix for the whole record.
const (
	// historyPageSize is the GraphQL page size of every history connection.
	historyPageSize = 100
	// historyMaxComments is the most comments one history may hold.
	historyMaxComments = 1000
	// historyMaxLabelEvents is the most label events one history may hold.
	historyMaxLabelEvents = 1000
	// historyMaxCommentBytes is the largest accepted comment body. GitHub
	// caps a body at 65,536 characters, which is at most 4 bytes each.
	historyMaxCommentBytes = 256 << 10
	// historyMaxTotalBytes is the most raw JSON node text one connection may
	// deliver. It is counted page by page, so reading stops at the first page
	// that crosses it instead of after the whole history is held.
	historyMaxTotalBytes = 8 << 20
)

// PRActor identifies the account behind a comment or label event. Type is
// GitHub's account type (for example User or Bot); a bot and a user may share
// a login, so callers that trust an author must compare both.
type PRActor struct {
	Login string
	Type  string
}

// PRComment is one issue comment of a pull request, as GitHub stores it now.
type PRComment struct {
	// ID is the opaque GraphQL node ID. GraphQL databaseId is a nullable
	// 32-bit Int that current comment IDs exceed, so it is neither read nor
	// required.
	ID     string
	Author PRActor
	// Body is the current text, which an edit may have replaced.
	Body      string
	CreatedAt time.Time
	// Edited reports that the body was changed after creation; LastEditedAt
	// is then the time of the last change and is otherwise zero. The earlier
	// revisions are not read.
	Edited       bool
	LastEditedAt time.Time
}

// PRLabelEvent is one addition or removal of a label on a pull request.
type PRLabelEvent struct {
	// ID is the GraphQL node ID of the timeline event.
	ID string
	// Label is the label name at the time of the read.
	Label string
	// Removed is true for an unlabeled event and false for a labeled one.
	Removed   bool
	Actor     PRActor
	CreatedAt time.Time
}

// PRHistory is one verified, complete read of the comments and label events
// of a pull request, each in the order GitHub reports them (oldest first,
// never decreasing in time). Comments and label events are separate lists:
// events at the same second have no defined order between the lists.
type PRHistory struct {
	// Repo is the requested repository, URL the canonical pull request URL
	// and Number the pull request number.
	Repo   string
	URL    string
	Number int
	// HeadSHA is the head commit that was stable during the whole read.
	HeadSHA string
	// Viewer is the login of the authenticated gh account, the same on every
	// page of the read.
	Viewer      string
	Comments    []PRComment
	LabelEvents []PRLabelEvent
}

const historyIdentityFields = `number url headRefOid
      repository{nameWithOwner}`

// historyCommentsQuery reads one page of comments with the identity fields
// that every page must repeat.
const historyCommentsQuery = `query($owner:String!,$name:String!,$number:Int!,$endCursor:String){
  viewer{login}
  repository(owner:$owner,name:$name){
    pullRequest(number:$number){
      ` + historyIdentityFields + `
      comments(first:100,after:$endCursor){
        totalCount
        pageInfo{hasNextPage endCursor}
        nodes{id body createdAt lastEditedAt author{__typename login}}
      }
    }
  }
}`

// historyLabelsQuery reads one page of label additions and removals.
const historyLabelsQuery = `query($owner:String!,$name:String!,$number:Int!,$endCursor:String){
  viewer{login}
  repository(owner:$owner,name:$name){
    pullRequest(number:$number){
      ` + historyIdentityFields + `
      timelineItems(itemTypes:[LABELED_EVENT,UNLABELED_EVENT],first:100,after:$endCursor){
        filteredCount
        pageInfo{hasNextPage endCursor}
        nodes{
          __typename
          ... on LabeledEvent{id createdAt actor{__typename login} label{name}}
          ... on UnlabeledEvent{id createdAt actor{__typename login} label{name}}
        }
      }
    }
  }
}`

// historyFinalQuery repeats the identity fields and both counts after the
// last page, so an edit made while the pages were read is noticed.
const historyFinalQuery = `query($owner:String!,$name:String!,$number:Int!){
  viewer{login}
  repository(owner:$owner,name:$name){
    pullRequest(number:$number){
      ` + historyIdentityFields + `
      comments(first:1){totalCount}
      timelineItems(itemTypes:[LABELED_EVENT,UNLABELED_EVENT],first:1){filteredCount}
    }
  }
}`

type historyConn struct {
	TotalCount    *int              `json:"totalCount"`
	FilteredCount *int              `json:"filteredCount"`
	PageInfo      pageInfo          `json:"pageInfo"`
	Nodes         []json.RawMessage `json:"nodes"`
}

type historyPRNode struct {
	Number     *int    `json:"number"`
	URL        *string `json:"url"`
	HeadRefOid *string `json:"headRefOid"`
	Repository *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Comments      *historyConn `json:"comments"`
	TimelineItems *historyConn `json:"timelineItems"`
}

type historyActor struct {
	Type  string `json:"__typename"`
	Login string `json:"login"`
}

func (a *historyActor) actor() (PRActor, bool) {
	if a == nil || a.Type == "" || a.Login == "" {
		return PRActor{}, false
	}
	return PRActor{Login: a.Login, Type: a.Type}, true
}

// historyRead is one GraphQL read of the history of the requested pull
// request. It verifies the identity of every response against the first one.
type historyRead struct {
	c      *Client
	owner  string
	name   string
	repo   string
	number int
	want   string

	// seen is set once the first response fixed the identity below.
	seen      bool
	viewer    string
	repoName  string
	url, head string
}

// fetch runs one query and returns the verified pull request node.
func (r *historyRead) fetch(ctx context.Context, query, cursor string) (*historyPRNode, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	args := []string{"api", "graphql", "-f", "query=" + query,
		"-f", "owner=" + r.owner, "-f", "name=" + r.name, "-F", "number=" + strconv.Itoa(r.number)}
	if cursor != "" {
		args = append(args, "-f", "endCursor="+cursor)
	}
	out, err := r.c.run(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("read history of %s#%d: %w", r.repo, r.number, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var resp struct {
		Errors []json.RawMessage `json:"errors"`
		Data   *struct {
			Viewer *struct {
				Login string `json:"login"`
			} `json:"viewer"`
			Repository *struct {
				PullRequest *historyPRNode `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return nil, fmt.Errorf("history of %s#%d: undecodable response: %w", r.repo, r.number, ErrIncomplete)
	}
	if len(resp.Errors) > 0 || resp.Data == nil || resp.Data.Repository == nil || resp.Data.Repository.PullRequest == nil {
		return nil, fmt.Errorf("history of %s#%d: response has errors or no pull request: %w", r.repo, r.number, ErrIncomplete)
	}
	pr := resp.Data.Repository.PullRequest
	if resp.Data.Viewer == nil || resp.Data.Viewer.Login == "" {
		return nil, fmt.Errorf("history of %s#%d: viewer missing: %w", r.repo, r.number, ErrIncomplete)
	}
	if err := r.verify(resp.Data.Viewer.Login, pr); err != nil {
		return nil, err
	}
	return pr, nil
}

// verify checks that the response is for the requested repository, pull
// request and head, and that it agrees with every earlier response.
func (r *historyRead) verify(viewer string, pr *historyPRNode) error {
	where := fmt.Sprintf("history of %s#%d", r.repo, r.number)
	if pr.Number == nil || pr.URL == nil || pr.HeadRefOid == nil || pr.Repository == nil || pr.Repository.NameWithOwner == "" {
		return fmt.Errorf("%s: pull request identity missing: %w", where, ErrIncomplete)
	}
	urlRepo, urlNumber, err := ParsePRURL(*pr.URL)
	if *pr.Number != r.number || err != nil || urlNumber != r.number || !strings.EqualFold(urlRepo, r.repo) ||
		!strings.EqualFold(pr.Repository.NameWithOwner, r.repo) {
		return fmt.Errorf("%s: response is for another pull request: %w", where, ErrInconsistent)
	}
	head := strings.ToLower(strings.TrimSpace(*pr.HeadRefOid))
	if !git.IsCommitID(head) {
		return fmt.Errorf("%s: head %q is not a commit: %w", where, *pr.HeadRefOid, ErrInconsistent)
	}
	if head != r.want {
		return &HeadMismatchError{URL: *pr.URL, Published: head, Local: r.want}
	}
	if !r.seen {
		r.seen, r.viewer, r.repoName, r.url, r.head = true, viewer, pr.Repository.NameWithOwner, *pr.URL, head
		return nil
	}
	if viewer != r.viewer || pr.Repository.NameWithOwner != r.repoName || *pr.URL != r.url || head != r.head {
		return fmt.Errorf("%s: viewer, repository or pull request changed during the read: %w", where, ErrInconsistent)
	}
	return nil
}

// pages follows one connection to exhaustion and returns its raw nodes. The
// connection must report a stable count within limit, make progress on every
// page, never repeat a cursor and end with exactly the count of nodes promised.
func (r *historyRead) pages(ctx context.Context, query, field string, conn func(*historyPRNode) *historyConn, limit int) ([]json.RawMessage, error) {
	var (
		nodes   []json.RawMessage
		total   int
		size    int
		cursor  string
		cursors = map[string]bool{}
	)
	where := fmt.Sprintf("%s of %s#%d", field, r.repo, r.number)
	for page := 1; ; page++ {
		pr, err := r.fetch(ctx, query, cursor)
		if err != nil {
			return nil, err
		}
		cn := conn(pr)
		if cn == nil {
			return nil, fmt.Errorf("%s: connection missing: %w", where, ErrIncomplete)
		}
		count, read := cn.TotalCount, 0
		if field == "timelineItems" {
			// GitHub counts all timeline types in totalCount. filteredCount
			// counts the requested types remaining after the page cursor.
			count, read = cn.FilteredCount, len(nodes)
		}
		if count == nil || *count < 0 {
			return nil, fmt.Errorf("%s: valid item count missing: %w", where, ErrIncomplete)
		}
		if page == 1 {
			total = *count
			if total > limit {
				return nil, fmt.Errorf("%s: %d items exceed the limit of %d: %w", where, total, limit, ErrIncomplete)
			}
		} else if *count != total-read {
			return nil, fmt.Errorf("%s: page count %d differs from expected %d: %w", where, *count, total-read, ErrInconsistent)
		}
		next, err := (&connection[json.RawMessage]{PageInfo: cn.PageInfo, Nodes: cn.Nodes}).nextCursor(field, page)
		if err != nil {
			return nil, err
		}
		if len(cn.Nodes) > historyPageSize {
			return nil, fmt.Errorf("%s: page of %d nodes exceeds %d: %w", where, len(cn.Nodes), historyPageSize, ErrInconsistent)
		}
		for _, n := range cn.Nodes {
			if size += len(n); size > historyMaxTotalBytes {
				return nil, fmt.Errorf("%s: nodes exceed %d bytes: %w", where, historyMaxTotalBytes, ErrIncomplete)
			}
		}
		nodes = append(nodes, cn.Nodes...)
		if len(nodes) > total {
			return nil, fmt.Errorf("%s: %d nodes exceed the initial count of %d: %w", where, len(nodes), total, ErrInconsistent)
		}
		if next == "" {
			if len(nodes) != total {
				return nil, fmt.Errorf("%s: read %d of %d items: %w", where, len(nodes), total, ErrIncomplete)
			}
			return nodes, nil
		}
		if len(cn.Nodes) == 0 || len(nodes) >= total || cursors[next] {
			return nil, fmt.Errorf("%s: pagination does not progress: %w", where, ErrInconsistent)
		}
		cursors[next] = true
		cursor = next
	}
}

func parseHistoryTime(s, what string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s time %q: %w", what, s, ErrIncomplete)
	}
	return t.UTC(), nil
}

func (r *historyRead) decodeComment(raw json.RawMessage) (PRComment, error) {
	var n struct {
		ID           *string         `json:"id"`
		Body         *string         `json:"body"`
		CreatedAt    string          `json:"createdAt"`
		LastEditedAt json.RawMessage `json:"lastEditedAt"`
		Author       *historyActor   `json:"author"`
	}
	if err := json.Unmarshal(raw, &n); err != nil {
		return PRComment{}, fmt.Errorf("comment: %w: %w", ErrIncomplete, err)
	}
	author, ok := n.Author.actor()
	if n.ID == nil || *n.ID == "" || n.Body == nil || len(n.LastEditedAt) == 0 || !ok {
		return PRComment{}, fmt.Errorf("comment evidence incomplete: %w", ErrIncomplete)
	}
	if len(*n.Body) > historyMaxCommentBytes {
		return PRComment{}, fmt.Errorf("comment %s: body of %d bytes exceeds %d: %w", *n.ID, len(*n.Body), historyMaxCommentBytes, ErrIncomplete)
	}
	created, err := parseHistoryTime(n.CreatedAt, "comment creation")
	if err != nil {
		return PRComment{}, err
	}
	c := PRComment{ID: *n.ID, Author: author, Body: *n.Body, CreatedAt: created}
	if string(n.LastEditedAt) != "null" {
		var s string
		if err := json.Unmarshal(n.LastEditedAt, &s); err != nil {
			return PRComment{}, fmt.Errorf("comment edit time: %w: %w", ErrIncomplete, err)
		}
		if c.LastEditedAt, err = parseHistoryTime(s, "comment edit"); err != nil {
			return PRComment{}, err
		}
		if c.LastEditedAt.Before(created) {
			return PRComment{}, fmt.Errorf("comment %s edited before it was created: %w", c.ID, ErrInconsistent)
		}
		c.Edited = true
	}
	return c, nil
}

func decodeLabelEvent(raw json.RawMessage) (PRLabelEvent, error) {
	var n struct {
		Type      string        `json:"__typename"`
		ID        string        `json:"id"`
		CreatedAt string        `json:"createdAt"`
		Actor     *historyActor `json:"actor"`
		Label     *struct {
			Name string `json:"name"`
		} `json:"label"`
	}
	if err := json.Unmarshal(raw, &n); err != nil {
		return PRLabelEvent{}, fmt.Errorf("label event: %w: %w", ErrIncomplete, err)
	}
	actor, ok := n.Actor.actor()
	if (n.Type != "LabeledEvent" && n.Type != "UnlabeledEvent") || n.ID == "" || !ok || n.Label == nil || n.Label.Name == "" {
		return PRLabelEvent{}, fmt.Errorf("label event evidence incomplete: %w", ErrIncomplete)
	}
	created, err := parseHistoryTime(n.CreatedAt, "label event")
	if err != nil {
		return PRLabelEvent{}, err
	}
	return PRLabelEvent{ID: n.ID, Label: n.Label.Name, Removed: n.Type == "UnlabeledEvent", Actor: actor, CreatedAt: created}, nil
}

// checkHistoryOrder rejects a repeated key and a time that decreases.
func checkHistoryOrder[T any](items []T, what string, key func(T) []string, created func(T) time.Time) error {
	seen := map[string]bool{}
	for i, it := range items {
		for _, k := range key(it) {
			if seen[k] {
				return fmt.Errorf("%s %s appears twice: %w", what, k, ErrInconsistent)
			}
			seen[k] = true
		}
		if i > 0 && created(it).Before(created(items[i-1])) {
			return fmt.Errorf("%s %d is older than %s %d: %w", what, i, what, i-1, ErrInconsistent)
		}
	}
	return nil
}

// FetchPRHistory reads every issue comment and every label addition and
// removal of pull request number in repo ("owner/repo"), for evidence that
// outlived the worker that produced it. wantHead is the full lowercase head
// commit the caller observed. It only reads, with bounded GraphQL queries of
// historyPageSize items per page.
//
// The result is all or nothing. Every page must name the same authenticated
// viewer, the requested repository and pull request, and a head equal to
// wantHead (otherwise a *HeadMismatchError); the counts must agree with the
// number of nodes read; a closing read repeats the identity and both
// counts after the last page. Missing fields, truncation, a repeated cursor
// or item, out-of-order timestamps, more than historyMaxComments comments or
// historyMaxLabelEvents label events, oversized bodies, a failed page and
// cancellation all return an error and a zero PRHistory, wrapping
// ErrIncomplete, ErrInconsistent, HeadMismatchError or the cause. Body text
// is returned as data and never interpreted. The edit and label history can
// still change between the closing read and the caller's next action, so a
// caller must revalidate before it writes.
func (c *Client) FetchPRHistory(ctx context.Context, repo string, number int, wantHead string) (PRHistory, error) {
	if err := validateRepo(repo); err != nil {
		return PRHistory{}, fmt.Errorf("fetch PR history: %w", err)
	}
	if number <= 0 {
		return PRHistory{}, fmt.Errorf("fetch PR history: invalid pull request number %d", number)
	}
	if !git.IsCommitID(wantHead) {
		return PRHistory{}, fmt.Errorf("fetch PR history: invalid expected head %q", wantHead)
	}
	owner, name, _ := strings.Cut(repo, "/")
	r := &historyRead{c: c, owner: owner, name: name, repo: repo, number: number, want: wantHead}

	rawComments, err := r.pages(ctx, historyCommentsQuery, "comments", func(p *historyPRNode) *historyConn { return p.Comments }, historyMaxComments)
	if err != nil {
		return PRHistory{}, err
	}
	comments := make([]PRComment, 0, len(rawComments))
	for _, raw := range rawComments {
		cm, err := r.decodeComment(raw)
		if err != nil {
			return PRHistory{}, fmt.Errorf("comments of %s#%d: %w", repo, number, err)
		}
		comments = append(comments, cm)
	}
	if err := checkHistoryOrder(comments, "comment",
		func(cm PRComment) []string { return []string{cm.ID} },
		func(cm PRComment) time.Time { return cm.CreatedAt }); err != nil {
		return PRHistory{}, err
	}

	rawEvents, err := r.pages(ctx, historyLabelsQuery, "timelineItems", func(p *historyPRNode) *historyConn { return p.TimelineItems }, historyMaxLabelEvents)
	if err != nil {
		return PRHistory{}, err
	}
	events := make([]PRLabelEvent, 0, len(rawEvents))
	for _, raw := range rawEvents {
		ev, err := decodeLabelEvent(raw)
		if err != nil {
			return PRHistory{}, fmt.Errorf("label events of %s#%d: %w", repo, number, err)
		}
		events = append(events, ev)
	}
	if err := checkHistoryOrder(events, "label event",
		func(ev PRLabelEvent) []string { return []string{ev.ID} },
		func(ev PRLabelEvent) time.Time { return ev.CreatedAt }); err != nil {
		return PRHistory{}, err
	}

	final, err := r.fetch(ctx, historyFinalQuery, "")
	if err != nil {
		return PRHistory{}, err
	}
	if final.Comments == nil || final.Comments.TotalCount == nil || final.TimelineItems == nil || final.TimelineItems.FilteredCount == nil {
		return PRHistory{}, fmt.Errorf("closing read of %s#%d: counts missing: %w", repo, number, ErrIncomplete)
	}
	if *final.Comments.TotalCount != len(comments) || *final.TimelineItems.FilteredCount != len(events) {
		return PRHistory{}, fmt.Errorf("closing read of %s#%d: history changed while it was read: %w", repo, number, ErrInconsistent)
	}
	return PRHistory{
		Repo: repo, URL: r.url, Number: number, HeadSHA: r.head, Viewer: r.viewer,
		Comments: comments, LabelEvents: events,
	}, nil
}
