package main

import (
	"bytes"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func workflowJobs(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return splitJobs(t, strings.ReplaceAll(string(data), "\r\n", "\n"))
}

func splitJobs(t *testing.T, workflow string) map[string]string {
	t.Helper()
	_, section, found := strings.Cut(workflow, "\njobs:\n")
	if !found {
		t.Fatal("CI workflow has no jobs block")
	}
	jobs := make(map[string]string)
	name := ""
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(line, ":") {
			name = strings.TrimSuffix(strings.TrimSpace(line), ":")
			continue
		}
		jobs[name] += line + "\n"
	}
	return jobs
}

func TestWorkflowRunsEveryShardAndRequiresAllJobs(t *testing.T) {
	jobs := workflowJobs(t)
	for name, job := range jobs {
		if strings.Contains(job, "GORACE") {
			t.Errorf("CI job %s changes the race detector options of every test binary", name)
		}
	}
	for name, checks := range map[string][]string{
		"test-delivery": {
			"&& '-race -count=1' || '-short -race' }}\n",
		},
		"test": {
			"    name: test\n",
			"    needs: [test-delivery, test-root, test-git, test-rest]\n",
			"    if: always()\n",
			"          DELIVERY: ${{ needs.test-delivery.result }}\n",
			"          ROOT: ${{ needs.test-root.result }}\n",
			"          GIT: ${{ needs.test-git.result }}\n",
			"          REST: ${{ needs.test-rest.result }}\n",
			`          [[ "$DELIVERY" == success && "$ROOT" == success && "$GIT" == success && "$REST" == success ]]` + "\n",
		},
	} {
		for _, check := range checks {
			if !strings.Contains(jobs[name], check) {
				t.Errorf("CI job %s lost %q", name, check)
			}
		}
	}
}

func checkPackageCoverage(t *testing.T, sharded []string) {
	t.Helper()
	var mapped, tested []string
	for name := range shardedPackages {
		mapped = append(mapped, name)
	}
	slices.Sort(mapped)
	slices.Sort(sharded)
	if !slices.Equal(mapped, sharded) {
		t.Errorf("testshard splits %q, the CI matrices run %q", mapped, sharded)
	}
	cmd := exec.Command("go", "list", "./...")
	cmd.Dir = filepath.Join("..", "..")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	listing, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list ./...: %v\n%s", err, &stderr)
	}
	s := suite{
		packages: shardedPackages,
		list:     func(...string) (string, error) { return string(listing), nil },
		run: func(args ...string) error {
			tested = append(tested, args[1:]...)
			return nil
		},
	}
	if err := runSuite(s, restPackages); err != nil {
		t.Fatal(err)
	}
	for _, name := range sharded {
		tested = append(tested, shardedPackages[name])
	}
	packages := strings.Fields(string(listing))
	slices.Sort(packages)
	slices.Sort(tested)
	if !slices.Equal(tested, packages) {
		t.Errorf("the CI jobs test %q, want every package once: %q", tested, packages)
	}
}

