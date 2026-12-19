package github

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

const commentURL = "https://github.com/o/r/pull/7"

// commentNode renders one comment; edited is the raw lastEditedAt value.
func commentNode(body, author string, created time.Time, edited string) string {
	return fmt.Sprintf(`{"body":%q,"createdAt":%q,"lastEditedAt":%s,"author":{"login":%q}}`,
		body, created.UTC().Format(time.RFC3339), edited, author)
}

// commentResponse renders the read for pull request o/r#7.
func commentResponse(total int, nodes ...string) string {
	return fmt.Sprintf(`{"data":{"viewer":{"login":"me"},"repository":{"pullRequest":{"number":7,"url":%q,`+
		`"repository":{"nameWithOwner":"o/r"},"comments":{"totalCount":%d,"nodes":[%s]}}}}}`,
		commentURL, total, strings.Join(nodes, ","))
}

// postThenFail returns a gh fake whose comment write is applied and then
// fails; the read answers with read(now), where now is the write time.
func postThenFail(t *testing.T, read func(now time.Time) (string, error)) (*Client, *[][]string) {
	return installGH(t, func(args []string) (string, error) {
		if hasSeq(args, "pr", "comment") {
			return "", errors.New("connection reset")
		}
		return read(time.Now())
	})
}

func TestCommentPRConfirmsAppliedWriteWithOneRead(t *testing.T) {
	gh, calls := postThenFail(t, func(now time.Time) (string, error) {
		return commentResponse(1, commentNode("hello", "Me", now.Add(-time.Second), "null")), nil
	})
	if err := gh.CommentPR(context.Background(), "o/r", commentURL, "hello"); err != nil {
		t.Fatalf("CommentPR = %v, want the applied write confirmed", err)
	}
	if len(*calls) != 2 || !hasSeq((*calls)[0], "pr", "comment") || !hasSeq((*calls)[1], "api", "graphql") {
		t.Fatalf("calls = %q, want one post then one read", *calls)
	}
	read := strings.Join((*calls)[1], " ")
	for _, want := range []string{"viewer{login}", fmt.Sprintf("last:%d", commentScanLimit), "totalCount", "lastEditedAt", "owner=o", "name=r", "number=7"} {
		if !strings.Contains(read, want) {
			t.Errorf("read lacks %q", want)
		}
	}
	if strings.Contains(read, "mutation") || strings.Contains(read, "hello") {
		t.Errorf("read must neither write nor carry the body: %q", read)
	}
}

func TestCommentPRSuccessMakesNoRead(t *testing.T) {
	gh, calls := installGH(t, okGH)
	if err := gh.CommentPR(context.Background(), "o/r", commentURL, "hello"); err != nil || len(*calls) != 1 {
		t.Fatalf("err = %v, calls = %q, want one post and no read", err, *calls)
	}
}

func TestCommentPRKeepsOriginalErrorForUnsafeEvidence(t *testing.T) {
	const body = "hello"
	ok := func(now time.Time) string { return commentNode(body, "me", now, "null") }
	tests := map[string]func(now time.Time) (string, error){
		"stale": func(n time.Time) (string, error) {
			return commentResponse(1, commentNode(body, "me", n.Add(-time.Hour), "null")), nil
		},
		"future": func(n time.Time) (string, error) {
			return commentResponse(1, commentNode(body, "me", n.Add(time.Hour), "null")), nil
		},
		"foreign author": func(n time.Time) (string, error) {
			return commentResponse(1, commentNode(body, "other", n, "null")), nil
		},
		"edited": func(n time.Time) (string, error) {
			return commentResponse(1, commentNode(body, "me", n, `"2026-12-19T10:00:00Z"`)), nil
		},
		"different body": func(n time.Time) (string, error) {
			return commentResponse(1, commentNode(body+" ", "me", n, "null")), nil
		},
		"ambiguous":   func(n time.Time) (string, error) { return commentResponse(2, ok(n), ok(n)), nil },
		"no comments": func(time.Time) (string, error) { return commentResponse(0), nil },
		"short page":  func(n time.Time) (string, error) { return commentResponse(80, ok(n)), nil },
		"full page without older evidence": func(n time.Time) (string, error) {
			return commentResponse(80, fullCommentPage(ok(n), n.Add(-time.Second))...), nil
		},
		"short page with older comment": func(n time.Time) (string, error) {
			return commentResponse(80, commentNode("old", "me", n.Add(-time.Hour), "null"), ok(n)), nil
		},
		"blank author": func(n time.Time) (string, error) {
			return commentResponse(1, commentNode(body, "", n, "null")), nil
		},
		"count below list": func(n time.Time) (string, error) { return commentResponse(0, ok(n)), nil },
		"missing edit key": func(n time.Time) (string, error) {
			return commentResponse(1, strings.Replace(ok(n), `"lastEditedAt":null,`, "", 1)), nil
		},
		"missing author": func(n time.Time) (string, error) {
			return commentResponse(1, strings.Replace(ok(n), `"author":{"login":"me"}`, `"author":null`, 1)), nil
		},
		"missing total": func(n time.Time) (string, error) {
			return strings.Replace(commentResponse(1, ok(n)), `"totalCount":1,`, "", 1), nil
		},
		"bad timestamp": func(n time.Time) (string, error) {
			return strings.Replace(commentResponse(1, ok(n)), `"createdAt":"`, `"createdAt":"x`, 1), nil
		},
		"other number": func(n time.Time) (string, error) {
			return strings.Replace(commentResponse(1, ok(n)), `"number":7`, `"number":8`, 1), nil
		},
		"other url": func(n time.Time) (string, error) {
			return strings.Replace(commentResponse(1, ok(n)), "pull/7", "pull/8", 1), nil
		},
		"other repo": func(n time.Time) (string, error) {
			return strings.Replace(commentResponse(1, ok(n)), `"nameWithOwner":"o/r"`, `"nameWithOwner":"o/x"`, 1), nil
		},
		"no viewer": func(n time.Time) (string, error) {
			return strings.Replace(commentResponse(1, ok(n)), `"viewer":{"login":"me"}`, `"viewer":null`, 1), nil
		},
		"graphql errors": func(n time.Time) (string, error) {
			return strings.Replace(commentResponse(1, ok(n)), `{"data"`, `{"errors":[{"message":"x"}],"data"`, 1), nil
		},
		"no pull request": func(time.Time) (string, error) {
			return `{"data":{"viewer":{"login":"me"},"repository":{"pullRequest":null}}}`, nil
		},
		"undecodable": func(time.Time) (string, error) { return "{", nil },
		"read fails":  func(time.Time) (string, error) { return "", errors.New("timeout") },
	}
	for name, read := range tests {
		t.Run(name, func(t *testing.T) {
			gh, calls := postThenFail(t, read)
			err := gh.CommentPR(context.Background(), "o/r", commentURL, body)
			if err == nil || err.Error() != "gh pr comment "+commentURL+": connection reset" {
				t.Fatalf("err = %v, want the original write error", err)
			}
			if len(*calls) != 2 {
				t.Errorf("calls = %q, want one post and one read, no repeat", *calls)
			}
		})
	}
}

