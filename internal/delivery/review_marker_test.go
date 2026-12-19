package delivery

import (
	"errors"
	"strings"
	"testing"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const markerPR = 116

var markerTrusted = github.PRActor{Login: "factory-bot", Type: "User"}

func markerFor(kind ReviewMarkerKind) ReviewMarker {
	return ReviewMarker{Repo: "Owner/Repo", PR: markerPR, HeadSHA: legacySHA(0), Round: 2, Kind: kind}
}

// markerKeyFor is the key spelled out so it pins the stored format.
func markerKeyFor(kind string) string {
	return "df:v1:" + kind + ":owner/repo#116@" + legacySHA(0) + ":r2"
}

func markerLine(kind string) string {
	return "<!-- dumb-factory:review-effect " + markerKeyFor(kind) + " -->"
}

func markedBody(t *testing.T, kind ReviewMarkerKind) string {
	t.Helper()
	body, err := MarkReviewBody(markerVisible, markerFor(kind))
	if err != nil {
		t.Fatalf("MarkReviewBody: %v", err)
	}
	return body
}

var markerVisible = formatReviewComment(2, 3, "antigravity", "", legacySHA(0), runner.VerdictRequestChanges, "A summary.",
	[]runner.ReviewComment{{File: "internal/a.go", Line: 3, Severity: "minor", Comment: "fix it"}})

func markerHistory(comments ...github.PRComment) github.PRHistory {
	return github.PRHistory{
		Repo: "owner/repo", URL: "https://github.com/Owner/Repo/pull/116", Number: markerPR,
		HeadSHA: legacySHA(1), Viewer: markerTrusted.Login, Comments: comments,
	}
}

func markerComment(n int, body string) github.PRComment {
	return legacyComment(n, markerTrusted, body)
}

func TestReviewMarkerKeyFormat(t *testing.T) {
	for _, kind := range []ReviewMarkerKind{ReviewMarkerReview, ReviewMarkerEscalation} {
		key, err := markerFor(kind).Key()
		if err != nil {
			t.Fatalf("Key(%s): %v", kind, err)
		}
		if want := markerKeyFor(string(kind)); key != want {
			t.Errorf("Key(%s) = %q, want %q", kind, key, want)
		}
	}
	a, _ := markerFor(ReviewMarkerReview).Key()
	b, _ := markerFor(ReviewMarkerEscalation).Key()
	if a == b {
		t.Fatal("review and escalation share a key")
	}
}

func TestReviewMarkerKeyNormalizesRepositoryAndSHACase(t *testing.T) {
	m := markerFor(ReviewMarkerReview)
	m.Repo, m.HeadSHA = "OWNER/repo", strings.ToUpper(legacySHA(3))
	got, err := m.Key()
	if err != nil {
		t.Fatal(err)
	}
	if want := "df:v1:review:owner/repo#116@" + legacySHA(3) + ":r2"; got != want {
		t.Fatalf("Key = %q, want %q", got, want)
	}
}

func TestReviewMarkerKeyRejectsUnboundContext(t *testing.T) {
	tests := map[string]func(*ReviewMarker){
		"empty repository":       func(m *ReviewMarker) { m.Repo = "" },
		"no owner":               func(m *ReviewMarker) { m.Repo = "/repo" },
		"no name":                func(m *ReviewMarker) { m.Repo = "owner/" },
		"extra segment":          func(m *ReviewMarker) { m.Repo = "owner/repo/x" },
		"space in repository":    func(m *ReviewMarker) { m.Repo = "owner/re po" },
		"separator in name":      func(m *ReviewMarker) { m.Repo = "owner/re#po" },
		"marker end in name":     func(m *ReviewMarker) { m.Repo = "owner/re-->po" },
		"newline in name":        func(m *ReviewMarker) { m.Repo = "owner/re\npo" },
		"non-ASCII name":         func(m *ReviewMarker) { m.Repo = "owner/répo" },
		"zero PR":                func(m *ReviewMarker) { m.PR = 0 },
		"negative PR":            func(m *ReviewMarker) { m.PR = -1 },
		"short SHA":              func(m *ReviewMarker) { m.HeadSHA = legacySHA(0)[:12] },
		"non-hex SHA":            func(m *ReviewMarker) { m.HeadSHA = strings.Repeat("g", 40) },
		"padded SHA":             func(m *ReviewMarker) { m.HeadSHA = " " + legacySHA(0) },
		"zero round":             func(m *ReviewMarker) { m.Round = 0 },
		"round above the budget": func(m *ReviewMarker) { m.Round = store.MaxReviewRounds + 1 },
		"unknown kind":           func(m *ReviewMarker) { m.Kind = "comment" },
		"empty kind":             func(m *ReviewMarker) { m.Kind = "" },
		"kind with separator":    func(m *ReviewMarker) { m.Kind = "review:r9" },
		"overlong repository": func(m *ReviewMarker) {
			m.Repo = "o/" + strings.Repeat("a", store.MaxReviewKeyBytes)
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			m := markerFor(ReviewMarkerReview)
			mutate(&m)
			key, err := m.Key()
			if !errors.Is(err, ErrReviewMarkerContext) || key != "" {
				t.Fatalf("Key = %q, %v; want ErrReviewMarkerContext", key, err)
			}
			if _, err := MarkReviewBody(markerVisible, m); !errors.Is(err, ErrReviewMarkerContext) {
				t.Fatalf("MarkReviewBody = %v, want ErrReviewMarkerContext", err)
			}
		})
	}
}

