package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

const restPerPage = 100

const maxPages = 100

var ErrIncomplete = errors.New("incomplete GitHub result")

var ErrUnsupported = errors.New("native relationship unsupported")

type RelatedIssue struct {
	Repo   string
	Number int
	State  string
}

func (r RelatedIssue) IsOpen() bool {
	return strings.EqualFold(r.State, "OPEN")
}

func (r RelatedIssue) InRepo(owner, repo string) bool {
	return r.Repo == "" || strings.EqualFold(r.Repo, owner+"/"+repo)
}

func (r RelatedIssue) Ref(owner, repo string) string {
	if r.InRepo(owner, repo) {
		return "#" + strconv.Itoa(r.Number)
	}
	return r.Repo + "#" + strconv.Itoa(r.Number)
}

func restList[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var all []T
	for page := 1; page <= maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		url := fmt.Sprintf("%s%sper_page=%d&page=%d", path, sep, restPerPage, page)
		out, err := c.run(ctx, "api", url)
		if err != nil {
			return nil, fmt.Errorf("gh api %s: %w", url, classifyAPIError(err))
		}
		var items []T
		if err := json.Unmarshal([]byte(out), &items); err != nil {
			return nil, fmt.Errorf("parse %s: %w: %w", url, ErrIncomplete, err)
		}
		if items == nil {
			return nil, fmt.Errorf("parse %s: missing list: %w", url, ErrIncomplete)
		}
		all = append(all, items...)
		if len(items) < restPerPage {
			return all, nil
		}
	}
	return nil, fmt.Errorf("%s: more than %d pages: %w", path, maxPages, ErrIncomplete)
}

type restObjectPage[T any] interface {
	items() []T
	total() (int, bool)
}

func restPages[T any, P restObjectPage[T]](ctx context.Context, c *Client, path string, id func(T) int64) ([]T, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	seen := map[int64]bool{}
	var all []T
	for page := 1; page <= maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		url := fmt.Sprintf("%s%sper_page=%d&page=%d", path, sep, restPerPage, page)
		out, err := c.run(ctx, "api", url)
		if err != nil {
			return nil, fmt.Errorf("gh api %s: %w", url, classifyAPIError(err))
		}
		var body P
		if err := json.Unmarshal([]byte(out), &body); err != nil {
			return nil, fmt.Errorf("parse %s: %w: %w", url, ErrIncomplete, err)
		}
		items := body.items()
		total, ok := body.total()
		if items == nil || !ok {
			return nil, fmt.Errorf("parse %s: missing list: %w", url, ErrIncomplete)
		}
		for _, item := range items {
			key := id(item)
			if key <= 0 {
				return nil, fmt.Errorf("parse %s: item without id: %w", url, ErrIncomplete)
			}
			if !seen[key] {
				seen[key] = true
				all = append(all, item)
			}
		}
		if len(items) < restPerPage {
			if len(all) != total {
				return nil, fmt.Errorf("%s: read %d of %d items: %w", path, len(all), total, ErrIncomplete)
			}
			return all, nil
		}
	}
	return nil, fmt.Errorf("%s: more than %d pages: %w", path, maxPages, ErrIncomplete)
}

