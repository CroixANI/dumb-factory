package hub

import (
	"unicode"
	"unicode/utf8"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/stats"
	"dumb-factory/internal/store"
)

const (
	sessionsCoverageNote = "Only recorded sessions count. The turn that recorded a session can be missing. These numbers enter no other figure, comparison or signal."
	sessionsRepoNote     = "Sessions without a repository count only when all repositories are selected."
	partialSessionsNote  = "lower bound · usage is missing from a record"
	approximateNote      = "approximate · usage can belong to an earlier day"
	approximateGapNote   = approximateNote + " and can be missing"
)

var sessionsSample = sample{"known for", "session", "sessions"}

var sessionProviderNames = map[string]string{store.SessionProviderClaude: "Claude Code", store.SessionProviderCodex: "Codex"}

type sessionsView struct {
	Summary    string
	Empty      string
	Categories tableView
	Models     tableView
	Notes      []string
}

func newSessionsView(records *fleet.SessionRecords, query stats.Query) sessionsView {
	if records == nil {
		return sessionsView{Summary: "not read yet", Empty: "The hub has not read the session records yet."}
	}
	report := stats.CalculateSessions(*records, query)
	v := sessionsView{Summary: sessionsSample.count(report.Total.Sessions) + " recorded", Notes: []string{sessionsCoverageNote, sessionsRepoNote, costNote}}
	if report.Omitted > 0 {
		v.Notes = append(v.Notes, omittedText(report.Omitted))
	}
	if report.Total.Sessions == 0 {
		v.Empty = "No session is recorded in this period."
		return v
	}
	v.Categories = sessionsTable("session-categories", "Category")
	v.Categories.addSession(rowCells{Key: "total", Name: "All sessions"}, report.Total)
	for _, row := range report.Categories {
		v.Categories.addSession(rowCells{Key: row.Category, Name: categoryName(row.Category)}, row)
	}
	v.Models = sessionsTable("session-models", "Provider · model")
	for _, row := range report.Models {
		name := shorten(firstText(sessionProviderNames[row.Provider], row.Provider, "unknown provider"), maxLabelLength) + " · " + shorten(firstText(row.Model, "unknown model"), maxLabelLength)
		v.Models.addSession(rowCells{Key: row.Provider + "/" + row.Model, Name: name}, row)
	}
	return v
}

func omittedText(omitted int) string {
	verb := " cannot be read and are left out."
	if omitted == 1 {
		verb = " cannot be read and is left out."
	}
	return count(omitted, "session record", "session records") + verb
}

func sessionsTable(key, name string) tableView {
	return tableView{Key: key, Name: name, Head: []string{"Sessions", "Input", "Output", "Reported cost"}}
}

func categoryName(category string) string {
	if category == "" {
		return "unknown category"
	}
	first, size := utf8.DecodeRuneInString(category)
	return shorten(string(unicode.ToUpper(first))+category[size:], maxLabelLength)
}

func (t *tableView) addSession(row rowCells, session stats.SessionRow) {
	switch {
	case session.ApproximateDays && session.Partial:
		row.Sub = approximateGapNote
	case session.ApproximateDays:
		row.Sub = approximateNote
	case session.Partial:
		row.Sub = partialSessionsNote
	}
	tokens := func(value float64) string { return "≥ " + tokensText(value) }
	t.add(row, []figureView{countFigure(session.Sessions)},
		[]figureView{sessionFigure(tokensText, tokens, session.InputTokens, session)},
		[]figureView{sessionFigure(tokensText, tokens, session.OutputTokens, session)},
		[]figureView{sessionFigure(costText, costBoundText, session.CostUSD, session)})
}

func sessionFigure[T int64 | float64](exact, bound unit, m store.Metric[T], session stats.SessionRow) figureView {
	v := figureView{Value: "unknown", State: "unknown"}
	if m.Total != nil {
		value := float64(*m.Total)
		switch {
		case session.ApproximateDays:
			v.Value, v.State = "about "+exact(value), "partial"
		case session.Partial:
			v.Value, v.State = bound(value), "partial"
		default:
			v.Value, v.State = exact(value), "complete"
		}
	}
	if m.Measured < m.Eligible {
		v.Notes = []string{sessionsSample.coverage(stats.Coverage{Counted: m.Measured, Total: m.Eligible})}
	}
	return v
}
