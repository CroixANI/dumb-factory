package github

import (
	"embed"
	"strconv"
	"strings"
	"text/template"
)

//go:embed queries/visibility.graphql
var visibilityQuery string

//go:embed queries/approval.graphql
var approvalQuery string

//go:embed queries/archive-approval.graphql
var archiveApprovalQuery string

//go:embed queries/feature-archive-access.graphql
var featureArchiveAccessQuery string

//go:embed queries/open-prs.graphql
var openPRsQuery string

//go:embed queries/pr-closing-refs.graphql
var prClosingRefsQuery string

//go:embed queries/claim-prs.graphql
var claimPRsQuery string

//go:embed queries/claim-refs.graphql
var claimRefsQuery string

//go:embed queries/claim-issue.graphql
var claimIssueQuery string

//go:embed queries/created-pr.graphql
var createdPRQuery string

//go:embed queries/comment-reconcile.graphql
var commentReconcileQuery string

//go:embed queries/account.graphql
var accountQuery string

//go:embed queries/branch-update.graphql
var branchUpdateQuery string

//go:embed queries/dispatch-state.graphql
var dispatchStateQuery string

//go:embed queries/pr-reviews.graphql
var prReviewsQuery string

//go:embed queries/*.graphql.tmpl
var queryFiles embed.FS

var queryTemplates = template.Must(template.ParseFS(queryFiles, "queries/*.graphql.tmpl"))

var (
	eligibilityQuery     = renderQuery("eligibility", nil)
	historyCommentsQuery = renderQuery("history-comments", nil)
	historyLabelsQuery   = renderQuery("history-labels", nil)
	historyFinalQuery    = renderQuery("history-final", nil)
	connectionQueries    = map[string]string{
		"blockedBy": renderQuery("issue-connection", "blockedBy"),
		"subIssues": renderQuery("issue-connection", "subIssues"),
	}
)

func renderQuery(name string, data any) string {
	var b strings.Builder
	if err := queryTemplates.ExecuteTemplate(&b, name+".graphql.tmpl", data); err != nil {
		panic(err)
	}
	return b.String()
}

func closingQuery(ids []string, promotion bool) string {
	quoted := make([]string, len(ids))
	for i, id := range ids {
		quoted[i] = strconv.Quote(id)
	}
	return renderQuery("closing", struct {
		IDs       string
		Promotion bool
	}{strings.Join(quoted, ", "), promotion})
}