func TestReviewMarkerKeyFitsStoreEffect(t *testing.T) {
	// The longest repository whose key still fits the store bound yields a
	// key of exactly that bound, within the alphabet, and the store accepts it
	// as an effect key.
	owner, name := strings.Repeat("o", 39), strings.Repeat("a", 87)
	long := owner + "/" + name
	m := ReviewMarker{Repo: long, PR: 2147483647, HeadSHA: legacySHA(5), Round: store.MaxReviewRounds, Kind: ReviewMarkerEscalation}
	key, err := m.Key()
	if err != nil {
		t.Fatalf("Key: %v", err)
	}
	if len(key) != store.MaxReviewKeyBytes {
		t.Fatalf("key has %d bytes, want exactly the store bound %d", len(key), store.MaxReviewKeyBytes)
	}
	for _, c := range []byte(key) {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._:/@#=+-", rune(c)) {
			t.Fatalf("key %q holds %q outside the store alphabet", key, c)
		}
	}

	l, err := store.AcquireRepoLock(t.TempDir(), owner, name)
	if err != nil {
		t.Fatalf("AcquireRepoLock: %v", err)
	}
	t.Cleanup(func() { _ = l.Release() })
	recs, err := l.ReviewRecords()
	if err != nil {
		t.Fatalf("ReviewRecords: %v", err)
	}
	if _, err := recs.Save(store.ReviewRecord{
		Repository: l.Repository(), Issue: 5, PR: 2147483647, Branch: "issue-5", HeadSHA: legacySHA(5),
		Round: store.MaxReviewRounds, MaxRounds: store.MaxReviewRounds, Phase: store.ReviewPhaseVerdict,
		Verdict: &store.ReviewVerdict{Verdict: store.ReviewVerdictApprove, Summary: "ok"},
		Effects: []store.ReviewEffect{{
			Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectPending,
			Round: store.MaxReviewRounds, HeadSHA: legacySHA(5),
		}},
	}); err != nil {
		t.Fatalf("store refused the marker key: %v", err)
	}

	// One more byte overflows the bound and is refused instead of truncated.
	m.Repo += "a"
	if _, err := m.Key(); !errors.Is(err, ErrReviewMarkerContext) {
		t.Fatalf("overlong key = %v, want ErrReviewMarkerContext", err)
	}
}

