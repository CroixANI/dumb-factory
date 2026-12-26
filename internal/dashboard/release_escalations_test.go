package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"dumb-factory/internal/store"
)

const (
	escalatedTag      = "release/0.0.2"
	escalatedTitle    = "release/0.0.2 Factory Panel"
	heldSentence      = "automation stopped on the archive pull request"
	stalledSentence   = "milestone not completed after 5 attempts in a row"
	escalatedMarkup   = `<span class="chip is-escalated"><span aria-hidden="true">↑</span>escalated</span>`
	escalatedReasonOf = `<span class="release-reason">Escalated: `
)

func (c *contentsReports) openMilestone() store.MilestoneRecord {
	m := c.milestone(7, escalatedTitle, -18, 4)
	m.State, m.ClosedAt, m.OpenIssues = "open", nil, 1
	return m
}

func (c *contentsReports) escalations(at int, held bool, milestones ...store.MilestoneRecord) store.ReleaseObservation {
	o := c.observation(at, milestones...)
	o.Coverage.Escalations = completeCoverage(at)
	if held {
		o.Escalations = []store.ReleaseEscalation{{
			MilestoneNumber: 7, MilestoneTitle: escalatedTitle, Reason: store.EscalationArchiveHeld, At: *minutes(at),
		}}
	}
	return o
}

func (c *contentsReports) stall(at int) {
	c.t.Helper()
	c.write(func(w *store.Writer) {
		if !w.RecordMilestoneStall(7, escalatedTitle, *minutes(at)) {
			c.t.Error("milestone stall was not accepted")
		}
	})
}

func (c *contentsReports) restart() {
	c.t.Helper()
	if err := os.Remove(c.path); err != nil {
		c.t.Fatal(err)
	}
	c.live = NewServer(ServerOptions{Repository: c.repository, Slots: 1})
	c.static = NewStatic(c.path, StaticOptions{Repository: c.repository, Slots: 1, Warn: c.warn})
	c.session()
}

func (c *contentsReports) requireCount(stage string, count *int) {
	c.t.Helper()
	value, attribute, note, label, api := "0", "", uncollectedLabel, " "+uncollectedLabel, "null"
	if count != nil {
		value = strconv.Itoa(*count)
		attribute, note, label, api = ` data-count="`+value+`"`, "handed to a human", "", value
	}
	for mode, page := range c.pages() {
		where := stage + " " + mode
		requireAll(c.t, where+" tile", section(c.t, page, "releases"),
			`<div class="stat" data-release-count="escalated"`+attribute+`><span class="label">Escalated</span><span class="stat-value">`+value+`</span><span class="stat-sub">`+note+`</span></div>`)
		requireAll(c.t, where+" distribution", releaseDistributionCard(c.t, page),
			`<span data-outcome="escalated"`+attribute+`><span class="is-escalated" aria-hidden="true">↑</span>`+value+` escalated`+label+`</span>`)
	}
	var releases struct {
		Counts map[string]json.RawMessage `json:"counts"`
	}
	_, raw := decodeStatus(c.t, c.live)
	if err := json.Unmarshal(raw["releases"], &releases); err != nil {
		c.t.Fatal(err)
	}
	if got := string(releases.Counts["escalated"]); got != api {
		c.t.Errorf("%s: API escalated = %q, want %q", stage, got, api)
	}
}

func (c *contentsReports) requireEscalated(stage, reason string) {
	c.t.Helper()
	for mode, page := range c.pages() {
		where := stage + " " + mode
		row := versionRow(c.t, page, escalatedTag)
		requireAll(c.t, where, row, `data-state="escalated"`, escalatedMarkup, escalatedReasonOf+reason+`</span>`)
		if strings.Contains(row, "no escalation reason") {
			c.t.Errorf("%s: reason is reported missing: %s", where, row)
		}
	}
	st, _ := decodeStatus(c.t, c.live)
	for _, v := range st.Releases.Versions {
		if v.Tag == escalatedTag {
			if v.State != store.ReleaseStateEscalated || v.EscalationReason != reason {
				c.t.Errorf("%s: API version = %+v", stage, v)
			}
			return
		}
	}
	c.t.Errorf("%s: API has no %s in %+v", stage, escalatedTag, st.Releases.Versions)
}

