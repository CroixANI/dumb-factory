package delivery

import (
	"embed"
	"fmt"
	"strings"
	"text/template"

	"dumb-factory/internal/git"
	"dumb-factory/internal/runner"
)

//go:embed comments/*.md.tmpl
var commentFiles embed.FS

var commentTemplates = template.Must(template.New("comments").Option("missingkey=error").ParseFS(commentFiles, "comments/*.md.tmpl"))

func renderComment(name string, data any) string {
	var b strings.Builder
	if err := commentTemplates.ExecuteTemplate(&b, name+".md.tmpl", data); err != nil {
		panic(err)
	}
	return b.String()
}

type commentFinding struct{ Severity, Location, Text string }

type reviewCommentData struct {
	Round, MaxRounds                    int
	Reviewer, HeadSHA, Verdict, Summary string
	Findings                            []commentFinding
}

type stopCommentData struct {
	Round, MaxRounds int
	Reason           escalationReason
	Label            string
}

func escalationNote(round, maxRounds int, reason escalationReason) string {
	return renderComment("review-stopped", stopCommentData{
		Round: round, MaxRounds: maxRounds,
		Reason: reason, Label: automationStoppedLabel,
	})
}

func conflictNote(reason escalationReason) string {
	name := "conflict-stopped"
	switch reason {
	case ciUnsafe, ciBlocked, ciExhausted:
		name = "ci-stopped"
	case repairUnconfirmed, repairQuotaExhausted, repairReviewUnsaved:
		name = "repair-stopped"
	}
	return renderComment(name, stopCommentData{Reason: reason, Label: automationStoppedLabel})
}

func formatReviewComment(round, maxRounds int, provider, model, headSHA, verdict, summary string, findings []runner.ReviewComment) string {
	reviewer := strings.TrimSpace(provider)
	if reviewer == "" {
		reviewer = "unknown"
	}
	if m := strings.TrimSpace(model); m != "" {
		reviewer += " (" + m + ")"
	}

	headSHA = strings.TrimSpace(headSHA)
	if !git.IsCommitID(headSHA) {
		headSHA = ""
	}
	verdictText := strings.TrimSpace(verdict)
	switch verdictText {
	case "approve":
		verdictText = "✅ approve"
	case "request_changes":
		verdictText = "❌ request_changes"
	case "":
		verdictText = "unknown"
	}

	data := reviewCommentData{
		Round: round, MaxRounds: maxRounds,
		Reviewer: reviewer, HeadSHA: headSHA,
		Verdict: verdictText, Summary: strings.TrimSpace(summary),
		Findings: make([]commentFinding, 0, len(findings)),
	}
	for _, f := range findings {
		sev := strings.TrimSpace(f.Severity)
		if sev == "" {
			sev = "info"
		}
		loc := strings.TrimSpace(f.File)
		if loc == "" {
			loc = "general"
		} else if f.Line > 0 {
			loc = fmt.Sprintf("%s:%d", loc, f.Line)
		}
		comment := strings.Join(strings.Fields(f.Comment), " ")
		data.Findings = append(data.Findings, commentFinding{Severity: sev, Location: loc, Text: comment})
	}
	return renderComment("review", data)
}
