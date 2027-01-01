package dashboard

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func outsideArchiveRun() store.RunSummary {
	r := slotArchiveRun()
	r.Slot = 0
	return r
}

func outsideRepairRun() store.RunSummary {
	r := slotFixRun()
	r.Slot = 0
	return r
}

func TestWorkOutsideSlotsIsNotCountedAsBusy(t *testing.T) {
	coding := slotCodingRun()
	for name, c := range map[string]struct {
		runs    []store.RunSummary
		busy    string
		outside string
		label   string
	}{
		"nothing":               {nil, "0 / 2", "", ""},
		"a coding slot":         {[]store.RunSummary{coding}, "1 / 2", "", ""},
		"an archive":            {[]store.RunSummary{outsideArchiveRun()}, "0 / 2", "1", "Release archive"},
		"an archive and a slot": {[]store.RunSummary{coding, outsideArchiveRun()}, "1 / 2", "1", "Release archive"},
		"a pull request repair": {[]store.RunSummary{outsideRepairRun()}, "0 / 2", "1", "PR repair"},
	} {
		active := slotSection(t, 2, groupedSnapshot(slotAt(30), c.runs), "active")
		requireAll(t, name, active, `<strong class="slots-busy">`+c.busy+`</strong> <span class="cov">busy</span>`)
		if got, want := strings.Contains(active, "No active runs."), len(c.runs) == 0; got != want {
			t.Errorf("%s: No active runs = %t, want %t", name, got, want)
		}
		if got, want := strings.Contains(active, "outside"), c.outside != ""; got != want {
			t.Errorf("%s: work outside slots shown = %t, want %t: %s", name, got, want, active)
		}
		if c.outside == "" {
			continue
		}
		requireAll(t, name, active, `<span class="cov" data-outside="`+c.outside+`">+ `+c.outside+` outside slots</span>`)
		requireAll(t, name+" card", slotArticle(t, active, 0), `<span class="slot-outside-line"><span class="label slot-outside">`+c.label+` · outside slots</span><span class="chip is-running"><span aria-hidden="true">●</span>running</span></span><a class="mono row-task"`)
		if n := strings.Count(slotArticle(t, active, 0), `class="chip `); n != 1 {
			t.Errorf("%s: status chips = %d, want one", name, n)
		}
		if strings.Contains(active, ">Slot 0<") {
			t.Errorf("%s: the card claims a slot: %s", name, active)
		}
		if n := strings.Count(active, "<article"); n != 3 {
			t.Errorf("%s: cards = %d, want the outside work and both slots", name, n)
		}
	}
}

func TestStoppingBannerCountsWorkOutsideSlots(t *testing.T) {
	since := t0.Add(-time.Minute)
	for want, runs := range map[string][]store.RunSummary{
		`<span data-working="1">Release archive still working.`:            {outsideArchiveRun()},
		`<span data-working="2">Slot 1 and release archive still working.`: {slotCodingRun(), outsideArchiveRun()},
		`<span data-working="1">PR repair still working.`:                  {outsideRepairRun()},
	} {
		snap := groupedSnapshot(slotAt(30), runs)
		snap.Status, snap.DrainingSince = store.ProcessDraining, &since
		for mode, page := range slotPages(t, 2, snap) {
			requireAll(t, mode, factoryBanner(t, page), want)
		}
	}
}

func TestStatusKeepsReportingWorkOutsideSlots(t *testing.T) {
	server := NewServer(ServerOptions{Repository: "o/r", Slots: 2})
	server.Publish(groupedSnapshot(slotAt(30), []store.RunSummary{outsideArchiveRun()}))
	cards := liveStatus(t, server).SlotCards
	if len(cards) != 3 || cards[0].Slot != 0 || !cards[0].Busy || cards[0].Workflow != store.KindArchive {
		t.Errorf("slot cards = %+v", cards)
	}
}

func TestNoPRLineFollowsTheStage(t *testing.T) {
	preparing := slotCodingRun()
	preparing.Stage, preparing.ActiveStep = store.StagePreparingWorktree, nil
	preparing.StageTransitions = preparing.StageTransitions[:1]
	publishing := slotCodingRun()
	publishing.Stage, publishing.ActiveStep = store.StagePublishingPR, nil
	publishing.Steps = []store.Step{slotStep("implementation", 1, 0, 1, 10, "success")}
	publishing.StageTransitions = append(publishing.StageTransitions, slotMove(store.StagePublishingPR, "", 10))
	opened := slotCodingRun()
	opened.PRURL = slotPR
	published := publishing
	published.PRURL = slotPR
	repair := slotIssueConflictRun()
	repair.PRURL = ""
	archive := slotArchiveRun()
	archive.PRURL, archive.Stage, archive.DeliveryMilestones = "", store.StageArchiving, nil
	archive.StageTransitions = archive.StageTransitions[:2]
	for name, c := range map[string]struct {
		run  store.RunSummary
		want string
	}{
		"preparing":          {preparing, noPRLine},
		"coding":             {slotCodingRun(), noPRLine},
		"coding with PR":     {opened, ""},
		"publishing":         {publishing, publishingLine},
		"publishing with PR": {published, ""},
		"review fix":         {slotFixRun(), ""},
		"conflict repair":    {repair, ""},
		"archive":            {archive, ""},
	} {
		card := slotArticle(t, slotSection(t, 1, groupedSnapshot(slotAt(30), []store.RunSummary{c.run}), "active"), 1)
		for _, line := range []string{noPRLine, publishingLine} {
			if got := strings.Contains(card, line); got != (line == c.want) {
				t.Errorf("%s: %s shown = %t, want %t: %s", name, line, got, line == c.want, card)
			}
		}
	}
}

