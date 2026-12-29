package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestCommandCategories(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    commandCategory
	}{
		{"cd x && go test ./...", commandTest},
		{"cd x && \\\n go test ./...", commandTest},
		{"GOFLAGS=-count=1 \\\n go test ./...", commandTest},
		{"timeout 60 \\\n go test ./...", commandTest},
		{"go vet ./... && \\\n go test ./...", commandTest},
		{"\\\n go test ./...", commandTest},
		{"go te\\\nst ./...", commandTest},
		{"go \"te\\\nst\" ./...", commandTest},
		{"go \\\r\n te\\\r\nst ./...", commandTest},
		{"go 'te\\\nst' ./...", commandOther},
		{"'' go test ./...", commandOther},
		{"T=$(mktemp -d) && go test ./...", commandTest},
		{"export GOCACHE=$(mktemp -d); go test ./...", commandTest},
		{"(cd x && go test ./...)", commandTest},
		{"(cd x); go test ./...", commandTest},
		{"T=`mktemp -d`; go test ./...", commandTest},
		{"cat >main.go <<'EOF'\npackage main\nEOF\ngo test ./...", commandTest},
		{"cat<<EOF # write source\npackage main\nEOF\ngo test ./...", commandTest},
		{"cat <<EOF; go test ./...\npackage main\nEOF", commandTest},
		{"cat <<\\\n E\\\nOF \\\n\npytest\nEOF\ngo vet ./...", commandCheck},
		{"cat <<'EOF'\ntext\\\nEOF\ngo vet ./...", commandCheck},
		{"time -p go test ./...", commandTest},
		{"timeout 30s go test ./...", commandTest},
		{"timeout --foreground -s TERM --kill-after 5s -- 30s go test ./...", commandTest},
		{"timeout --signal=TERM -k5s 30s go test ./...", commandTest},
		{"command -p go test ./...", commandTest},
		{"exec -a tests go test ./...", commandTest},
		{"nice -n 10 go test ./...", commandTest},
		{"nohup go test ./... &", commandTest},
		{"if go test ./...; then echo ok; fi", commandTest},
		{"if true; then go test ./...; fi", commandTest},
		{"if false; then echo skip; else go test ./...; fi", commandTest},
		{"for dir in x y; do go test ./...; done", commandTest},
		{"while go test ./...; do break; done", commandTest},
		{"! go test ./...", commandTest},
		{"{ go test ./...; }", commandTest},
		{"go -C dir test ./...", commandTest},
		{"go -C=dir test ./...", commandTest},
		{"make test", commandTest},
		{"make -C dir lint test-unit", commandTest},
		{"just test-integration", commandTest},
		{"task test:unit", commandTest},
		{"node --test", commandTest},
		{"pnpm exec vitest run", commandTest},
		{"npm exec -- vitest run", commandTest},
		{"yarn jest", commandTest},
		{"yarn run playwright test", commandTest},
		{"bun x vitest run", commandTest},
		{"bundle exec rspec", commandTest},
		{"bundle exec rubocop", commandCheck},
		{"bundle install", commandOther},
		{"bundle check rspec", commandOther},
		{"npm --prefix web test", commandTest},
		{"npm --prefix=web test", commandTest},
		{"npm -C web run-script --workspace frontend test:unit", commandTest},
		{"npm run -s test", commandTest},
		{"npm -w web test", commandTest},
		{"npm --prefix web run lint", commandCheck},
		{"npm --prefix web exec -- vitest", commandTest},
		{"npm --prefix test install", commandOther},
		{"npm --prefix -- test", commandOther},
		{"npm --prefix -w test install", commandOther},
		{"npm --unknown test install", commandOther},
		{"npm run --unknown lint build", commandOther},
		{"pnpm --filter web test", commandTest},
		{"pnpm -C web -F frontend test", commandTest},
		{"pnpm run --dir=web --silent test", commandTest},
		{"pnpm -r test", commandTest},
		{"pnpm -w test", commandTest},
		{"pnpm --filter web exec vitest", commandTest},
		{"pnpm --filter test build", commandOther},
		{"pnpm -w --filter lint build", commandOther},
		{"yarn --cwd web test", commandTest},
		{"yarn --cwd=web dlx vitest", commandTest},
		{"yarn run --silent lint", commandCheck},
		{"yarn --cwd lint install", commandOther},
		{"bun --cwd web test", commandTest},
		{"bun run --silent --filter=web test", commandTest},
		{"bun --cwd web x vitest", commandTest},
		{"bun -F lint build", commandOther},
		{`env A="one two" go test ./...`, commandTest},
		{"env A=/work/uv go test ./...", commandTest},
		{"/bin/bash -lc 'golangci-lint run && go test ./... | tee out'", commandTest},
		{`C:\tools\bash.exe -lc "uv run pytest -k smoke"`, commandTest},
		{"npx --yes vitest run", commandTest},
		{"npm run test:unit", commandTest},
		{"python3 -m unittest discover", commandTest},
		{"cargo test --workspace", commandTest},
		{"dotnet test", commandTest},
		{"./gradlew check test", commandTest},
		{"mvn verify", commandCheck},
		{"go vet ./...", commandCheck},
		{"go -C dir vet ./...", commandCheck},
		{"make lint", commandCheck},
		{"just check", commandCheck},
		{"task fmt", commandCheck},
		{"task vet", commandCheck},
		{"pnpm exec eslint .", commandCheck},
		{"npx -- eslint .", commandCheck},
		{"uv run ruff check .", commandCheck},
		{"cargo clippy", commandCheck},
		{"npm run lint", commandCheck},
		{"ruby -v; rubocop | tee out", commandCheck},
		{`echo "pytest; go test" && git status`, commandOther},
		{"echo '(go test ./...)' \"`go test ./...`\"", commandOther},
		{`echo \(go test ./...\)`, commandOther},
		{`bash -lc "echo \(go test ./...\)"`, commandOther},
		{"echo go test ./...", commandOther},
		{"grep 'go test ./...' log", commandOther},
		{"cat <<EOF\ngo test ./...\nEOF", commandOther},
		{"cat <<'EOF'\ngo test ./...\nEOF\ngit status", commandOther},
		{"cat <<-EOF\n\tgo test ./...\n\tEOF\ngit status", commandOther},
		{"cat <<-EOF\n\tEOF\ngo test ./...", commandTest},
		{"cat <<A <<B\nfirst\nA\ngo test ./...\nB", commandOther},
		{"cat <<\\EOF\ngo test ./...\nEOF\ngo vet ./...", commandCheck},
		{"cat <<< 'go test ./...'; git status", commandOther},
		{"cat <<< 'foo'; go test ./...", commandTest},
		{"command -v pytest", commandOther},
		{"make -f test.mk build", commandOther},
		{"make tests=true build", commandOther},
		{"just -f test.just build", commandOther},
		{"task -t test.yml build", commandOther},
		{"node script.js --test", commandOther},
		{`echo go\ test`, commandOther},
		{`echo foo 2>&1 npx eslint .`, commandOther},
		{`echo 'unfinished; pytest`, commandOther},
		{"git status", commandOther},
		{"playwright install", commandOther},
	} {
		if got := classifyCommand(tc.command, 0); got != tc.want {
			t.Errorf("classify %q = %v, want %v", tc.command, got, tc.want)
		}
	}
}

