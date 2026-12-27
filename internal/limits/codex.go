package limits

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"dumb-factory/internal/store"
)

const (
	SourceCodex = "codex_rate_limits"

	codexSharedLimit    = "codex"
	codexMethodNotFound = -32601
	codexSignedOut      = "authentication required"

	maxResetUnixSeconds = 253402300799
	maxGroupLabel       = 64
)

var codexGroup = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

type codexRequest struct {
	Method string         `json:"method"`
	ID     int            `json:"id,omitempty"`
	Params map[string]any `json:"params"`
}

type codexMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  *codexError     `json:"error"`
}

type codexError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e codexError) reason() Reason {
	switch {
	case strings.Contains(strings.ToLower(e.Message), codexSignedOut):
		return ReasonNotSignedIn
	case e.Code == codexMethodNotFound:
		return ReasonUnsupported
	default:
		return ReasonError
	}
}

type codexLimits struct {
	Shared  *codexLimit           `json:"rateLimits"`
	Buckets map[string]codexLimit `json:"rateLimitsByLimitId"`
}

type codexLimit struct {
	ID        string       `json:"limitId"`
	Name      string       `json:"limitName"`
	Primary   *codexWindow `json:"primary"`
	Secondary *codexWindow `json:"secondary"`
}

type codexWindow struct {
	UsedPercent *float64 `json:"usedPercent"`
	Minutes     *int64   `json:"windowDurationMins"`
	ResetsAt    *int64   `json:"resetsAt"`
}

func readCodex(ctx context.Context, program Program) ([]store.ProviderLimits, Reason) {
	var limits codexLimits
	reason := program.converse(ctx, func(in io.Writer, out io.Reader) Reason {
		session := codexSession{requests: json.NewEncoder(in), answers: bufio.NewScanner(out)}
		session.answers.Buffer(nil, maxProgramOutput+1)
		client := map[string]any{"name": "dumb-factory", "title": "dumb-factory", "version": "0"}
		if reason := session.call(1, "initialize", map[string]any{"clientInfo": client}, &struct{}{}); reason != "" {
			return reason
		}
		if session.requests.Encode(codexRequest{Method: "initialized", Params: map[string]any{}}) != nil {
			return ReasonError
		}
		return session.call(2, "account/rateLimits/read", map[string]any{"excludeResetCreditDetails": true}, &limits)
	}, "app-server")
	if reason != "" {
		return nil, reason
	}
	return limits.entries()
}

type codexSession struct {
	requests *json.Encoder
	answers  *bufio.Scanner
}

func (s codexSession) call(id int, method string, params map[string]any, result any) Reason {
	if s.requests.Encode(codexRequest{Method: method, ID: id, Params: params}) != nil {
		return ReasonError
	}
	for s.answers.Scan() {
		if len(strings.TrimSpace(s.answers.Text())) == 0 {
			continue
		}
		var message codexMessage
		if json.Unmarshal(s.answers.Bytes(), &message) != nil {
			return ReasonMalformed
		}
		if message.Method != "" || string(message.ID) != strconv.Itoa(id) {
			continue
		}
		if message.Error != nil {
			return message.Error.reason()
		}
		if len(message.Result) == 0 || message.Result[0] != '{' || json.Unmarshal(message.Result, result) != nil {
			return ReasonMalformed
		}
		return ""
	}
	return ReasonError
}

func (l codexLimits) entries() ([]store.ProviderLimits, Reason) {
	buckets := l.Buckets
	if len(buckets) == 0 {
		if l.Shared == nil {
			return nil, ReasonMalformed
		}
		id := l.Shared.ID
		if id == "" {
			id = codexSharedLimit
		}
		buckets = map[string]codexLimit{id: *l.Shared}
	}
	var entries []store.ProviderLimits
	for id, bucket := range buckets {
		entry := store.ProviderLimits{Source: SourceCodex}
		if id != codexSharedLimit {
			entry.Group, entry.Label = strings.ToLower(id), displayName(bucket.Name)
			if !codexGroup.MatchString(entry.Group) {
				continue
			}
		}
		for _, reported := range []*codexWindow{bucket.Primary, bucket.Secondary} {
			window, known, valid := reported.window()
			if !valid || known && hasWindow(entry.Windows, window.Kind) {
				return nil, ReasonMalformed
			}
			if known {
				entry.Windows = append(entry.Windows, window)
			}
		}
		if len(entry.Windows) > 0 {
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		return nil, ReasonUnsupported
	}
	return entries, ""
}

func (w *codexWindow) window() (window store.LimitWindow, known, valid bool) {
	if w == nil || w.Minutes == nil {
		return window, false, true
	}
	switch *w.Minutes {
	case store.LimitWindow5hSeconds / 60:
		window.Kind, window.DurationSeconds = store.LimitWindow5h, store.LimitWindow5hSeconds
	case store.LimitWindowWeeklySeconds / 60:
		window.Kind, window.DurationSeconds = store.LimitWindowWeekly, store.LimitWindowWeeklySeconds
	default:
		return window, false, true
	}
	if w.UsedPercent == nil || *w.UsedPercent < 0 || *w.UsedPercent > 100 {
		return window, true, false
	}
	window.UsedPercent = w.UsedPercent
	if w.ResetsAt != nil && *w.ResetsAt != 0 {
		if *w.ResetsAt < 0 || *w.ResetsAt > maxResetUnixSeconds {
			return window, true, false
		}
		reset := time.Unix(*w.ResetsAt, 0).UTC()
		window.ResetsAt = &reset
	}
	return window, true, true
}

func hasWindow(windows []store.LimitWindow, kind string) bool {
	for _, w := range windows {
		if w.Kind == kind {
			return true
		}
	}
	return false
}

func displayName(name string) string {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > maxGroupLabel || strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return ""
	}
	return name
}