func TestCardsLeaveDetailsToTheTaskPage(t *testing.T) {
	run := slotFixRun()
	run.CurrentTurn = 3
	for mode, page := range slotPages(t, 1, groupedSnapshot(slotAt(30), []store.RunSummary{run, fullWaitingRun()})) {
		for _, id := range []string{"active", "waiting"} {
			section := dashboardSection(t, page, id)
			for _, moved := range []string{"<dl", "<dt", ">Workflow<", "Worker", "codex", "Started", "Waiting since", "work/issue-7", "/logs/", "Task page", "editing files", "turn 3", "slot-msg"} {
				if strings.Contains(section, moved) {
					t.Errorf("%s: %s cards still show %q", mode, id, moved)
				}
			}
		}
		requireAll(t, mode+" task page", taskPage(t, page, "cycle-7"),
			"issue workflow", "codex / gpt-5", `started <time datetime="2026-12-18T09:00:00Z"`, "<code>work/issue-7</code>", "/logs/fix.log",
			`<p class="slot-msg"><span class="label" data-repair>Review fix</span> <span class="cov">turn 3</span></p>`, `<a class="mono" href="`+slotPR+`" target="_blank" rel="noopener">`)
		requireAll(t, mode+" waiting task page", taskPage(t, page, "cycle-archive-w"),
			"archive workflow", `<dt>Waiting since</dt><dd><time datetime="2026-12-18T09:07:00Z">`)
	}
}

func TestWaitingCardsKeepTheirKeyWhenTheListChanges(t *testing.T) {
	waiting := func(id string, issue, merged int) store.RunSummary {
		r := fullWaitingRun()
		r.RunID, r.CycleID, r.IssueNumber = "run-"+id, "cycle-"+id, issue
		r.SlotTransitions = []store.SlotTransition{{Time: slotAt(0), Slot: 2}, {Time: slotAt(merged), Slot: 0}}
		return r
	}
	kept, earlier, older := waiting("kept", 20, 7), waiting("earlier", 21, 5), waiting("older", 10, 3)
	for name, runs := range map[string][]store.RunSummary{
		"alone":                   {kept},
		"beside an earlier wait":  {earlier, kept},
		"after an older one came": {older, earlier, kept},
	} {
		section := slotSection(t, 2, groupedSnapshot(slotAt(30), runs), "waiting")
		if n := strings.Count(section, "<article"); n != len(runs) {
			t.Fatalf("%s: waiting cards = %d, want %d", name, n, len(runs))
		}
		card := between(t, section, `data-key="waiting-card:cycle-kept">`, "</article>")
		_, link, _ := strings.Cut(card, "<a ")
		if !strings.Contains(strings.SplitN(link, ">", 2)[0], `data-task-link="row:waiting:cycle-kept"`) {
			t.Errorf("%s: the first link of the keyed card is not its task link: %s", name, card)
		}
		requireAll(t, name+" pull request link", card, `<span class="row-pr" data-key="waiting-pr-row:cycle-kept">`)
		keys := map[string]bool{}
		for _, m := range regexp.MustCompile(`data-key="([^"]+)"`).FindAllStringSubmatch(section, -1) {
			if keys[m[1]] {
				t.Errorf("%s: key %q is not unique", name, m[1])
			}
			keys[m[1]] = true
		}
	}
}

func TestOpenDurationsCountWholeSecondsLikeTheLiveCounter(t *testing.T) {
	for _, c := range []struct {
		ms   int64
		open bool
		want string
	}{
		{400, true, "0s"}, {500, true, "1s"}, {999, true, "1s"}, {1400, true, "1s"}, {400, false, "400ms"}, {999, false, "999ms"},
	} {
		if got := spacedDuration(openDuration(c.ms, c.open)); got != c.want {
			t.Errorf("duration %dms, open %t = %q, want %q", c.ms, c.open, got, c.want)
		}
	}
	snap := groupedSnapshot(slotAt(0).Add(400*time.Millisecond), []store.RunSummary{slotCodingRun()})
	for mode, page := range slotPages(t, 1, snap) {
		requireAll(t, mode+" slot", slotArticle(t, dashboardSection(t, page, "active"), 1), `>0s</span></span>`)
		for where, got := range map[string]string{"task page": taskPage(t, page, "cycle-7"), "history": dashboardSection(t, page, "tasks")} {
			if strings.Contains(got, "400ms") {
				t.Errorf("%s: the %s shows open time in milliseconds", mode, where)
			}
		}
		requireAll(t, mode+" task page", taskPage(t, page, "cycle-7"), `<span class="stat-value">0s <span class="cov">so far</span></span>`)
	}
}

func TestLiveCountersUseTheServerDurationFormat(t *testing.T) {
	script := pageAsset(t, "live.js")
	requireAll(t, "live.js", script,
		`cs[i].textContent="in "+spacedDuration(s);`,
		"es[j].textContent=spacedDuration(Math.round((now-since)/1000));",
		`[[Math.floor(s/3600),"h"],[Math.floor(s%3600/60),"m"],[s%60,"s"]].filter(function(part){return part[0]>0;})`,
		`.map(function(part){return part[0]+part[1];}).join(" ")||"0s"`)
	if n := strings.Count(script, "Math.floor("); n != 2 {
		t.Errorf("live.js splits durations %d times, want one shared function", n)
	}
	start := slotAt(0)
	for want, elapsed := range map[string]time.Duration{
		"0s": 400 * time.Millisecond, "43m 9s": 43*time.Minute + 9*time.Second, "1h 58m 35s": time.Hour + 58*time.Minute + 35*time.Second, "1h 5s": time.Hour + 5*time.Second,
	} {
		if got := elapsedText(start, start.Add(elapsed)); got != want {
			t.Errorf("elapsed %s = %q, want %q", elapsed, got, want)
		}
	}
}
