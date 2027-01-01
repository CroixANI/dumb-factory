package main

import (
	"bytes"
	"os"
	"os/exec"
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
	_, section, found := strings.Cut(strings.ReplaceAll(string(data), "\r\n", "\n"), "\njobs:\n")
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
	setting := "          " + name + ": '1'\n"
	jobs := workflowJobs(t)
	_, shared, _ := strings.Cut(jobs["test-delivery"], "        env: &test-env\n")
	shared, _, _ = strings.Cut(shared, "        run: ")
	if !strings.Contains(shared, setting) {
		t.Errorf("the test-env anchor lost %q", setting)
	}
	steps := 0
	for job, body := range jobs {
		for _, step := range strings.Split(body, "\n      - ") {
			sharded := strings.Contains(step, "go run ./scripts/testshard -record ")
			if !sharded && (!strings.Contains(step, "go test ") || !strings.Contains(step, "-short")) {
				continue
			}
			steps++
			if !strings.Contains(step, "        env: *test-env\n") && !strings.Contains(step, setting) {
				t.Errorf("CI job %s runs short tests without %s", job, name)
			}
		}
	}
	if steps == 0 {
		t.Error("CI workflow has no step with short tests")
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