func TestWorkflowMeasuresEveryTestJob(t *testing.T) {
	jobs := workflowJobs(t)
	_, command, found := strings.Cut(jobs["test-budget"], "        run: go run ./scripts/testshard budget ")
	if !found {
		t.Fatal("CI job test-budget does not check the budget")
	}
	command, _, _ = strings.Cut(command, "\n")
	const options = `-enforce="$ENFORCE" -records "$RUNNER_TEMP/test-times" -results "$RESULTS" -attempts "$ATTEMPTS" -download "$DOWNLOAD" -summary "$GITHUB_STEP_SUMMARY" `
	suites, found := strings.CutPrefix(command, options)
	if !found {
		t.Errorf("budget command = %q, want the options %q", command, options)
	}
	expected, err := expectedJobs(strings.Fields(suites))
	if err != nil {
		t.Fatal(err)
	}
	var measured, sharded []string
	const run = `        run: go run ./scripts/testshard -record "$RUNNER_TEMP/test-time.json" `
	for name := range jobs {
		suite, found := strings.CutPrefix(name, "test-")
		if !found || name == "test-budget" {
			continue
		}
		label, arguments := part{suite: restPackages}.String(), "rest"
		if suite == restPackages {
			measured = append(measured, label)
			if output := "    outputs:\n      rest: ${{ github.run_attempt }}\n"; !strings.Contains(jobs[name], output) {
				t.Errorf("CI job %s lost %q", name, output)
			}
		} else {
			label = "test " + suite + " (${{ matrix.shard }}/${{ strategy.job-total }})"
			arguments = suite + " ${{ matrix.shard }}/${{ strategy.job-total }}"
			sharded = append(sharded, suite)
			_, list, _ := strings.Cut(jobs[name], "        shard: [")
			list, _, _ = strings.Cut(list, "]")
			shards := strings.Split(list, ", ")
			for i, shard := range shards {
				if shard != strconv.Itoa(i+1) {
					t.Errorf("CI job %s has shards %q", name, list)
				}
				selected := part{suite: suite, index: i + 1, total: len(shards)}
				measured = append(measured, selected.String())
				if output := "      " + selected.output() + ": ${{ matrix.shard == " + shard + " && github.run_attempt || '' }}\n"; !strings.Contains(jobs[name], output) {
					t.Errorf("CI job %s lost %q", name, output)
				}
			}
		}
		for _, check := range []string{"    name: " + label + "\n", "test-env\n", run + arguments + " $TEST_FLAGS\n", "upload-test-time\n"} {
			if !strings.Contains(jobs[name], check) {
				t.Errorf("CI job %s lost %q", name, check)
			}
		}
		if strings.Contains(jobs[name], "go vet") {
			t.Errorf("CI job %s runs go vet before its tests", name)
		}
	}
	wanted := labels(expected)
	slices.Sort(wanted)
	slices.Sort(measured)
	if !slices.Equal(wanted, measured) {
		t.Errorf("test-budget expects %q, the test jobs are %q", wanted, measured)
	}
	checkPackageCoverage(t, sharded)
	for _, step := range []string{
		"        if: always()\n" +
			"        continue-on-error: true\n" +
			"        uses: actions/upload-artifact@",
		"          name: test-time-${{ env.GO_CACHE_JOB }}\n" +
			"          path: ${{ runner.temp }}/test-time.json\n" +
			"          overwrite: true\n",
	} {
		if !strings.Contains(jobs["test-delivery"], step) {
			t.Errorf("CI job test-delivery lost %q", step)
		}
	}
}

const stepKeyIndent = "        "

type workflowStep struct {
	job       string
	shortMode bool
	lines     []string
}

func cutComment(line string, openQuote byte) (string, byte) {
	wordStart := openQuote == 0
	for i := 0; i < len(line); i++ {
		char := line[i]
		switch {
		case char == '\\' && openQuote != '\'':
			i++
		case openQuote != 0:
			if char == openQuote {
				openQuote = 0
			}
		case char == '"' || char == '\'':
			openQuote = char
		case char == '#' && wordStart:
			return line[:i], 0
		}
		wordStart = openQuote == 0 && (char == ' ' || char == '\t')
	}
	return line, openQuote
}