type timedStream struct {
	now time.Time
	lineSplitter
}

func newTimedStream(provider string) *timedStream {
	s := &timedStream{now: time.Unix(100, 0)}
	s.lineSplitter = lineSplitter{
		limit: 512,
		dec:   newStreamDecoder(&harnessInvocation{provider: provider}, nil, nil, func() time.Time { return s.now }),
	}
	return s
}

func (s *timedStream) event(at int, record string) {
	s.now = time.Unix(100+int64(at), 0)
	_, _ = s.Write([]byte(record + "\n"))
}

func (s *timedStream) check(t *testing.T, want *CommandTime) {
	t.Helper()
	s.flush()
	if got := s.dec.metrics().CommandTime; !equalPtr(got, want) {
		t.Errorf("command time = %+v, want %+v", got, want)
	}
}

func codexInvocation(event, id, fields string) string {
	return fmt.Sprintf(`{"type":%q,"item":{"id":%q,"type":"command_execution",%s}}`, event, id, fields)
}

func codexCommandStart(id, command string) string {
	return codexInvocation("item.started", id, fmt.Sprintf(`"command":%q,"status":"in_progress"`, command))
}

func codexCommandEnd(id string) string {
	return codexInvocation("item.completed", id, `"exit_code":1,"status":"failed"`)
}

