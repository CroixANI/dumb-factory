package dashboard

import (
	"strings"
	"testing"

	"dumb-factory/internal/store"
)

func TestTaskPageShowsRequestedAgentSettings(t *testing.T) {
	r := reviewedRun()
	r.Steps[0].Settings = &store.AgentSettings{Model: "haiku", Effort: "low"}
	r.Steps[1].Settings = &store.AgentSettings{}
	r.Steps[2].Settings = &store.AgentSettings{Effort: "medium"}
	for mode, page := range reviewedPages(t, r) {
		timeline := taskBlock(t, taskPage(t, page, "cycle-7"), "timeline")
		implementation := between(t, timeline, `data-execution="run-7/implementation/1"`, "</li>")
		requireAll(t, mode+" implementation", implementation, `<p class="task-facts">claude / opus · requested model haiku, effort low · <time`)
		review := between(t, timeline, `data-execution="run-7/review/1"`, "</li>")
		requireAll(t, mode+" review", review, `claude / opus · requested model CLI default, effort CLI default · <time`)
		fix := between(t, timeline, `data-execution="run-7/fix/1"`, "</li>")
		requireAll(t, mode+" fix", fix, `claude / opus · requested model CLI default, effort medium · <time`)
		failed := between(t, timeline, `data-execution="run-7/review/2"`, "</li>")
		if strings.Contains(failed, "requested model") {
			t.Errorf("%s: a step without recorded settings shows them: %s", mode, failed)
		}
	}
}

func TestRunDetailsShowRequestedAgentSettings(t *testing.T) {
	r := reviewedRun()
	r.Steps[0].Settings = &store.AgentSettings{Model: "haiku", Effort: "low"}
	r.Steps[1].Settings = &store.AgentSettings{}
	for mode, page := range reviewedPages(t, r) {
		rows := strings.Split(page, `<tr class="step"`)
		var implementation, review string
		for _, row := range rows[1:] {
			switch {
			case strings.Contains(row, `data-execution="run-7/implementation/1"`):
				implementation = row
			case strings.Contains(row, `data-execution="run-7/review/1"`):
				review = row
			}
		}
		requireAll(t, mode+" implementation row", implementation, `<td>claude<div class="cov">opus</div><div class="cov">requested model haiku, effort low</div></td>`)
		requireAll(t, mode+" review row", review, `<td>claude<div class="cov">opus</div><div class="cov">requested model CLI default, effort CLI default</div></td>`)
	}
}
