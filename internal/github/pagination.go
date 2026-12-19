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

// restPerPage is the page size requested from GitHub REST list endpoints.
const restPerPage = 100

// maxPages bounds every paginated query. Reaching it means the result set is
// larger than the host is prepared to reconcile, so the query reports
// ErrIncomplete instead of returning a partial list.
const maxPages = 100

// ErrIncomplete reports that a paginated GitHub query could not be followed
// to exhaustion (missing cursor, page limit, absent data). Callers must defer
// decisions that depend on the result instead of acting on partial data.
var ErrIncomplete = errors.New("incomplete GitHub result")

// ErrUnsupported reports that GitHub explicitly does not support a native
// relationship field (such as Issue.blockedBy or Issue.subIssues). Callers may
// fall back to textual relationships only for this error.
var ErrUnsupported = errors.New("native relationship unsupported")

// RelatedIssue identifies an issue returned by a native GitHub relationship,
// keeping its repository so cross-repository references are not confused
// with same-numbered issues of the configured repository.
type RelatedIssue struct {
	// Repo is the "owner/name" of the issue's repository.
	Repo string
	// Number is the issue number within Repo.
	Number int
	// State is the authoritative issue state reported by GitHub (OPEN/CLOSED).
	State string
}

// IsOpen reports whether r is OPEN.
func (r RelatedIssue) IsOpen() bool {
	return strings.EqualFold(r.State, "OPEN")
}

// InRepo reports whether r belongs to owner/repo (case-insensitive). An empty
// Repo is treated as belonging to the configured repository.
func (r RelatedIssue) InRepo(owner, repo string) bool {
	return r.Repo == "" || strings.EqualFold(r.Repo, owner+"/"+repo)
}

// Ref returns "#N" for issues of owner/repo and "other/repo#N" otherwise.
func (r RelatedIssue) Ref(owner, repo string) string {
	if r.InRepo(owner, repo) {
		return "#" + strconv.Itoa(r.Number)
	}
	return r.Repo + "#" + strconv.Itoa(r.Number)
}

// restList fetches every page of the REST list endpoint path (which may
// already carry a query string) and decodes the concatenated items. It stops
// after the first page shorter than restPerPage. Any failed or malformed page
// aborts the whole listing so callers never see a partial result.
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
			return nil, fmt.Errorf("gh api %s: %w", url, err)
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

// pageInfo is the GraphQL connection cursor block.
type pageInfo struct {
	HasNextPage *bool  `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

// connection holds one page of a GraphQL relationship.
type connection[T any] struct {
	PageInfo pageInfo `json:"pageInfo"`
	Nodes    []T      `json:"nodes"`
}

// graphQLPage runs query with vars and an optional endCursor variable, then
// decodes the response "data" into data. GraphQL errors become Go errors;
// a schema error for a native Issue relationship on its first page becomes
// ErrUnsupported.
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
			// hostcmd wraps gh's stderr with the process exit status.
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

// unsupportedFieldMessage returns GitHub's schema error for a native Issue
// relationship that can use textual fallback.
func unsupportedFieldMessage(field string) string {
	if field == "blockedBy" || field == "subIssues" {
		return "Field '" + field + "' doesn't exist on type 'Issue'"
	}
	return ""
}

// nextCursor validates the connection and returns the cursor of the next page, or ""
// when the connection is exhausted.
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

// relatedNode is a GraphQL issue node carrying its repository.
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

// issueConnection fetches every page of the Issue connection field (for
// example "blockedBy" or "subIssues") of issue number in owner/repo.
func (c *Client) issueConnection(ctx context.Context, owner, repo string, number int, field string) ([]RelatedIssue, error) {
	query := fmt.Sprintf(`query($owner: String!, $repo: String!, $number: Int!, $endCursor: String) {
  repository(owner: $owner, name: $repo) {
    issue(number: $number) {
      %s(first: 100, after: $endCursor) {
        pageInfo { hasNextPage endCursor }
        nodes { number state repository { nameWithOwner } }
      }
    }
  }
}`, field)
	vars := map[string]string{"owner": owner, "repo": repo, "number": strconv.Itoa(number)}

	var out []RelatedIssue
	cursor := ""
	for page := 1; ; page++ {
		// The connection field name is dynamic, so decode it in two steps.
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