func TestCodexCommandTimeOverlap(t *testing.T) {
	s := newTimedStream(ProviderCodex)
	s.event(0, codexCommandStart("1", "/bin/bash -lc 'cd /work && go test ./...'"))
	s.event(0, codexCommandStart("2", "uv run pytest"))
	s.event(15, codexCommandStart("4", "git status"))
	s.event(30, codexCommandStart("3", "golangci-lint run"))
	s.event(60, codexCommandEnd("2"))
	s.event(60, codexCommandEnd("1"))
	s.event(90, codexCommandEnd("3"))
	s.event(100, codexCommandEnd("4"))
	s.event(120, `{"type":"turn.completed","usage":{"input_tokens":10}}`)
	s.check(t, &CommandTime{TestsMS: 60_000, ChecksMS: 30_000, OtherMS: 10_000, TestCommands: 2})
}

const (
	claudeFirstTest = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"c1","name":"Bash","input":{"command":"go test ./..."}}]}}`
	claudeFirstEnd  = `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c1","is_error":true,"content":"failed"}]}}`
)

func TestClaudeCommandTimeBackgroundAndSubagents(t *testing.T) {
	s := newTimedStream(ProviderClaude)
	s.event(0, claudeFirstTest)
	s.event(1, `{"type":"system","subtype":"task_started","task_id":"t1","tool_use_id":"c1"}`)
	s.event(2, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c1","content":"Command running in background"}]}}`)
	s.event(3, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"agent","name":"Agent"}]}}`)
	s.event(3, `{"type":"assistant","parent_tool_use_id":"agent","message":{"content":[{"type":"tool_use","id":"c2","name":"Bash","input":{"command":"npx eslint ."}},{"type":"tool_use","id":"c3","name":"Bash","input":{"command":"git status"}}]}}`)
	s.event(4, `{"type":"user","parent_tool_use_id":"agent","message":{"content":[{"type":"tool_result","tool_use_id":"c2","is_error":true},{"type":"tool_result","tool_use_id":"c3"}]}}`)
	s.event(8, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"agent"}]}}`)
	s.event(20, `{"type":"system","subtype":"task_notification","task_id":"t1","tool_use_id":"c1","status":"completed"}`)
	s.check(t, &CommandTime{TestsMS: 2_000, ChecksMS: 1_000, TestCommands: 1})
}

func TestCommandTimePairsOnlyWithinOneStep(t *testing.T) {
	for _, tc := range []struct {
		provider, start, end string
	}{
		{ProviderClaude, claudeFirstTest, claudeFirstEnd},
		{ProviderCodex, codexCommandStart("1", "go test"), codexCommandEnd("1")},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			stopped := newTimedStream(tc.provider)
			stopped.event(0, tc.start)
			stopped.check(t, &CommandTime{Partial: true})

			orphan := newTimedStream(tc.provider)
			orphan.event(60, tc.end)
			orphan.check(t, &CommandTime{Partial: true})

			resumed := newTimedStream(tc.provider)
			resumed.event(60, tc.start)
			resumed.event(63, tc.end)
			resumed.check(t, &CommandTime{TestsMS: 3_000, TestCommands: 1})
		})
	}
}

