package runner

import (
	"encoding/json"
	"sort"
	"time"
)

type CommandTime struct {
	TestsMS      int64 `json:"tests_ms"`
	ChecksMS     int64 `json:"checks_ms"`
	OtherMS      int64 `json:"other_ms"`
	TestCommands int   `json:"test_commands"`
	Partial      bool  `json:"partial"`
}

type commandCategory int

const (
	commandTest commandCategory = iota
	commandCheck
	commandOther
	commandCategories
)

type commandCall struct {
	start, end time.Time
	category   commandCategory
	ended      bool
	invalid    bool
}

type commandTracker struct {
	now     func() time.Time
	calls   map[string]commandCall
	partial bool
}

func newCommandTracker(now func() time.Time) *commandTracker {
	if now == nil {
		now = time.Now
	}
	return &commandTracker{now: now, calls: make(map[string]commandCall)}
}

func (t *commandTracker) arrival() time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.now()
}

func (t *commandTracker) markPartial() {
	if t != nil {
		t.partial = true
	}
}

func (t *commandTracker) start(id string, at time.Time, category commandCategory) {
	if _, exists := t.calls[id]; exists || id == "" {
		t.reject(id)
		return
	}
	t.calls[id] = commandCall{start: at, category: category}
}

func (t *commandTracker) reject(id string) {
	t.markPartial()
	if id != "" {
		t.calls[id] = commandCall{invalid: true}
	}
}

func (t *commandTracker) end(id string, at time.Time) {
	call, exists := t.calls[id]
	if !exists || call.invalid || call.ended || at.Before(call.start) {
		t.reject(id)
		return
	}
	call.end, call.ended = at, true
	t.calls[id] = call
}

type commandBoundary struct {
	at       time.Time
	category commandCategory
	delta    int
}

func (t *commandTracker) measured() *CommandTime {
	if t == nil {
		return nil
	}
	report := &CommandTime{Partial: t.partial}
	var bounds []commandBoundary
	for _, call := range t.calls {
		if call.invalid || call.category == commandCategories {
			continue
		}
		if !call.ended {
			report.Partial = true
			continue
		}
		if call.category == commandTest {
			report.TestCommands++
		}
		bounds = append(bounds, commandBoundary{call.start, call.category, 1}, commandBoundary{call.end, call.category, -1})
	}
	times := commandDurations(bounds)
	report.TestsMS = times[commandTest].Milliseconds()
	report.ChecksMS = times[commandCheck].Milliseconds()
	report.OtherMS = times[commandOther].Milliseconds()
	return report
}

func commandDurations(bounds []commandBoundary) [commandCategories]time.Duration {
	sort.Slice(bounds, func(i, j int) bool { return bounds[i].at.Before(bounds[j].at) })
	var active [commandCategories]int
	var totals [commandCategories]time.Duration
	var previous time.Time
	for _, b := range bounds {
		for category, n := range active {
			if n > 0 {
				totals[category] += b.at.Sub(previous)
				break
			}
		}
		active[b.category] += b.delta
		previous = b.at
	}
	return totals
}

func (t *commandTracker) claudeMessage(at time.Time, kind string, raw json.RawMessage) {
	if t == nil {
		return
	}
	var message struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &message) != nil || len(message.Content) == 0 {
		t.markPartial()
		return
	}
	if kind == "user" && message.Content[0] == '"' {
		return
	}
	var blocks []json.RawMessage
	if isJSONNull(message.Content) || json.Unmarshal(message.Content, &blocks) != nil {
		t.markPartial()
		return
	}
	for _, rawBlock := range blocks {
		t.claudeBlock(at, kind, rawBlock)
	}
}

func (t *commandTracker) claudeBlock(at time.Time, kind string, raw json.RawMessage) {
	var block struct {
		Type      string          `json:"type"`
		Name      string          `json:"name"`
		ID        json.RawMessage `json:"id"`
		ToolUseID json.RawMessage `json:"tool_use_id"`
		Input     json.RawMessage `json:"input"`
	}
	if json.Unmarshal(raw, &block) != nil || block.Type == "" {
		t.reject(firstJSONString(block.ID, block.ToolUseID))
		return
	}
	switch {
	case kind == "assistant" && block.Type == "tool_use":
		id := firstJSONString(block.ID)
		switch block.Name {
		case "Bash":
			var input struct {
				Command string `json:"command"`
			}
			if json.Unmarshal(block.Input, &input) != nil || input.Command == "" {
				t.reject(id)
				return
			}
			t.start(id, at, classifyCommand(input.Command, 0))
		case "":
			t.reject(id)
		default:
			if id != "" {
				t.start(id, at, commandCategories)
			}
		}
	case kind == "user" && block.Type == "tool_result":
		t.end(firstJSONString(block.ToolUseID), at)
	}
}

type CommandTimer struct {
	tracker *commandTracker
}

func NewCommandTimer() *CommandTimer {
	return &CommandTimer{tracker: newCommandTracker(nil)}
}

func (c *CommandTimer) Start(id, command string, at time.Time) {
	if command == "" {
		c.tracker.reject(id)
		return
	}
	c.tracker.start(id, at, classifyCommand(command, 0))
}

func (c *CommandTimer) End(id string, at time.Time) {
	c.tracker.end(id, at)
}

func (c *CommandTimer) MarkPartial() {
	c.tracker.markPartial()
}

func (c *CommandTimer) Measured() *CommandTime {
	return c.tracker.measured()
}

type codexItem struct {
	Type    string          `json:"type"`
	ID      json.RawMessage `json:"id"`
	Command json.RawMessage `json:"command"`
}

func (t *commandTracker) codexItem(at time.Time, event string, item *codexItem) {
	if t == nil {
		return
	}
	if item == nil || item.Type == "" {
		t.markPartial()
		return
	}
	if item.Type != "command_execution" {
		return
	}
	id := firstJSONString(item.ID)
	if event == "item.completed" {
		t.end(id, at)
		return
	}
	command := firstJSONString(item.Command)
	if command == "" {
		t.reject(id)
		return
	}
	t.start(id, at, classifyCommand(command, 0))
}
