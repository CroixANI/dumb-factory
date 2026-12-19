package delivery

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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

// markerPinnedKeys are the keys of markerFor spelled out, so they pin the
// stored format: a change of the canonical encoding fails here before it
// orphans markers that were already posted.
var markerPinnedKeys = map[string]string{
	"review":     "df:v1:review:22c8925f9f838e19eac55db06af6cd086b40153a91f2a8ac424cdbb750297459",
	"escalation": "df:v1:escalation:3f73600e25cecb7ffd8ae7cca172fdf582c1ad804776f816511d17e473d148b2",
}

func markerKeyFor(kind string) string { return markerPinnedKeys[kind] }

// markerKeyOf is an independent statement of the canonical encoding: the
// domain line, then every field of the identity as "<length>:<value>" lines.
func markerKeyOf(kind, repo string, pr int, sha string, round int) string {
	canonical := "dumb-factory review-effect key v1\n"
	for _, f := range []string{kind, repo, fmt.Sprint(pr), sha, fmt.Sprint(round)} {
		canonical += fmt.Sprintf("%d:%s\n", len(f), f)
	}
	sum := sha256.Sum256([]byte(canonical))
	return "df:v1:" + kind + ":" + hex.EncodeToString(sum[:])
}

// markerBodyAt returns the marked body of one round of the standard marker.
func markerBodyAt(t *testing.T, kind ReviewMarkerKind, round int) (ReviewMarker, string) {
	t.Helper()
	m := markerFor(kind)
	m.Round = round
	body, err := MarkReviewBody(markerVisible, m)
	if err != nil {
		t.Fatalf("MarkReviewBody(round %d): %v", round, err)
	}
	return m, body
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
			t.Errorf("Key(%s) = %q, want pinned %q", kind, key, want)
		}
		if want := markerKeyOf(string(kind), "owner/repo", markerPR, legacySHA(0), 2); key != want {
			t.Errorf("Key(%s) = %q, want %q from the canonical encoding", kind, key, want)
		}
	}
}

func TestReviewMarkerKeyBindsEveryField(t *testing.T) {
	base := markerFor(ReviewMarkerReview)
	baseKey, _ := base.Key()
	variants := map[string]func(*ReviewMarker){
		"kind":       func(m *ReviewMarker) { m.Kind = ReviewMarkerEscalation },
		"repository": func(m *ReviewMarker) { m.Repo = "owner/repo2" },
		"owner":      func(m *ReviewMarker) { m.Repo = "owner2/repo" },
		"PR":         func(m *ReviewMarker) { m.PR = 1161 },
		"SHA":        func(m *ReviewMarker) { m.HeadSHA = legacySHA(1) },
		"round":      func(m *ReviewMarker) { m.Round = 3 },
	}
	seen := map[string]string{baseKey: "base"}
	for name, mutate := range variants {
		m := base
		mutate(&m)
		key, err := m.Key()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if prev, dup := seen[key]; dup {
			t.Errorf("changing the %s gives the same key as %s", name, prev)
		}
		seen[key] = name
	}
}

func TestReviewMarkerKeyNormalizesRepositoryAndSHACase(t *testing.T) {
	m := markerFor(ReviewMarkerReview)
	m.Repo, m.HeadSHA = "OWNER/repo", strings.ToUpper(legacySHA(3))
	got, err := m.Key()
	if err != nil {
		t.Fatal(err)
	}
	if want := markerKeyOf("review", "owner/repo", markerPR, legacySHA(3), 2); got != want {
		t.Fatalf("Key = %q, want %q", got, want)
	}
}