func (c *contentsReports) requireDropped(stage, state string) {
	c.t.Helper()
	c.requireCount(stage, new(int))
	for mode, page := range c.pages() {
		releases := section(c.t, page, "releases")
		for _, bad := range []string{`data-state="escalated"`, escalatedMarkup, escalatedReasonOf} {
			if strings.Contains(releases, bad) {
				c.t.Errorf("%s %s: page keeps %q: %s", stage, mode, bad, releases)
			}
		}
	}
	got := ""
	st, _ := decodeStatus(c.t, c.live)
	for _, v := range st.Releases.Versions {
		if v.Tag == escalatedTag {
			got = v.State
			if v.EscalationReason != "" {
				c.t.Errorf("%s: API keeps reason %q", stage, v.EscalationReason)
			}
		}
	}
	if got != state {
		c.t.Errorf("%s: API state of %s = %q, want %q", stage, escalatedTag, got, state)
	}
}

func TestReleaseEscalationCountSeparatesUnreadFromZero(t *testing.T) {
	for name, tc := range map[string]struct {
		coverage store.SourceCoverage
		count    *int
	}{
		"never read":    {coverage: store.SourceCoverage{}},
		"read failed":   {coverage: failedCoverage(store.CoverageUnavailable, store.CoverageReasonError, 30)},
		"complete read": {coverage: completeCoverage(30), count: new(int)},
	} {
		t.Run(name, func(t *testing.T) {
			c := newContentsReports(t, contentsRepository)
			o := c.observation(30)
			o.Coverage.Escalations = tc.coverage
			c.session(o)
			c.requireCount(name, tc.count)
		})
	}
}

func TestReleaseEscalationShowsHeldArchivePullRequest(t *testing.T) {
	c := newContentsReports(t, contentsRepository)
	c.session(c.escalations(30, true, c.openMilestone()))
	one := 1
	c.requireCount("held", &one)
	c.requireEscalated("held", heldSentence)
}

func TestReleaseEscalationShowsStalledMilestoneWithoutPublication(t *testing.T) {
	for name, stallFirst := range map[string]bool{"stall after read": false, "stall before read": true} {
		t.Run(name, func(t *testing.T) {
			c := newContentsReports(t, contentsRepository)
			read := c.escalations(30, false, c.openMilestone())
			if stallFirst {
				c.stall(25)
				c.session(read)
			} else {
				c.session(read)
				c.stall(35)
			}
			one := 1
			c.requireCount(name, &one)
			c.requireEscalated(name, stalledSentence)
			for mode, page := range c.pages() {
				requireAll(t, name+" "+mode, versionRow(t, page, escalatedTag),
					`<strong class="mono">`+escalatedTag+`</strong>`,
					`<span class="release-fact" data-fact="pull-requests">2 PRs merged: <a href="`+c.link("pull/8")+`">#8</a>, <a href="`+c.link("pull/9")+`">#9</a></span>`,
					`<span class="release-fact" data-fact="milestone"><a href="`+c.link("milestone/7")+`" title="`+escalatedTitle+`">milestone 7</a></span>`,
					`<span class="cov">not published</span>`)
			}
		})
	}
}

func TestReleaseEscalationSurvivesFailedRead(t *testing.T) {
	for name, held := range map[string]bool{"held": true, "none": false} {
		t.Run(name, func(t *testing.T) {
			c := newContentsReports(t, contentsRepository)
			c.session(c.escalations(30, held, c.openMilestone()))
			failed := c.observation(40, c.openMilestone())
			failed.Coverage.Escalations = failedCoverage(store.CoverageUnavailable, store.CoverageReasonError, 40)
			c.session(failed)
			count := 0
			if held {
				count = 1
			}
			for _, stage := range []string{"failed read", "restart"} {
				if stage == "restart" {
					c.restart()
				}
				c.requireCount(stage, &count)
				if held {
					c.requireEscalated(stage, heldSentence)
				}
				st, _ := decodeStatus(t, c.live)
				if got := st.Releases.Coverage.Escalations; got.State != store.CoverageUnavailable {
					t.Errorf("%s: escalation coverage = %+v", stage, got)
				}
			}
		})
	}
}

