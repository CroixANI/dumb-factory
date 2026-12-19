package delivery

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

// ReviewMarkerKind names the comment a marker identifies.
type ReviewMarkerKind string

// Marker kinds: the review comment of a round and the escalation that follows
// a technical failure of that round. Both are store.ReviewEffectComment
// effects; the kind keeps their keys apart.
const (
	ReviewMarkerReview     ReviewMarkerKind = "review"
	ReviewMarkerEscalation ReviewMarkerKind = "escalation"
)

// Classes of a marker lookup. They are distinct on purpose: only absence
// proves that the comment was never written, ambiguity proves nothing, and a
// refused context means the evidence was never examined.
var (
	// ErrReviewMarkerAbsent means no comment of the history carries the key
	// anywhere. It is the only result that permits a first write.
	ErrReviewMarkerAbsent = errors.New("review marker is absent")
	// ErrReviewMarkerAmbiguous means the key appears in comments that do not
	// form exactly one unedited, exact comment of the authenticated account:
	// a duplicate, an edit, a foreign or spoofed copy or an embedded marker.
	ErrReviewMarkerAmbiguous = errors.New("review marker is ambiguous")
	// ErrReviewMarkerContext means the marker, the body, the account or the
	// history does not describe one and the same repository, pull request and
	// verified read, so no comment was examined.
	ErrReviewMarkerContext = errors.New("review marker context is not usable")
)

const (
	// reviewMarkerNamespace starts every marker comment, and keyPrefix every
	// key. A visible text holding either (in any letter case) is refused, so
	// untrusted reviewer text can never forge or embed a marker.
	reviewMarkerNamespace = "dumb-factory:review-effect"
	reviewKeyPrefix       = "df:v1:"
)

// ReviewMarker is the identity of one review or escalation comment: the
// repository, the pull request, the full reviewed commit, the round and the
// effect kind. Two comments with equal markers are the same effect.
type ReviewMarker struct {
	// Repo is "owner/repo"; it is compared and keyed in lower case.
	Repo string
	PR   int
	// HeadSHA is the full reviewed commit (the one the review comment names),
	// which the pull request may have left since.
	HeadSHA string
	Round   int
	Kind    ReviewMarkerKind
}

func markerRefuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrReviewMarkerContext, fmt.Sprintf(format, args...))
}

// validMarkerRepo reports whether repo is a lower-case owner/repo of the
// characters GitHub allows in names, which are all inside the store alphabet.
func validMarkerRepo(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return false
	}
	for _, part := range []string{owner, name} {
		for i := 0; i < len(part); i++ {
			c := part[i]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
				return false
			}
		}
	}
	return true
}

// Key returns the stable effect key, for example
// "df:v1:review:owner/repo#116@<40 hex>:r2". It uses only the characters and
// stays within the length that store.ReviewEffect keys allow, so the same
// string is the effect key of the private record and the marker on GitHub.
// A marker whose key would not fit is refused rather than shortened.
func (m ReviewMarker) Key() (string, error) {
	repo, sha := strings.ToLower(m.Repo), strings.ToLower(m.HeadSHA)
	switch {
	case !validMarkerRepo(repo):
		return "", markerRefuse("repository is not owner/repo")
	case m.PR <= 0:
		return "", markerRefuse("pull request number is not positive")
	case !git.IsCommitID(sha):
		return "", markerRefuse("reviewed commit is not a full commit")
	case m.Round <= 0 || m.Round > store.MaxReviewRounds:
		return "", markerRefuse("round is outside 1..%d", store.MaxReviewRounds)
	case m.Kind != ReviewMarkerReview && m.Kind != ReviewMarkerEscalation:
		return "", markerRefuse("kind is unknown")
	}
	key := reviewKeyPrefix + string(m.Kind) + ":" + repo + "#" + strconv.Itoa(m.PR) + "@" + sha + ":r" + strconv.Itoa(m.Round)
	if len(key) > store.MaxReviewKeyBytes {
		return "", markerRefuse("key exceeds %d bytes", store.MaxReviewKeyBytes)
	}
	return key, nil
}

// reviewMarkerLine returns the marker comment for key: one HTML comment, invisible when
// GitHub renders the body.
func reviewMarkerLine(key string) string {
	return "<!-- " + reviewMarkerNamespace + " " + key + " -->"
}

// reviewMarkerSuffix is what follows the visible text of a marked body.
func reviewMarkerSuffix(key string) string { return "\n\n" + reviewMarkerLine(key) + "\n" }

// checkMarkerVisible refuses visible text that is empty, unfit for a comment
// or that could forge or embed a marker.
func checkMarkerVisible(visible, key string) error {
	lower := strings.ToLower(visible)
	switch {
	case strings.TrimSpace(visible) == "":
		return markerRefuse("visible text is empty")
	case strings.Contains(lower, reviewMarkerNamespace), strings.Contains(lower, reviewKeyPrefix), strings.Contains(lower, key):
		return markerRefuse("visible text holds a marker")
	}
	return nil
}