func activeLines(text string) []string {
	var lines []string
	insideRun, openQuote := false, byte(0)
	for _, line := range strings.Split(text, "\n") {
		if key, found := strings.CutPrefix(line, stepKeyIndent); found && !strings.HasPrefix(key, " ") {
			insideRun, openQuote = strings.HasPrefix(key, "run:"), 0
		}
		if !insideRun {
			openQuote = 0
		}
		line, openQuote = cutComment(line, openQuote)
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func workflowSteps(jobs map[string]string) []workflowStep {
	var steps []workflowStep
	for job, body := range jobs {
		header, _, _ := strings.Cut(body, "\n      - ")
		shortMode := strings.Contains(strings.Join(activeLines(header), "\n"), "-short")
		for i, text := range strings.Split(body, "\n      - ") {
			if i > 0 {
				text = stepKeyIndent + text
			}
			steps = append(steps, workflowStep{job: job, shortMode: shortMode, lines: activeLines(text)})
		}
	}
	return steps
}

func (s workflowStep) block(key string) (string, []string) {
	for i, line := range s.lines {
		value, found := strings.CutPrefix(line, stepKeyIndent+key+":")
		if !found {
			continue
		}
		end := i + 1
		for end < len(s.lines) && strings.HasPrefix(s.lines[end], stepKeyIndent+" ") {
			end++
		}
		return strings.TrimSpace(value), s.lines[i+1 : end]
	}
	return "", nil
}

func resolvedBlock(steps []workflowStep, step workflowStep, key string) []string {
	value, lines := step.block(key)
	alias, found := strings.CutPrefix(value, "*")
	if !found {
		return append([]string{value}, lines...)
	}
	alias, _, _ = strings.Cut(alias, " ")
	for _, other := range steps {
		if value, lines := other.block(key); value == "&"+alias || strings.HasPrefix(value, "&"+alias+" ") {
			return append([]string{value}, lines...)
		}
	}
	return nil
}

func runsShortTests(steps []workflowStep, step workflowStep) bool {
	run := strings.Join(append(resolvedBlock(steps, step, "run"), step.lines...), "\n")
	words := strings.Fields(strings.ReplaceAll(run, "\\\n", " "))
	flags := append(resolvedBlock(steps, step, "env"), words...)
	if strings.Contains(strings.Join(words, " ")+" ", "go test ") && (step.shortMode || strings.Contains(strings.Join(flags, " "), "-short")) {
		return true
	}
	for i, word := range words {
		if strings.HasSuffix(path.Clean(strings.Trim(word, `"'`)), "scripts/testshard") && (i+1 == len(words) || words[i+1] != "budget") {
			return true
		}
	}
	return false
}

func yamlScalar(text string) string {
	text = strings.TrimSpace(text)
	if text != "" && strings.ContainsAny(text[:1], `"'`) {
		if value, rest, closed := strings.Cut(text[1:], text[:1]); closed && rest == "" {
			return value
		}
	}
	return text
}

func setsProcessTests(env []string, name string) bool {
	for _, line := range env {
		entry, found := strings.CutPrefix(line, stepKeyIndent+"  ")
		if !found || strings.HasPrefix(entry, " ") {
			continue
		}
		if key, value, found := strings.Cut(entry, ": "); found && yamlScalar(key) == name && yamlScalar(value) == "1" {
			return true
		}
	}
	return false
}

func jobsWithoutProcessTests(jobs map[string]string, name string) (checked int, missing []string) {
	steps := workflowSteps(jobs)
	for _, step := range steps {
		if !runsShortTests(steps, step) {
			continue
		}
		checked++
		if !setsProcessTests(resolvedBlock(steps, step, "env"), name) {
			missing = append(missing, step.job)
		}
	}
	slices.Sort(missing)
	return checked, slices.Compact(missing)
}

func TestWorkflowRunsProcessTestsInEveryTestJob(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "internal", "delivery", "full_suite_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	_, name, found := strings.Cut(string(source), `const processTestsEnv = "`)
	name, _, closed := strings.Cut(name, `"`)
	if !found || !closed || name == "" {
		t.Fatal("internal/delivery does not name the switch of its process tests")
	}
	checked, missing := jobsWithoutProcessTests(workflowJobs(t), name)
	if len(missing) != 0 {
		t.Errorf("CI jobs %q run short tests without %s: '1'", missing, name)
	}
	if checked == 0 {
		t.Error("CI workflow has no step with short tests")
	}
}

func TestWorkflowCheckFindsJobsWithoutProcessTests(t *testing.T) {
	const setting = "          SWITCH: '1'"
	data, err := os.ReadFile(filepath.Join("testdata", "process-tests.yml"))
	if err != nil {
		t.Fatal(err)
	}
	workflow := "\n" + strings.ReplaceAll(string(data), "\r\n", "\n")
	if strings.Count(workflow, setting+"\n") != 1 {
		t.Fatalf("the fixture does not set %q once", setting)
	}
	for name, line := range map[string]string{
		"removed":                  "",
		"commented at line start":  "# " + setting,
		"commented in the block":   "          # SWITCH: '1'",
		"turned off":               "          SWITCH: '0'",
		"turned off with a note":   "          SWITCH: '0' # '1' runs the process tests",
		"empty":                    "          SWITCH: # '1'",
		"outside the env block":    "        SWITCH: '1'",
		"inside another env value": "          NOTE: |\n            SWITCH: '1'",
	} {
		t.Run("switch "+name, func(t *testing.T) {
			jobs := splitJobs(t, strings.Replace(workflow, setting, line, 1))
			if checked, missing := jobsWithoutProcessTests(jobs, "SWITCH"); checked != 2 || !slices.Equal(missing, []string{"sharded", "shared"}) {
				t.Errorf("checked %d steps, jobs without the switch = %q, want both test jobs", checked, missing)
			}
		})
	}
	for name, line := range map[string]string{
		"unchanged":                     setting,
		"with a comment":                setting + " # runs the process tests",
		"in double quotes":              `          SWITCH: "1"`,
		"in double quotes with comment": `          SWITCH: "1"  # '0' skips them`,
		"without quotes":                "          SWITCH: 1",
		"with a quoted key":             `          "SWITCH": '1'`,
	} {
		t.Run("switch "+name, func(t *testing.T) {
			jobs := splitJobs(t, strings.Replace(workflow, setting, line, 1))
			if checked, missing := jobsWithoutProcessTests(jobs, "SWITCH"); checked != 2 || len(missing) != 0 {
				t.Errorf("checked %d steps, jobs without the switch = %q, want none", checked, missing)
			}
		})
	}
	for name, run := range map[string]string{
		"without a record":                "go run ./scripts/testshard delivery 1/1 -short -race",
		"with a record":                   `go run ./scripts/testshard -record "$RUNNER_TEMP/test-time.json" delivery 1/1 -short -race`,
		"with a trailing slash":           "go run ./scripts/testshard/ delivery 1/1 -short -race",
		"with a quoted path":              `go run "./scripts/testshard/" delivery 1/1 -short -race`,
		"on several lines":                "|\n          go run ./scripts/testshard \\\n            delivery 1/1 -short -race",
		"with go test":                    "go test -short -race ./internal/delivery",
		"with go test for every package":  "go  test -race -short ./...",
		"with go test in folded lines":    ">-\n          go test\n          -short -run 'ProcessGroup' ./internal/delivery",
		"with go test split by backslash": "|\n          go \\\n            test \\\n            -short ./internal/delivery",
		"through an anchor":               "*run-tests",
		"through an anchor with a note":   "*run-tests # same command",
	} {
		t.Run("extra job "+name, func(t *testing.T) {
			for env, want := range map[string][]string{
				"": {"extra"},
				"        env:\n          TEST_FLAGS: -short\n": {"extra"},
				"        env: *test-env\n":                     nil,
				"        env: *test-env # shared\n":            nil,
				"        env:\n" + setting + "\n":              nil,
			} {
				jobs := splitJobs(t, workflow)
				jobs["extra"] = "    steps:\n      - name: Test\n" + env + "        run: " + run + "\n"
				if checked, missing := jobsWithoutProcessTests(jobs, "SWITCH"); checked != 3 || !slices.Equal(missing, want) {
					t.Errorf("env %q: checked %d steps, jobs without the switch = %q, want %q", env, checked, missing, want)
				}
			}
		})
	}
	for name, tc := range map[string]struct {
		jobEnv, stepEnv string
		checked         int
		missing         []string
	}{
		"without short mode":               {checked: 2},
		"with short mode in a comment":     {jobEnv: "    # GOFLAGS: -short\n", checked: 2},
		"with short mode from the job":     {jobEnv: "    env:\n      GOFLAGS: -short\n", checked: 3, missing: []string{"extra"}},
		"next to a step with short mode":   {stepEnv: "      - run: echo -short\n", checked: 2},
		"with short mode from the step":    {stepEnv: "        env:\n          GOFLAGS: -short\n", checked: 3, missing: []string{"extra"}},
		"with short mode in a job note":    {jobEnv: "    env:\n      GOFLAGS: -race # not -short\n", checked: 2},
		"with short mode in a step note":   {stepEnv: "        env:\n          GOFLAGS: -race # not -short\n", checked: 2},
		"with short mode and the switch":   {jobEnv: "    env:\n      GOFLAGS: -short\n", stepEnv: "        env:\n" + setting + "\n", checked: 3},
		"with short mode and a shared env": {jobEnv: "    env:\n      GOFLAGS: -short\n", stepEnv: "        env: *test-env\n", checked: 3},
	} {
		t.Run("go test "+name, func(t *testing.T) {
			jobs := splitJobs(t, workflow)
			jobs["extra"] = tc.jobEnv + "    steps:\n      - run: go test -run 'ProcessGroup' ./internal/delivery\n" + tc.stepEnv
			if checked, missing := jobsWithoutProcessTests(jobs, "SWITCH"); checked != tc.checked || !slices.Equal(missing, tc.missing) {
				t.Errorf("checked %d steps, jobs without the switch = %q, want %d and %q", checked, missing, tc.checked, tc.missing)
			}
		})
	}
	for name, tc := range map[string]struct {
		run   string
		short bool
	}{
		"after the command":                   {run: "go test -run 'ProcessGroup' ./internal/delivery # Keep this job without -short"},
		"after the command in a block":        {run: "|\n          go test ./internal/delivery # Don't add -short\n          echo done"},
		"on its own line in a block":          {run: "|\n          # Don't add -short\n          go test ./internal/delivery"},
		"after a quote on several lines":      {run: "|\n          echo 'first\n          second'\n          go test ./internal/delivery # not -short"},
		"after short mode":                    {run: "go test -short ./internal/delivery # quick", short: true},
		"on the line before short mode":       {run: "|\n          echo start # note\n          go test -short ./internal/delivery", short: true},
		"as a single-quoted value":            {run: "|\n          go test -run 'A # B' -short ./internal/delivery", short: true},
		"as a double-quoted value":            {run: `go test -run "A \" # B" -short ./internal/delivery`, short: true},
		"as a quoted value on several lines":  {run: "|\n          go test -run 'A\n          B # C' -short ./internal/delivery", short: true},
		"as a quoted value that starts lines": {run: "|\n          go test -run 'A\n          # B' -short ./internal/delivery", short: true},
		"as a part of a word":                 {run: "go test -run A#B -short ./internal/delivery", short: true},
		"as an escaped value":                 {run: `go test -run \# -short ./internal/delivery`, short: true},
	} {
		t.Run("number sign "+name, func(t *testing.T) {
			jobs := splitJobs(t, workflow)
			jobs["extra"] = "    steps:\n      - name: Don't skip\n        run: " + tc.run + "\n"
			wantChecked, wantMissing := 2, []string(nil)
			if tc.short {
				wantChecked, wantMissing = 3, []string{"extra"}
			}
			if checked, missing := jobsWithoutProcessTests(jobs, "SWITCH"); checked != wantChecked || !slices.Equal(missing, wantMissing) {
				t.Errorf("checked %d steps, jobs without the switch = %q, want %d and %q", checked, missing, wantChecked, wantMissing)
			}
		})
	}
}

func TestWorkflowEnforcesTheBudgetOnlyInPullRequests(t *testing.T) {
	jobs := workflowJobs(t)
	for _, check := range []string{
		"    name: test-budget\n",
		"    needs: [test-delivery, test-root, test-git, test-rest]\n",
		"    if: always()\n" +
			"    continue-on-error: ${{ !(github.event_name == 'pull_request' && !inputs.full) }}\n" +
			"    runs-on: ubuntu-latest\n",
		"        id: download\n" +
			"        continue-on-error: true\n" +
			"        uses: actions/download-artifact@",
		"          pattern: test-time-*\n" +
			"          path: ${{ runner.temp }}/test-times\n",
		"          ENFORCE: ${{ github.event_name == 'pull_request' && !inputs.full }}\n",
		"          RESULTS: ${{ join(needs.*.result, ' ') }}\n",
		"          ATTEMPTS: ${{ toJSON(needs.*.outputs) }}\n",
		"          DOWNLOAD: ${{ steps.download.outcome }}\n",
	} {
		if !strings.Contains(jobs["test-budget"], check) {
			t.Errorf("CI job test-budget lost %q", check)
		}
	}
	for name, job := range jobs {
		if name != "test-budget" && strings.Contains(job, "needs.test-budget") {
			t.Errorf("CI job %s depends on test-budget", name)
		}
		if strings.Contains(job, "timeout") {
			t.Errorf("CI job %s limits the test time with a timeout", name)
		}
	}
}

func TestWorkflowRunsLintJobsInParallelAndRequiresAll(t *testing.T) {
	jobs := workflowJobs(t)
	buildTargets := "        run: &build-release-targets |\n" +
		"          targets=$(go run ./scripts/release targets)\n" +
		"          while read -r os arch; do\n" +
		`            CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build ./...` + "\n" +
		`          done <<< "$targets"` + "\n"
	for name, checks := range map[string][]string{
		"lint-source": {
			"          go-version: '1.27'\n",
			"          unformatted=$(gofmt -l .)\n",
			"        uses: golangci/golangci-lint-action@",
			"          version: v2.16.0\n",
		},
		"build-minimum-go": {
			"          go-version: '1.21.0'\n",
			"          GOTOOLCHAIN: local\n",
			buildTargets,
		},
		"build": {
			"          go-version: '1.27'\n",
			"        run: *build-release-targets\n",
		},
		"vet": {
			"          go-version: '1.27'\n",
			"        run: go vet ./...\n",
			"          CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go vet ./...\n",
			"          CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./...\n",
		},
		"lint": {
			"    name: lint\n",
			"    needs: [lint-source, build-minimum-go, build, vet]\n",
			"    if: always()\n",
			"          SOURCE: ${{ needs.lint-source.result }}\n",
			"          MINIMUM_GO: ${{ needs.build-minimum-go.result }}\n",
			"          BUILD: ${{ needs.build.result }}\n",
			"          VET: ${{ needs.vet.result }}\n",
			`          [[ "$SOURCE" == success && "$MINIMUM_GO" == success && "$BUILD" == success && "$VET" == success ]]` + "\n",
		},
	} {
		for _, check := range checks {
			if !strings.Contains(jobs[name], check) {
				t.Errorf("CI job %s lost %q", name, check)
			}
		}
	}
	for _, name := range []string{"lint-source", "build-minimum-go", "build", "vet"} {
		for _, line := range strings.Split(jobs[name], "\n") {
			if strings.HasPrefix(line, "    needs:") {
				t.Errorf("CI job %s waits for other jobs instead of running in parallel: %q", name, line)
			}
		}
	}
	if strings.Contains(jobs["lint"], "actions/checkout") {
		t.Error("CI job lint runs checks itself instead of requiring the parallel jobs")
	}
	for name, job := range jobs {
		for _, required := range []string{"lint", "test"} {
			if name != required && strings.Contains(job, "    name: "+required+"\n") {
				t.Errorf("CI job %s reuses the required check name %q", name, required)
			}
		}
	}
}

func TestWorkflowReusesResultsFromMainInPullRequests(t *testing.T) {
	jobs := workflowJobs(t)
	for name, prefix := range map[string]string{
		"test-delivery": "go-test-delivery-${{ matrix.shard }}",
		"test-root":     "go-test-root-${{ matrix.shard }}",
		"test-git":      "go-test-git-${{ matrix.shard }}",
		"test-rest":     "go-test-rest",
	} {
		job := jobs[name]
		if !strings.Contains(job, "      GO_CACHE_JOB: "+prefix+"\n") {
			t.Errorf("CI job %s lost its cache name %q", name, prefix)
		}
		if !strings.Contains(job, "          cache: false\n") {
			t.Errorf("CI job %s lets setup-go restore a cache in every run", name)
		}
		last := -1
		for _, step := range []string{"go-cache-prefix\n", "restore-go-cache\n", "set-content-times\n", "scripts/testshard", "save-go-cache\n"} {
			at := strings.Index(job, step)
			if at <= last {
				t.Errorf("CI job %s has %q at %d, want it after %d", name, step, at, last)
			}
			last = at
		}
	}
	for _, step := range []string{
		"      - &go-cache-prefix\n" +
			"        name: Name the Go cache after the workflow and Git versions\n" +
			"        id: go-cache\n" +
			"        env:\n" +
			"          WORKFLOW_DIGEST: ${{ hashFiles('.github/workflows/ci.yml') }}\n" +
			"        run: |\n" +
			"          git_version=$(git --version)\n" +
			`          echo "prefix=$GO_CACHE_JOB-$WORKFLOW_DIGEST-${git_version// /-}-" >> "$GITHUB_OUTPUT"` + "\n",
		"      - &restore-go-cache\n" +
			"        name: Restore the newest Go cache from main\n" +
			"        if: github.event_name == 'pull_request'\n",
		"          key: ${{ steps.go-cache.outputs.prefix }}${{ github.run_id }}\n" +
			"          restore-keys: ${{ steps.go-cache.outputs.prefix }}\n",
		"        run: go run ./scripts/contenttimes\n",
		"      - &save-go-cache\n" +
			"        name: Save the Go cache for pull requests\n" +
			"        if: github.event_name == 'push' && github.ref == 'refs/heads/main'\n" +
			"        uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n" +
			"        with:\n" +
			"          path: ~/.cache/go-build\n" +
			"          key: ${{ steps.go-cache.outputs.prefix }}${{ github.run_id }}\n",
	} {
		if !strings.Contains(jobs["test-delivery"], step) {
			t.Errorf("CI job test-delivery lost %q", step)
		}
	}
	for _, name := range []string{"test-delivery", "test-root", "test-git", "test-rest"} {
		for _, line := range strings.Split(jobs[name], "\n") {
			field := strings.TrimSpace(line)
			if strings.HasPrefix(field, "key: ") || strings.HasPrefix(field, "restore-keys: ") {
				if _, value, _ := strings.Cut(field, ": "); !strings.HasPrefix(value, "${{ steps.go-cache.outputs.prefix }}") {
					t.Errorf("CI job %s names a Go cache outside the shared prefix: %q", name, field)
				}
			}
		}
	}
}