// TestReviewMarkerKeysNeverContainEachOther guards the substring search of
// FindReviewMarker: no key may be a prefix, suffix or part of another, so the
// lookup of round 1 cannot see round 10 and that of round 2 not round 20.
func TestReviewMarkerKeysNeverContainEachOther(t *testing.T) {
	var keys []string
	for _, kind := range []ReviewMarkerKind{ReviewMarkerReview, ReviewMarkerEscalation} {
		for round := 1; round <= store.MaxReviewRounds; round++ {
			m := markerFor(kind)
			m.Round = round
			key, err := m.Key()
			if err != nil {
				t.Fatalf("Key(%s, round %d): %v", kind, round, err)
			}
			if len(key) != len(reviewKeyPrefix)+len(kind)+1+64 {
				t.Fatalf("key %q has no fixed shape", key)
			}
			keys = append(keys, key)
		}
	}
	for i, a := range keys {
		for j, b := range keys {
			if i != j && strings.Contains(b, a) {
				t.Fatalf("key %q is part of key %q", a, b)
			}
		}
	}
}

func TestReviewMarkerKeyRejectsUnboundContext(t *testing.T) {
	tests := map[string]func(*ReviewMarker){
		"empty repository":       func(m *ReviewMarker) { m.Repo = "" },
		"no owner":               func(m *ReviewMarker) { m.Repo = "/repo" },
		"no name":                func(m *ReviewMarker) { m.Repo = "owner/" },
		"extra segment":          func(m *ReviewMarker) { m.Repo = "owner/repo/x" },
		"dot owner":              func(m *ReviewMarker) { m.Repo = "./repo" },
		"dot-dot owner":          func(m *ReviewMarker) { m.Repo = "../repo" },
		"dot name":               func(m *ReviewMarker) { m.Repo = "owner/." },
		"dot-dot name":           func(m *ReviewMarker) { m.Repo = "owner/.." },
		"leading dot name":       func(m *ReviewMarker) { m.Repo = "owner/.github" },
		"trailing dot name":      func(m *ReviewMarker) { m.Repo = "owner/repo." },
		"dot in owner":           func(m *ReviewMarker) { m.Repo = "own.er/repo" },
		"leading hyphen owner":   func(m *ReviewMarker) { m.Repo = "-owner/repo" },
		"trailing hyphen owner":  func(m *ReviewMarker) { m.Repo = "owner-/repo" },
		"owner of 40 characters": func(m *ReviewMarker) { m.Repo = strings.Repeat("o", 40) + "/repo" },
		"name of 101 characters": func(m *ReviewMarker) { m.Repo = "owner/" + strings.Repeat("a", 101) },
		"backslash":              func(m *ReviewMarker) { m.Repo = `owner\repo` },
		"NUL in name":            func(m *ReviewMarker) { m.Repo = "owner/re\x00po" },
		"space in repository":    func(m *ReviewMarker) { m.Repo = "owner/re po" },
		"separator in name":      func(m *ReviewMarker) { m.Repo = "owner/re#po" },
		"marker end in name":     func(m *ReviewMarker) { m.Repo = "owner/re-->po" },
		"newline in name":        func(m *ReviewMarker) { m.Repo = "owner/re\npo" },
		"non-ASCII name":         func(m *ReviewMarker) { m.Repo = "owner/répo" },
		"zero PR":                func(m *ReviewMarker) { m.PR = 0 },
		"PR above the store":     func(m *ReviewMarker) { m.PR = store.MaxReviewPR + 1 },
		"negative PR":            func(m *ReviewMarker) { m.PR = -1 },
		"short SHA":              func(m *ReviewMarker) { m.HeadSHA = legacySHA(0)[:12] },
		"non-hex SHA":            func(m *ReviewMarker) { m.HeadSHA = strings.Repeat("g", 40) },
		"padded SHA":             func(m *ReviewMarker) { m.HeadSHA = " " + legacySHA(0) },
		"zero round":             func(m *ReviewMarker) { m.Round = 0 },
		"round above the budget": func(m *ReviewMarker) { m.Round = store.MaxReviewRounds + 1 },
		"unknown kind":           func(m *ReviewMarker) { m.Kind = "comment" },
		"empty kind":             func(m *ReviewMarker) { m.Kind = "" },
		"kind with separator":    func(m *ReviewMarker) { m.Kind = "review:r9" },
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

// TestReviewMarkerRepositoryRulesMatchStoreAndGitHub keeps the marker's
// repository check equal to the intersection of what the store can own and
// what a GitHub pull request URL accepts.
func TestReviewMarkerRepositoryRulesMatchStoreAndGitHub(t *testing.T) {
	for _, repo := range []string{
		"owner/repo", "o/r", "my-org/my_repo.v2", "a/b", "o_o/r", "owner/repo-", "owner/-repo", "owner/r..o",
		strings.Repeat("o", 39) + "/" + strings.Repeat("a", 100),
		strings.Repeat("o", 40) + "/r", "o/" + strings.Repeat("a", 101),
		"./r", "../r", "o/.", "o/..", "o/.r", "o/r.", "-o/r", "o-/r", "o.o/r", "/r", "o/", "o", "o/r/x", "O/R", "o/r r",
		"o/r-->", "o/ré", " o/r", "o\\r", "o/r\n",
	} {
		owner, name, _ := strings.Cut(repo, "/")
		_, storeErr := store.RepoDir("state", owner, name)
		_, _, urlErr := github.ParsePRURL("https://github.com/" + repo + "/pull/1")
		// The store lower-cases and trims; the marker lower-cases like it but
		// never trims, so padded input is refused.
		want := storeErr == nil && urlErr == nil && strings.TrimSpace(repo) == repo
		_, err := ReviewMarker{Repo: repo, PR: 1, HeadSHA: legacySHA(0), Round: 1, Kind: ReviewMarkerReview}.Key()
		if got := err == nil; got != want {
			t.Errorf("repository %q: marker accepts %v, store and GitHub accept %v (%v)", repo, got, want, err)
		}
	}
}

func TestReviewMarkerAcceptsLongestValidIdentity(t *testing.T) {
	owner, name := strings.Repeat("o", 39), strings.Repeat("a", 100)
	m := ReviewMarker{
		Repo: owner + "/" + name, PR: store.MaxReviewPR, HeadSHA: legacySHA(5),
		Round: store.MaxReviewRounds, Kind: ReviewMarkerEscalation,
	}
	key, err := m.Key()
	if err != nil {
		t.Fatalf("Key refused the longest valid identity: %v", err)
	}
	if want := markerKeyOf("escalation", owner+"/"+name, store.MaxReviewPR, legacySHA(5), store.MaxReviewRounds); key != want {
		t.Fatalf("Key = %q, want %q", key, want)
	}
	if len(key) > store.MaxReviewKeyBytes {
		t.Fatalf("key has %d bytes, store allows %d", len(key), store.MaxReviewKeyBytes)
	}

	// A name with consecutive hyphens, which would end an HTML comment if it
	// were written into the marker, is a valid repository and stays hidden in
	// the hash.
	hyphens := ReviewMarker{Repo: "owner/a--b--", PR: 1, HeadSHA: legacySHA(0), Round: 1, Kind: ReviewMarkerReview}
	body, err := MarkReviewBody(markerVisible, hyphens)
	if err != nil {
		t.Fatalf("MarkReviewBody for a repository with hyphens: %v", err)
	}
	if strings.Count(body, "--") != 2 || strings.Count(body, "-->") != 1 || strings.Contains(body, "a--b") {
		t.Fatalf("marked body %q leaks the repository name", body)
	}
}

func TestReviewMarkerKeyFitsStoreEffect(t *testing.T) {
	// The store accepts the key of the longest valid identity as an effect key.
	owner, name := strings.Repeat("o", 39), strings.Repeat("a", 100)
	m := ReviewMarker{
		Repo: owner + "/" + name, PR: store.MaxReviewPR, HeadSHA: legacySHA(5),
		Round: store.MaxReviewRounds, Kind: ReviewMarkerEscalation,
	}
	key, err := m.Key()
	if err != nil {
		t.Fatalf("Key: %v", err)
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
		Repository: l.Repository(), Issue: 5, PR: store.MaxReviewPR, Branch: "issue-5", HeadSHA: legacySHA(5),
		Round: store.MaxReviewRounds, MaxRounds: store.MaxReviewRounds, Phase: store.ReviewPhaseVerdict,
		Verdict: &store.ReviewVerdict{Verdict: store.ReviewVerdictApprove, Summary: "ok"},
		Effects: []store.ReviewEffect{{
			Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectPending,
			Round: store.MaxReviewRounds, HeadSHA: legacySHA(5),
		}},
	}); err != nil {
		t.Fatalf("store refused the marker key: %v", err)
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
		"mixed-case marker":  "<!-- Dumb-Factory:Review-Effect df:v1:review:abc -->",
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
			"<!-- dumb-factory:review-effect "+strings.TrimSuffix(markerKeyFor("review"), "9")+" -->")),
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

// TestFindReviewMarkerRoundsDoNotCollide covers the rounds that share a
// decimal prefix: a lookup for round 1 must neither see nor be disturbed by a
// marker of round 10, and likewise 2 and 20, in both directions.
func TestFindReviewMarkerRoundsDoNotCollide(t *testing.T) {
	for _, pair := range [][2]int{{1, 10}, {1, 19}, {2, 20}, {10, 1}, {20, 2}, {19, 1}} {
		short, long := pair[0], pair[1]
		wantM, wantBody := markerBodyAt(t, ReviewMarkerReview, short)
		_, otherBody := markerBodyAt(t, ReviewMarkerReview, long)

		t.Run(fmt.Sprintf("r%d absent beside r%d", short, long), func(t *testing.T) {
			h := markerHistory(markerComment(1, otherBody))
			id, err := FindReviewMarker(h, markerTrusted, wantM, wantBody)
			if !errors.Is(err, ErrReviewMarkerAbsent) || id != "" {
				t.Fatalf("FindReviewMarker = %q, %v; want ErrReviewMarkerAbsent", id, err)
			}
		})
		t.Run(fmt.Sprintf("r%d present beside r%d", short, long), func(t *testing.T) {
			h := markerHistory(markerComment(1, otherBody), markerComment(2, wantBody))
			id, err := FindReviewMarker(h, markerTrusted, wantM, wantBody)
			if err != nil || id != "IC_2" {
				t.Fatalf("FindReviewMarker = %q, %v; want IC_2", id, err)
			}
		})
	}
}

func TestFindReviewMarkerRoundsOfEveryNumberStayApart(t *testing.T) {
	var comments []github.PRComment
	bodies := map[int]string{}
	for round := 1; round <= store.MaxReviewRounds; round++ {
		_, body := markerBodyAt(t, ReviewMarkerReview, round)
		bodies[round] = body
		comments = append(comments, markerComment(round, body))
	}
	h := markerHistory(comments...)
	for round := 1; round <= store.MaxReviewRounds; round++ {
		m, _ := markerBodyAt(t, ReviewMarkerReview, round)
		id, err := FindReviewMarker(h, markerTrusted, m, bodies[round])
		if want := fmt.Sprintf("IC_%d", round); err != nil || id != want {
			t.Fatalf("round %d: FindReviewMarker = %q, %v; want %s", round, id, err, want)
		}
	}
}

func TestFindReviewMarkerAbsenceIsOnlyTheCurrentSnapshot(t *testing.T) {
	// Absence is a statement about the history that was read, not about the
	// write: the same body reads as absent before it appears and as found
	// after, so an absent result must never be taken as proof of "not sent".
	m, body := markerBodyAt(t, ReviewMarkerReview, 2)
	if _, err := FindReviewMarker(markerHistory(), markerTrusted, m, body); !errors.Is(err, ErrReviewMarkerAbsent) {
		t.Fatalf("empty snapshot = %v, want absent", err)
	}
	if id, err := FindReviewMarker(markerHistory(markerComment(1, body)), markerTrusted, m, body); err != nil || id != "IC_1" {
		t.Fatalf("later snapshot = %q, %v; want IC_1", id, err)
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
		"key in mixed case":     {markerComment(1, "<!-- dumb-factory:review-effect DF:V1:"+strings.ToUpper(strings.TrimPrefix(markerKeyFor("review"), "df:v1:"))+" -->\n")},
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
