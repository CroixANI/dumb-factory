package main

import (
	"slices"
	"strings"
	"testing"
)

type workflowJob struct {
	name string
	body string
}

func workflowJobs(t *testing.T, workflow string) []workflowJob {
	t.Helper()
	_, section, found := strings.Cut(workflow, "\njobs:\n")
	if !found {
		t.Fatal("workflow has no jobs block")
	}
	var jobs []workflowJob
	for _, line := range strings.Split(section, "\n") {
		indented := strings.TrimPrefix(line, "  ")
		if indented != line && indented != "" && indented[0] != ' ' && indented[0] != '#' && strings.HasSuffix(indented, ":") {
			jobs = append(jobs, workflowJob{name: strings.TrimSuffix(indented, ":")})
			continue
		}
		if len(jobs) > 0 {
			jobs[len(jobs)-1].body += line + "\n"
		}
	}
	return jobs
}

func nightlyJob(t *testing.T, name string) string {
	t.Helper()
	for _, job := range workflowJobs(t, loadWorkflow(t, "nightly.yml")) {
		if job.name == name {
			return job.body
		}
	}
	t.Fatalf("nightly workflow has no job %q", name)
	return ""
}

func requireLines(t *testing.T, job, body string, lines []string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains(body, line) {
			t.Errorf("job %s lost %q", job, line)
		}
	}
}

func TestNightlyJobs(t *testing.T) {
	var names []string
	for _, job := range workflowJobs(t, loadWorkflow(t, "nightly.yml")) {
		names = append(names, job.name)
	}
	want := []string{"integration", "platform-suite", "report"}
	if !slices.Equal(names, want) {
		t.Errorf("nightly jobs = %q, want %q", names, want)
	}
}

func TestNightlyLinuxSuiteAndReportPreserved(t *testing.T) {
	requireLines(t, "integration", nightlyJob(t, "integration"), []string{
		"runs-on: ubuntu-latest",
		"failed_tests: ${{ steps.suite.outputs.failed_tests }}",
		"test_outcome: ${{ steps.suite.outcome }}",
		`if ! go test -race -count=1 ./... 2>&1 | tee "$log"; then`,
		`echo "failed_tests=${names:0:1024}" >> "$GITHUB_OUTPUT"`,
	})
	report := nightlyJob(t, "report")
	requireLines(t, "report", report, []string{
		"needs: integration\n",
		"if: failure() && github.event_name == 'schedule' && needs.integration.outputs.test_outcome == 'failure'\n",
		"FAILED_TESTS: ${{ needs.integration.outputs.failed_tests }}",
	})
	if strings.Contains(report, "platform-suite") {
		t.Error("report job depends on the macOS and Windows suite")
	}
}

func TestNightlyPlatformSuite(t *testing.T) {
	platform := nightlyJob(t, "platform-suite")
	requireLines(t, "platform-suite", platform, []string{
		"fail-fast: false",
		"os: [macos-latest, windows-latest]",
		"runs-on: ${{ matrix.os }}",
		"shell: bash",
		`if go test -count=1 ./... 2>&1 | tee "$log"; then`,
		`} >> "$GITHUB_STEP_SUMMARY"`,
	})
	for _, forbidden := range []string{"outputs:", "permissions:", "GITHUB_OUTPUT", "continue-on-error"} {
		if strings.Contains(platform, forbidden) {
			t.Errorf("platform-suite job contains %q", forbidden)
		}
	}
}

func TestNightlyActionsMatchCI(t *testing.T) {
	ci := loadWorkflow(t, "ci.yml")
	nightly := loadWorkflow(t, "nightly.yml")
	checkouts := 0
	for _, line := range strings.Split(nightly, "\n") {
		_, action, found := strings.Cut(line, "uses: ")
		if !found {
			continue
		}
		if !strings.Contains(ci, "uses: "+action+"\n") {
			t.Errorf("nightly action %q is not pinned like CI", action)
		}
		if strings.HasPrefix(action, "actions/checkout@") {
			checkouts++
		}
	}
	if checkouts != 2 {
		t.Errorf("nightly checkouts = %d, want 2", checkouts)
	}
	if got := strings.Count(nightly, "persist-credentials: false\n"); got != checkouts {
		t.Errorf("persist-credentials: false appears %d times, want %d", got, checkouts)
	}
}