// MarkReviewBody returns the body to post for a comment: the visible text
// unchanged apart from its trailing line feeds (which become exactly one),
// a blank line and the marker as the last line. Nothing else changes, so
// formatReviewComment and the escalation templates keep their visible format. Visible text that is blank, too large, not
// UTF-8, holding control characters other than line feed and tab, or holding
// any marker or key text is refused with ErrReviewMarkerContext.
func MarkReviewBody(visible string, m ReviewMarker) (string, error) {
	key, err := m.Key()
	if err != nil {
		return "", err
	}
	visible = strings.TrimRight(visible, "\n")
	if err := checkMarkerVisible(visible, key); err != nil {
		return "", err
	}
	body := visible + reviewMarkerSuffix(key)
	if problem := legacyBodyProblem(body); problem != "" {
		return "", markerRefuse("body %s", problem)
	}
	return body, nil
}

// checkMarkedBody verifies that body is exactly what MarkReviewBody returns
// for the marker, so the lookup compares against a body the host could have
// written.
func checkMarkedBody(body, key string) error {
	visible, ok := strings.CutSuffix(body, reviewMarkerSuffix(key))
	if !ok || visible != strings.TrimRight(visible, "\n") {
		return markerRefuse("body is not a marked body")
	}
	if err := checkMarkerVisible(visible, key); err != nil {
		return err
	}
	if problem := legacyBodyProblem(body); problem != "" {
		return markerRefuse("body %s", problem)
	}
	return nil
}

// FindReviewMarker searches the verified history h for the comment the host
// wrote for m with exactly body (a result of MarkReviewBody), and returns its
// opaque comment ID. trusted is the authenticated account, login and type, and
// must be the viewer of h.
//
// The result is one of three kinds, never a guess:
//
//   - the ID, when exactly one comment carries the key and that comment is
//     authored by trusted (login and type), has exactly this body and was
//     never edited, the same test the ordinary CommentPR reconciliation uses;
//   - ErrReviewMarkerAbsent, when no comment of anyone holds the key (matched
//     case-insensitively, anywhere in the text);
//   - ErrReviewMarkerAmbiguous, when the key appears in anything else: a
//     second copy, an edited or differing body, another author or type, a
//     quoted or embedded marker. A caller must neither confirm nor rewrite
//     then.
//
// A repository, pull request number or URL that differs from m, a viewer that
// is not trusted, a head that is not a full commit, a comment without an ID,
// an invalid marker or a body that is not the marked form fail closed with
// ErrReviewMarkerContext before any comment is read. The head of h need not
// equal the reviewed commit of m: a pull request moves on after a fix.
//
// FindReviewMarker is pure. Its errors never repeat comment text or authors,
// and a nil error authorizes nothing but the confirmation of that one write;
// the caller still revalidates before it writes again.
func FindReviewMarker(h github.PRHistory, trusted github.PRActor, m ReviewMarker, body string) (string, error) {
	key, err := m.Key()
	if err != nil {
		return "", err
	}
	if err := checkMarkedBody(body, key); err != nil {
		return "", err
	}
	repo := strings.ToLower(m.Repo)
	urlRepo, urlNumber, urlErr := github.ParsePRURL(h.URL)
	switch {
	case trusted.Login == "" || trusted.Type == "":
		return "", markerRefuse("trusted account is not identified")
	case h.Viewer == "" || !strings.EqualFold(h.Viewer, trusted.Login):
		return "", markerRefuse("trusted account is not the authenticated viewer of the history")
	case !strings.EqualFold(h.Repo, repo) || h.Number != m.PR:
		return "", markerRefuse("history is for another pull request")
	case urlErr != nil || !strings.EqualFold(urlRepo, repo) || urlNumber != m.PR:
		return "", markerRefuse("history URL is for another pull request")
	case !git.IsCommitID(strings.ToLower(h.HeadSHA)):
		return "", markerRefuse("history head is not a full commit")
	}
	for _, c := range h.Comments {
		if c.ID == "" {
			return "", markerRefuse("a comment has no ID")
		}
	}

	id, exact, traces := "", 0, 0
	for _, c := range h.Comments {
		if !strings.Contains(strings.ToLower(c.Body), key) {
			continue
		}
		traces++
		if c.Author == trusted && !c.Edited && c.Body == body {
			id = c.ID
			exact++
		}
	}
	switch {
	case traces == 0:
		return "", fmt.Errorf("%w: no comment holds the key", ErrReviewMarkerAbsent)
	case exact == 1 && traces == 1:
		return id, nil
	}
	return "", fmt.Errorf("%w: %d comments hold the key, %d of them are exact unedited comments of the trusted account",
		ErrReviewMarkerAmbiguous, traces, exact)
}
