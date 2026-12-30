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