type pageInfo struct {
	HasNextPage *bool  `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type connection[T any] struct {
	PageInfo pageInfo `json:"pageInfo"`
	Nodes    []T      `json:"nodes"`
}

func (c *Client) graphQLPage(ctx context.Context, query string, vars map[string]string, cursor, field string, data any) error {
	args := []string{"api", "graphql", "-f", "query=" + query}
	for _, k := range sortedKeys(vars) {
		args = append(args, "-F", k+"="+vars[k])
	}
	if cursor != "" {
		args = append(args, "-f", "endCursor="+cursor)
	}
	schemaError := unsupportedFieldMessage(field)
	out, err := c.run(ctx, args...)
	if err != nil {
		msg := strings.TrimSpace(err.Error())
		if schemaError != "" && strings.Contains(msg, schemaError) {
			detail := strings.TrimPrefix(msg, "exit status 1: ")
			detail = strings.TrimPrefix(detail, "gh: ")
			if cursor == "" && detail == schemaError &&
				!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("graphql %s: %w: %w", field, ErrUnsupported, err)
			}
			return fmt.Errorf("graphql %s: %w: %w", field, ErrIncomplete, err)
		}
		return fmt.Errorf("graphql %s: %w", field, err)
	}
	var resp struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return fmt.Errorf("parse graphql %s: %w: %w", field, ErrIncomplete, err)
	}
	if len(resp.Errors) > 0 {
		msg := resp.Errors[0].Message
		if cursor == "" && len(resp.Errors) == 1 && schemaError != "" && strings.TrimSpace(msg) == schemaError {
			return fmt.Errorf("graphql %s: %w: %s", field, ErrUnsupported, msg)
		}
		return fmt.Errorf("graphql %s: %w: %s", field, ErrIncomplete, msg)
	}
	if len(resp.Data) == 0 || string(resp.Data) == "null" {
		return fmt.Errorf("graphql %s: no data: %w", field, ErrIncomplete)
	}
	if err := json.Unmarshal(resp.Data, data); err != nil {
		return fmt.Errorf("parse graphql %s: %w: %w", field, ErrIncomplete, err)
	}
	return nil
}

func unsupportedFieldMessage(field string) string {
	if field == "blockedBy" || field == "subIssues" {
		return "Field '" + field + "' doesn't exist on type 'Issue'"
	}
	return ""
}

func (c *connection[T]) nextCursor(field string, page int) (string, error) {
	if c == nil {
		return "", fmt.Errorf("graphql %s: connection missing: %w", field, ErrIncomplete)
	}
	if c.PageInfo.HasNextPage == nil {
		return "", fmt.Errorf("graphql %s: pageInfo.hasNextPage missing: %w", field, ErrIncomplete)
	}
	if c.Nodes == nil {
		return "", fmt.Errorf("graphql %s: nodes missing: %w", field, ErrIncomplete)
	}
	if !*c.PageInfo.HasNextPage {
		return "", nil
	}
	if c.PageInfo.EndCursor == "" {
		return "", fmt.Errorf("graphql %s: next page without cursor: %w", field, ErrIncomplete)
	}
	if page >= maxPages {
		return "", fmt.Errorf("graphql %s: more than %d pages: %w", field, maxPages, ErrIncomplete)
	}
	return c.PageInfo.EndCursor, nil
}

type relatedNode struct {
	Number     int    `json:"number"`
	State      string `json:"state"`
	Repository *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

func (n relatedNode) related() RelatedIssue {
	r := RelatedIssue{Number: n.Number, State: strings.ToUpper(n.State)}
	if n.Repository != nil {
		r.Repo = n.Repository.NameWithOwner
	}
	return r
}

func (r RelatedIssue) hasIdentity() bool {
	return r.Number > 0 && strings.TrimSpace(r.Repo) != ""
}

func (c *Client) issueConnection(ctx context.Context, owner, repo string, number int, field string) ([]RelatedIssue, error) {
	query, ok := connectionQueries[field]
	if !ok {
		return nil, fmt.Errorf("unknown issue connection %q", field)
	}
	vars := map[string]string{"owner": owner, "repo": repo, "number": strconv.Itoa(number)}

	var out []RelatedIssue
	cursor := ""
	for page := 1; ; page++ {
		var raw struct {
			Repository *struct {
				Issue map[string]json.RawMessage `json:"issue"`
			} `json:"repository"`
		}
		if err := c.graphQLPage(ctx, query, vars, cursor, field, &raw); err != nil {
			return nil, err
		}
		if raw.Repository == nil || raw.Repository.Issue == nil {
			return nil, fmt.Errorf("graphql %s of #%d: issue missing: %w", field, number, ErrIncomplete)
		}
		var conn *connection[relatedNode]
		if connRaw, ok := raw.Repository.Issue[field]; ok {
			if err := json.Unmarshal(connRaw, &conn); err != nil {
				return nil, fmt.Errorf("parse graphql %s: %w: %w", field, ErrIncomplete, err)
			}
		}
		next, err := conn.nextCursor(field, page)
		if err != nil {
			return nil, err
		}
		for _, n := range conn.Nodes {
			r := n.related()
			if !r.hasIdentity() || (r.State != "OPEN" && r.State != "CLOSED") {
				return nil, fmt.Errorf("graphql %s: invalid issue node: %w", field, ErrIncomplete)
			}
			out = append(out, r)
		}
		if next == "" {
			return out, nil
		}
		cursor = next
	}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
