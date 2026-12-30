package main

import (
	"os"
	"path/filepath"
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
	for name, checks := range map[string][]string{
		"test-delivery": {
			"        shard: [1, 2, 3, 4]\n",
			"&& '-race -count=1' || '-short -race' }}\n",
			"        run: go run ./scripts/testshard ${{ matrix.shard }}/${{ strategy.job-total }} $TEST_FLAGS\n",
		},
		"test-rest": {
			"        run: go vet ./...\n",
			"        run: go run ./scripts/testshard rest $TEST_FLAGS\n",
		},
		"test": {
			"    name: test\n",
			"    needs: [test-delivery, test-rest]\n",
			"    if: always()\n",
			"          DELIVERY: ${{ needs.test-delivery.result }}\n",
			"          REST: ${{ needs.test-rest.result }}\n",
			`          [[ "$DELIVERY" == success && "$REST" == success ]]` + "\n",
		},
	} {
		for _, check := range checks {
			if !strings.Contains(jobs[name], check) {
				t.Errorf("CI job %s lost %q", name, check)
			}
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
	for _, name := range []string{"test-delivery", "test-rest"} {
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
