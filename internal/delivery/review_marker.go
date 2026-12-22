package delivery

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

type ReviewMarkerKind string

const (
	ReviewMarkerReview     ReviewMarkerKind = "review"
	ReviewMarkerEscalation ReviewMarkerKind = "escalation"
)

var (
	ErrReviewMarkerAbsent    = errors.New("review marker is absent")
	ErrReviewMarkerAmbiguous = errors.New("review marker is ambiguous")
	ErrReviewMarkerContext   = errors.New("review marker context is not usable")
)

const (
	reviewMarkerNamespace = "dumb-factory:review-effect"
	reviewKeyPrefix       = "df:v1:"
	reviewKeyDomain       = "dumb-factory review-effect key v1"
)

type ReviewMarker struct {
	Repo    string
	PR      int
	HeadSHA string
	Round   int
	Kind    ReviewMarkerKind
}

func markerRefuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrReviewMarkerContext, fmt.Sprintf(format, args...))
}

func validMarkerRepo(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || len(owner) > 39 || strings.HasPrefix(owner, "-") || strings.HasSuffix(owner, "-") ||
		name == "" || len(name) > 100 || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") {
		return false
	}
	for i := 0; i < len(owner); i++ {
		if c := owner[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	for i := 0; i < len(name); i++ {
		if c := name[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func (m ReviewMarker) Key() (string, error) {
	repo, sha := strings.ToLower(m.Repo), strings.ToLower(m.HeadSHA)
	switch {
	case !validMarkerRepo(repo):
		return "", markerRefuse("repository is not an owner/repo the store and GitHub accept")
	case m.PR < 1 || int64(m.PR) > store.MaxReviewPR:
		return "", markerRefuse("pull request number is outside 1..%d", int64(store.MaxReviewPR))
	case !git.IsCommitID(sha):
		return "", markerRefuse("reviewed commit is not a full commit")
	case m.Round < 1 || m.Round > store.MaxReviewRounds:
		return "", markerRefuse("round is outside 1..%d", store.MaxReviewRounds)
	case m.Kind != ReviewMarkerReview && m.Kind != ReviewMarkerEscalation:
		return "", markerRefuse("kind is unknown")
	}
	h := sha256.New()
	h.Write([]byte(reviewKeyDomain + "\n"))
	for _, field := range []string{string(m.Kind), repo, strconv.Itoa(m.PR), sha, strconv.Itoa(m.Round)} {
		h.Write([]byte(strconv.Itoa(len(field)) + ":" + field + "\n"))
	}
	return reviewKeyPrefix + string(m.Kind) + ":" + hex.EncodeToString(h.Sum(nil)), nil
}

func reviewMarkerLine(key string) string {
	return "<!-- " + reviewMarkerNamespace + " " + key + " -->"
}

func reviewMarkerSuffix(key string) string { return "\n\n" + reviewMarkerLine(key) + "\n" }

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