// fullCommentPage returns commentScanLimit comments: match plus filler with
// another body, created at filler.
func fullCommentPage(match string, filler time.Time) []string {
	nodes := []string{match}
	for len(nodes) < commentScanLimit {
		nodes = append(nodes, commentNode("other", "me", filler, "null"))
	}
	return nodes
}

func TestCommentPRConfirmsOnlyInsideWindowEdges(t *testing.T) {
	// A full page of the newest comments is enough when one predates the window.
	gh, _ := postThenFail(t, func(now time.Time) (string, error) {
		return commentResponse(80, fullCommentPage(commentNode("hi", "me", now, "null"), now.Add(-time.Hour))...), nil
	})
	if err := gh.CommentPR(context.Background(), "o/r", commentURL, "hi"); err != nil {
		t.Fatalf("covered truncated read: %v", err)
	}
	// Whole-second truncation by GitHub lands slightly before the call started.
	gh, _ = postThenFail(t, func(now time.Time) (string, error) {
		return commentResponse(1, commentNode("hi", "ME", now.Truncate(time.Second), "null")), nil
	})
	if err := gh.CommentPR(context.Background(), "o/r", commentURL, "hi"); err != nil {
		t.Fatalf("truncated timestamp and login case: %v", err)
	}
}

func TestCommentPRCancellationNeverReadsOrConfirms(t *testing.T) {
	t.Run("canceled by the failing write", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		gh, calls := installGH(t, func([]string) (string, error) {
			cancel()
			return "", context.Canceled
		})
		err := gh.CommentPR(ctx, "o/r", commentURL, "hi")
		if !errors.Is(err, context.Canceled) || len(*calls) != 1 {
			t.Fatalf("err = %v, calls = %q, want the cancellation and no read", err, *calls)
		}
	})
	t.Run("canceled during the read", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		gh, calls := installGH(t, func(args []string) (string, error) {
			if hasSeq(args, "pr", "comment") {
				return "", errors.New("connection reset")
			}
			cancel()
			return commentResponse(1, commentNode("hi", "me", time.Now(), "null")), nil
		})
		err := gh.CommentPR(ctx, "o/r", commentURL, "hi")
		if err == nil || !strings.Contains(err.Error(), "connection reset") || len(*calls) != 2 {
			t.Fatalf("err = %v, calls = %q, want the original error", err, *calls)
		}
	})
}

func TestCommentPRDoesNotReadForIncompleteExpectation(t *testing.T) {
	for name, tc := range map[string]struct{ repo, url, body string }{
		"other repository": {"o/x", commentURL, "hi"},
		"bad URL":          {"o/r", "https://example.com/o/r/pull/7", "hi"},
		"empty body":       {"o/r", commentURL, ""},
	} {
		t.Run(name, func(t *testing.T) {
			gh, calls := installGH(t, func([]string) (string, error) { return "", errors.New("boom") })
			if err := gh.CommentPR(context.Background(), tc.repo, tc.url, tc.body); err == nil || len(*calls) != 1 {
				t.Fatalf("err = %v, calls = %q, want the original error after one post", err, *calls)
			}
		})
	}
}
