package github

import (
	"context"
	"strings"
	"testing"
)

func TestConnectionQueries(t *testing.T) {
	for _, field := range []string{"blockedBy", "subIssues"} {
		if !strings.Contains(connectionQueries[field], field+"(first: 100, after: $endCursor)") {
			t.Errorf("wrong pagination for %s", field)
		}
	}
	if _, err := new(Client).issueConnection(context.Background(), "o", "r", 1, "unknown"); err == nil {
		t.Fatal("accepted unknown connection")
	}
}

func TestClosingQuerySelections(t *testing.T) {
	for _, promotion := range []bool{false, true} {
		for _, ids := range [][]string{nil, {"first", "second"}} {
			query := closingQuery(ids, promotion)
			if strings.Contains(query, "promotionEvents: timelineItems") != promotion {
				t.Errorf("unexpected promotion selection for promotion=%t", promotion)
			}
			if len(ids) == 0 {
				if strings.Contains(query, "nodes(ids:") {
					t.Error("empty node lookup")
				}
			} else if !strings.Contains(query, `nodes(ids: ["first", "second"])`) {
				t.Error("missing ordered node lookup")
			}
			if !strings.HasSuffix(query, "\n}") || strings.Contains(query, "{{") {
				t.Errorf("incomplete closing query: %s", query)
			}
		}
	}
}