func TestCommandTimeInvalidRecords(t *testing.T) {
	pad := func(record string) string {
		return strings.TrimSuffix(record, "}") + `,"padding":"` + strings.Repeat("x", 512) + `"}`
	}
	for _, tc := range []struct {
		name, provider, start, end string
	}{
		{"oversized start", ProviderCodex, codexCommandStart("1", strings.Repeat("x", 512)), codexCommandEnd("1")},
		{"oversized end", ProviderClaude, claudeFirstTest, strings.Replace(claudeFirstEnd, "failed", strings.Repeat("x", 512), 1)},
		{"both oversized in Codex", ProviderCodex, pad(codexCommandStart("1", "go test")), pad(codexCommandEnd("1"))},
		{"both oversized in Claude", ProviderClaude, pad(claudeFirstTest), pad(claudeFirstEnd)},
		{"untyped object in Claude stream", ProviderClaude, `{"type":"system","subtype":"init"}`, `{"status":"success"}`},
		{"malformed JSON", ProviderClaude, claudeFirstTest, strings.TrimSuffix(claudeFirstEnd, "}")},
		{"unreadable input", ProviderClaude, strings.Replace(claudeFirstTest, `"go test ./..."`, "false", 1), claudeFirstEnd},
		{"unreadable ID", ProviderCodex, codexCommandStart("1", "go test"), strings.Replace(codexCommandEnd("1"), `"1"`, "false", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTimedStream(tc.provider)
			s.event(0, tc.start)
			s.event(3, tc.end)
			s.check(t, &CommandTime{Partial: true})
		})
	}
}

func TestCommandTimeZeroAndUnknown(t *testing.T) {
	claude := newTimedStream(ProviderClaude)
	claude.event(0, `{"type":"system","subtype":"init"}`)
	claude.event(1, `{"type":"user","isReplay":true,"message":{"content":[{"type":"tool_result","tool_use_id":"old"}]}}`)
	claude.event(2, `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","id":"read"}]}}`)
	claude.event(3, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"read"}]}}`)
	claude.check(t, &CommandTime{})

	codex := newTimedStream(ProviderCodex)
	codex.event(0, `{"type":"turn.started"}`)
	codex.event(1, `{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"ok"}}`)
	codex.check(t, &CommandTime{})

	legacy := newTimedStream(ProviderClaude)
	legacy.event(0, `{"status":"success","summary":"ok"}`)
	legacy.check(t, nil)

	agy := newTimedStream(ProviderAntigravity)
	agy.event(0, `{"event":"tool_call","name":"run_command"}`)
	agy.check(t, nil)
}

func TestStoppedAgentKeepsPartialCommandTime(t *testing.T) {
	ctx, stopped := stopAfterProgress(context.Canceled)
	dir := t.TempDir()
	binary := writeFakeBinary(t, dir, "claude", "claude-stream-hang", claudeFirstTest+"\n")
	coder := &SubprocessCoder{
		Provider: ProviderClaude, Binary: binary, SuppressStderr: true,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), OnProgress: stopped,
		execution: harnessExecution{now: func() time.Time { return time.Unix(100, 0) }},
	}
	res, err := coder.Run(ctx, "p", dir)
	if !errors.Is(err, context.Canceled) || res == nil || !equalPtr(res.Metrics.CommandTime, &CommandTime{Partial: true}) {
		t.Fatalf("result = %+v, err = %v, want a canceled step with partial command time", res, err)
	}
}

func TestLegacyClaudeWithoutStreamHasUnknownCommandTime(t *testing.T) {
	dir := t.TempDir()
	output := "{\n\"status\":\"success\",\"prUrl\":null,\"summary\":\"ok\"\n}\n"
	binary := writeFakeBinary(t, dir, "claude", "claude-stream", output)
	coder := &SubprocessCoder{Provider: ProviderClaude, Binary: binary, SuppressStderr: true}
	res, err := coder.Run(context.Background(), "p", dir)
	if err != nil || res == nil || res.Metrics.CommandTime != nil {
		t.Fatalf("legacy result = %+v, error = %v, want unknown command time", res, err)
	}
}