func TestMarkReviewBodyKeepsVisibleFormat(t *testing.T) {
	for _, kind := range []string{"review", "escalation"} {
		body := markedBody(t, ReviewMarkerKind(kind))
		if want := markerVisible + "\n" + markerLine(kind) + "\n"; body != want {
			t.Fatalf("marked body =\n%q\nwant\n%q", body, want)
		}
		if !strings.HasPrefix(body, markerVisible) {
			t.Fatal("the visible text is not an untouched prefix")
		}
	}
	// A visible text without its final line feed gets exactly one separator.
	got, err := MarkReviewBody(strings.TrimSuffix(markerVisible, "\n"), markerFor(ReviewMarkerReview))
	if err != nil || got != markerVisible+"\n"+markerLine("review")+"\n" {
		t.Fatalf("unterminated visible = %q, %v", got, err)
	}
}

func TestMarkReviewBodyRefusesEmbeddedMarkers(t *testing.T) {
	m := markerFor(ReviewMarkerReview)
	for name, visible := range map[string]string{
		"empty":              "",
		"whitespace only":    " \n",
		"our marker":         "text\n" + markerLine("review") + "\n",
		"another effect":     "text " + markerLine("escalation"),
		"namespace":          "see dumb-factory:review-effect for details",
		"upper-case marker":  "<!-- DUMB-FACTORY:REVIEW-EFFECT x -->",
		"mixed-case marker":  "<!-- Dumb-Factory:Review-Effect df:v1:review:o/r#1@x:r1 -->",
		"carriage return":    "text\r\n",
		"NUL":                "text\x00",
		"invalid UTF-8":      "text\xff",
		"oversized":          strings.Repeat("a", legacyMaxBodyBytes+1),
		"summary with trace": "A summary " + strings.ToUpper(markerKeyFor("review")),
	} {
		t.Run(name, func(t *testing.T) {
			if body, err := MarkReviewBody(visible, m); !errors.Is(err, ErrReviewMarkerContext) || body != "" {
				t.Fatalf("MarkReviewBody = %q, %v; want ErrReviewMarkerContext", body, err)
			}
		})
	}
}

func TestMarkedBodyAppearsAsInvisibleHTMLComment(t *testing.T) {
	body := markedBody(t, ReviewMarkerReview)
	last := strings.LastIndex(strings.TrimSuffix(body, "\n"), "\n") + 1
	line := strings.TrimSuffix(body[last:], "\n")
	if !strings.HasPrefix(line, "<!-- ") || !strings.HasSuffix(line, " -->") || strings.Count(body, "-->") != 1 {
		t.Fatalf("marker line %q is not one HTML comment on its own final line", line)
	}
}

func TestMarkedBodyIsNotALegacyRecord(t *testing.T) {
	// A marked comment is a new-format record. The legacy parser compares
	// bodies byte for byte, so it refuses one instead of guessing from it:
	// legacy parsing never covers a PR that carries marked comments.
	in := legacyInput(legacySHA(0), 3,
		legacyComment(1, legacyFactory, markedBodyFor(t, 1)),
		legacyComment(2, legacyFactory, legacyEscalationStopped(1, 3, legacyFixFailedText)))
	if _, err := ParseLegacyReviewPair(in); err == nil {
		t.Fatal("legacy parser accepted a marked review comment")
	} else if legacyCode(t, err) != LegacyRefusedMalformed {
		t.Fatalf("code = %q, want %q", legacyCode(t, err), LegacyRefusedMalformed)
	}
}