func TestReleaseEscalationEnds(t *testing.T) {
	closed := func(c *contentsReports, stalled bool) {
		m := c.openMilestone()
		m.State, m.OpenIssues, m.ClosedAt = "closed", 0, minutes(39)
		c.session(c.escalations(40, !stalled, m))
	}
	published := func(c *contentsReports, stalled bool) {
		o := c.escalations(40, !stalled, c.openMilestone())
		release := publishedRelease(2, escalatedTag, 38)
		release.URL = c.link("releases/tag/" + escalatedTag)
		o.Releases = append(o.Releases, release)
		c.session(o)
	}
	for name, tc := range map[string]struct {
		stalled bool
		end     func(c *contentsReports, stalled bool)
		state   string
	}{
		"label removed": {end: func(c *contentsReports, _ bool) { c.session(c.escalations(40, false, c.openMilestone())) }},
		"held milestone closed": {
			end: closed,
		},
		"stalled milestone closed": {stalled: true, end: closed},
		"held published":           {end: published, state: store.ReleaseStatePublished},
		"stalled published":        {stalled: true, end: published, state: store.ReleaseStatePublished},
		"stall cleared": {stalled: true, end: func(c *contentsReports, _ bool) {
			c.write(func(w *store.Writer) {
				if !w.ClearMilestoneStall(7) {
					c.t.Error("cleared stall was not accepted")
				}
			})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newContentsReports(t, contentsRepository)
			c.session(c.escalations(30, !tc.stalled, c.openMilestone()))
			reason := heldSentence
			if tc.stalled {
				c.stall(35)
				reason = stalledSentence
			}
			c.requireEscalated("before", reason)
			tc.end(c, tc.stalled)
			c.requireDropped(name, tc.state)
			c.restart()
			c.requireDropped(name+" restart", tc.state)
		})
	}
}

func TestReleaseEscalationBeforeAnyReleaseObservation(t *testing.T) {
	c := newContentsReports(t, contentsRepository)
	c.stall(5)
	for _, stage := range []string{"stall", "restart"} {
		if stage == "restart" {
			c.restart()
		}
		c.requireEscalated(stage, stalledSentence)
		st, raw := decodeStatus(t, c.live)
		if st.Releases.State != ReleaseDataUnavailable || st.Releases.Counts != nil {
			t.Errorf("%s: releases = %s", stage, raw["releases"])
		}
		for mode, page := range c.pages() {
			where := stage + " " + mode
			releases := section(t, page, "releases")
			requireAll(t, where, releases, `data-state="unavailable"`, `<strong>⚠ Release data unavailable</strong>`)
			card := releaseDistributionCard(t, page)
			requireAll(t, where, card, "Release data unavailable. Counts stay unknown rather than zero.")
			requireAll(t, where, releases, `attempts <span class="unknown">unknown</span>`,
				`publication <span class="unknown">unknown</span>`, `release page <span class="unknown">unknown</span>`)
			for _, bad := range []string{"0 attempts", "not published", "no release page", `id="release-tiles"`, "data-release-count", "data-total", "data-count", "data-outcome"} {
				if strings.Contains(releases+card, bad) {
					t.Errorf("%s: unread releases show %q: %s%s", where, bad, card, releases)
				}
			}
		}
	}
}

func TestReleaseEscalationStartsFromReleasesFileWithoutEscalations(t *testing.T) {
	for _, name := range []string{"releases-without-milestones.json", "releases-without-escalations.json"} {
		t.Run(name, func(t *testing.T) {
			c := newContentsReports(t, contentsRepository)
			old, err := os.ReadFile(filepath.Join("testdata", name))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(c.st.ReleasesPath(), old, 0o600); err != nil {
				t.Fatal(err)
			}
			c.session()
			c.requireCount("old file", nil)
			c.stall(55)
			c.restart()
			c.requireEscalated("stall after restart", stalledSentence)
			c.requireCount("stall after restart", nil)
		})
	}
}
