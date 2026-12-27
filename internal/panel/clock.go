package panel

import (
	"time"

	"dumb-factory/internal/store"
)

const clockReferenceStep = 15 * time.Minute

type Time struct {
	ISO   string
	Text  string
	Short string
}

func NewTime(t time.Time) Time {
	if t.IsZero() {
		return Time{}
	}
	u := t.UTC()
	return Time{ISO: u.Format(time.RFC3339), Text: u.Format("2006-01-02 15:04:05 UTC"), Short: u.Format("Jan 2, 2006, 15:04 UTC")}
}

type Clock struct {
	ISO       string
	Text      string
	Full      string
	Reference string
}

func NewClock(t, reference time.Time) Clock {
	if t.IsZero() {
		return Clock{}
	}
	full := NewTime(t)
	v := Clock{ISO: full.ISO, Full: full.Text, Text: t.UTC().Format("2006-01-02 15:04 UTC"), Reference: NewTime(reference.Truncate(clockReferenceStep)).ISO}
	if !reference.IsZero() && t.UTC().Format(store.DayLayout) == reference.UTC().Format(store.DayLayout) {
		v.Text = t.UTC().Format("15:04 UTC")
	}
	return v
}