func markedBodyFor(t *testing.T, round int) string {
	t.Helper()
	m := ReviewMarker{Repo: "o/r", PR: 116, HeadSHA: legacySHA(0), Round: round, Kind: ReviewMarkerReview}
	body, err := MarkReviewBody(legacyReviewBody(round, 3, legacySHA(0), runner.VerdictRequestChanges), m)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestFindReviewMarkerUniqueExactMatch(t *testing.T) {
	body := markedBody(t, ReviewMarkerReview)
	h := markerHistory(
		markerComment(1, "plain comment"),
		markerComment(2, markedBody(t, ReviewMarkerEscalation)),
		markerComment(3, body),
		legacyComment(4, github.PRActor{Login: "someone", Type: "User"}, "unrelated"),
	)
	id, err := FindReviewMarker(h, markerTrusted, markerFor(ReviewMarkerReview), body)
	if err != nil || id != "IC_3" {
		t.Fatalf("FindReviewMarker = %q, %v; want IC_3", id, err)
	}
	id, err = FindReviewMarker(h, markerTrusted, markerFor(ReviewMarkerEscalation), markedBody(t, ReviewMarkerEscalation))
	if err != nil || id != "IC_2" {
		t.Fatalf("escalation = %q, %v; want IC_2", id, err)
	}
}

func TestFindReviewMarkerMatchesRepositoryAndLoginCaseInsensitively(t *testing.T) {
	body := markedBody(t, ReviewMarkerReview)
	h := markerHistory(markerComment(1, body))
	h.Repo, h.Viewer = "OWNER/REPO", "Factory-Bot"
	if id, err := FindReviewMarker(h, markerTrusted, markerFor(ReviewMarkerReview), body); err != nil || id != "IC_1" {
		t.Fatalf("FindReviewMarker = %q, %v; want IC_1", id, err)
	}
}

func TestFindReviewMarkerAbsence(t *testing.T) {
	body := markedBody(t, ReviewMarkerReview)
	other := func(mutate func(*ReviewMarker)) string {
		m := markerFor(ReviewMarkerReview)
		mutate(&m)
		b, err := MarkReviewBody(markerVisible, m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	tests := map[string]github.PRHistory{
		"no comments": markerHistory(),
		"only plain comments": markerHistory(
			markerComment(1, "## Automated review — round 2/3"),
			markerComment(2, "text mentioning <!-- another comment -->")),
		"other effect kind":  markerHistory(markerComment(1, markedBody(t, ReviewMarkerEscalation))),
		"other round":        markerHistory(markerComment(1, other(func(m *ReviewMarker) { m.Round = 3 }))),
		"other reviewed SHA": markerHistory(markerComment(1, other(func(m *ReviewMarker) { m.HeadSHA = legacySHA(2) }))),
		"other PR":           markerHistory(markerComment(1, other(func(m *ReviewMarker) { m.PR = 117 }))),
		"other repository":   markerHistory(markerComment(1, other(func(m *ReviewMarker) { m.Repo = "owner/other" }))),
		"a prefix of the key": markerHistory(markerComment(1,
			"<!-- dumb-factory:review-effect df:v1:review:owner/repo#11@"+legacySHA(0)+":r2 -->")),
	}
	for name, h := range tests {
		t.Run(name, func(t *testing.T) {
			id, err := FindReviewMarker(h, markerTrusted, markerFor(ReviewMarkerReview), body)
			if !errors.Is(err, ErrReviewMarkerAbsent) || id != "" {
				t.Fatalf("FindReviewMarker = %q, %v; want ErrReviewMarkerAbsent", id, err)
			}
			if errors.Is(err, ErrReviewMarkerAmbiguous) || errors.Is(err, ErrReviewMarkerContext) {
				t.Fatalf("absence also matches another class: %v", err)
			}
		})
	}
}

func TestFindReviewMarkerAmbiguity(t *testing.T) {
	body := markedBody(t, ReviewMarkerReview)
	key := markerKeyFor("review")
	otherAuthor := github.PRActor{Login: "mallory", Type: "User"}
	sameLoginBot := github.PRActor{Login: markerTrusted.Login, Type: "Bot"}
	edited := markerComment(1, body)
	edited.Edited, edited.LastEditedAt = true, edited.CreatedAt.Add(1)

	tests := map[string][]github.PRComment{
		"duplicate exact comments": {markerComment(1, body), markerComment(2, body)},
		"edited exact comment":     {edited},
		"edited and a clean copy":  {edited, markerComment(2, body)},
		"foreign author copy":      {legacyComment(1, otherAuthor, body)},
		"foreign copy beside ours": {markerComment(1, body), legacyComment(2, otherAuthor, body)},
		"same login other type":    {legacyComment(1, sameLoginBot, body)},
		"foreign author marker only": {
			legacyComment(1, otherAuthor, "<!-- dumb-factory:review-effect "+key+" -->\n")},
		"body with different visible text": {markerComment(1, "Looks fine.\n"+markerLine("review")+"\n")},
		"body without final line feed":     {markerComment(1, strings.TrimSuffix(body, "\n"))},
		"body with trailing text":          {markerComment(1, body+"extra\n")},
		"body with leading text":           {markerComment(1, "extra\n"+body)},
		"body with CRLF":                   {markerComment(1, strings.ReplaceAll(body, "\n", "\r\n"))},
		"marker embedded in the summary": {
			markerComment(1, markerVisible+"\nquoted: "+markerLine("review")+"\n")},
		"marker in the middle of a comment": {
			markerComment(1, "before\n"+markerLine("review")+"\nafter\n")},
		"marker twice in one comment": {markerComment(1, body+markerLine("review")+"\n")},
		"marker quoted by a person": {
			legacyComment(1, otherAuthor, "> "+markerLine("review")+"\n\nreplying")},
		"bare key in a comment": {markerComment(1, "key "+key)},
		"upper-case key":        {markerComment(1, "<!-- dumb-factory:review-effect "+strings.ToUpper(key)+" -->\n")},
		"key in mixed case":     {markerComment(1, "<!-- dumb-factory:review-effect df:V1:Review:Owner/Repo#116@"+legacySHA(0)+":r2 -->\n")},
		"marker wrapped in a code span": {
			markerComment(1, markerVisible+"\n`"+markerLine("review")+"`\n")},
	}
	for name, comments := range tests {
		t.Run(name, func(t *testing.T) {
			id, err := FindReviewMarker(markerHistory(comments...), markerTrusted, markerFor(ReviewMarkerReview), body)
			if !errors.Is(err, ErrReviewMarkerAmbiguous) || id != "" {
				t.Fatalf("FindReviewMarker = %q, %v; want ErrReviewMarkerAmbiguous", id, err)
			}
			if errors.Is(err, ErrReviewMarkerAbsent) {
				t.Fatalf("ambiguity also reads as absence: %v", err)
			}
		})
	}
}

func TestFindReviewMarkerAmbiguityBeatsAUniqueLookingMatch(t *testing.T) {
	// One clean exact comment does not hide a later spoofed or edited
	// copy: the host cannot tell which of them is its own write.
	body := markedBody(t, ReviewMarkerReview)
	h := markerHistory(markerComment(1, body), legacyComment(2, github.PRActor{Login: "mallory", Type: "User"}, body))
	if _, err := FindReviewMarker(h, markerTrusted, markerFor(ReviewMarkerReview), body); !errors.Is(err, ErrReviewMarkerAmbiguous) {
		t.Fatalf("FindReviewMarker = %v, want ErrReviewMarkerAmbiguous", err)
	}
}

func TestFindReviewMarkerRejectsWrongContext(t *testing.T) {
	body := markedBody(t, ReviewMarkerReview)
	good := markerHistory(markerComment(1, body))
	want := markerFor(ReviewMarkerReview)

	history := map[string]func(*github.PRHistory){
		"another repository":     func(h *github.PRHistory) { h.Repo = "owner/other" },
		"empty repository":       func(h *github.PRHistory) { h.Repo = "" },
		"another number":         func(h *github.PRHistory) { h.Number = 117 },
		"another URL repository": func(h *github.PRHistory) { h.URL = "https://github.com/owner/other/pull/116" },
		"another URL number":     func(h *github.PRHistory) { h.URL = "https://github.com/owner/repo/pull/117" },
		"unparsable URL":         func(h *github.PRHistory) { h.URL = "not a url" },
		"viewer is someone else": func(h *github.PRHistory) { h.Viewer = "mallory" },
		"no viewer":              func(h *github.PRHistory) { h.Viewer = "" },
		"head is not a commit":   func(h *github.PRHistory) { h.HeadSHA = "main" },
		"no head":                func(h *github.PRHistory) { h.HeadSHA = "" },
		"comment without an ID": func(h *github.PRHistory) {
			h.Comments = []github.PRComment{markerComment(1, body)}
			h.Comments[0].ID = ""
		},
	}
	for name, mutate := range history {
		t.Run("history/"+name, func(t *testing.T) {
			h := good
			h.Comments = append([]github.PRComment(nil), good.Comments...)
			mutate(&h)
			id, err := FindReviewMarker(h, markerTrusted, want, body)
			if !errors.Is(err, ErrReviewMarkerContext) || id != "" {
				t.Fatalf("FindReviewMarker = %q, %v; want ErrReviewMarkerContext", id, err)
			}
		})
	}

	trusted := map[string]github.PRActor{
		"no login":          {Type: "User"},
		"no type":           {Login: markerTrusted.Login},
		"not the viewer":    {Login: "mallory", Type: "User"},
		"the viewer's type": {Login: markerTrusted.Login, Type: "Bot"},
	}
	for name, actor := range trusted {
		t.Run("trusted/"+name, func(t *testing.T) {
			id, err := FindReviewMarker(good, actor, want, body)
			// A viewer of another type simply does not own the comment; the
			// other cases are refused before any comment is read.
			switch name {
			case "the viewer's type":
				if !errors.Is(err, ErrReviewMarkerAmbiguous) {
					t.Fatalf("FindReviewMarker = %q, %v; want ErrReviewMarkerAmbiguous", id, err)
				}
			default:
				if !errors.Is(err, ErrReviewMarkerContext) || id != "" {
					t.Fatalf("FindReviewMarker = %q, %v; want ErrReviewMarkerContext", id, err)
				}
			}
		})
	}

	bodies := map[string]string{
		"empty body":              "",
		"no marker":               markerVisible,
		"marker of another round": markedBodyFor(t, 1),
		"marker of another kind":  markedBody(t, ReviewMarkerEscalation),
		"marker not last":         markerLine("review") + "\n" + markerVisible,
		"marker twice":            body + markerLine("review") + "\n",
		"no final line feed":      strings.TrimSuffix(body, "\n"),
		"unmarked trailing text":  body + "tail\n",
	}
	for name, b := range bodies {
		t.Run("body/"+name, func(t *testing.T) {
			id, err := FindReviewMarker(good, markerTrusted, want, b)
			if !errors.Is(err, ErrReviewMarkerContext) || id != "" {
				t.Fatalf("FindReviewMarker = %q, %v; want ErrReviewMarkerContext", id, err)
			}
		})
	}

	bad := want
	bad.Round = 0
	if _, err := FindReviewMarker(good, markerTrusted, bad, body); !errors.Is(err, ErrReviewMarkerContext) {
		t.Fatalf("invalid marker = %v, want ErrReviewMarkerContext", err)
	}
}

func TestFindReviewMarkerErrorsDoNotRepeatCommentText(t *testing.T) {
	secret := "SECRET-COMMENT-TEXT"
	body := markedBody(t, ReviewMarkerReview)
	h := markerHistory(
		legacyComment(1, github.PRActor{Login: "mallory", Type: "User"}, secret+" "+markerLine("review")),
		markerComment(2, body))
	_, err := FindReviewMarker(h, markerTrusted, markerFor(ReviewMarkerReview), body)
	if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "mallory") {
		t.Fatalf("error %v repeats comment content", err)
	}
}

func TestFindReviewMarkerDoesNotChangeTheHistory(t *testing.T) {
	body := markedBody(t, ReviewMarkerReview)
	h := markerHistory(markerComment(1, body), markerComment(2, "plain"))
	before := append([]github.PRComment(nil), h.Comments...)
	if _, err := FindReviewMarker(h, markerTrusted, markerFor(ReviewMarkerReview), body); err != nil {
		t.Fatal(err)
	}
	for i := range before {
		if h.Comments[i] != before[i] {
			t.Fatalf("comment %d changed", i)
		}
	}
}
