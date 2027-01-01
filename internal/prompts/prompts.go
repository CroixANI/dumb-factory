package prompts

import (
	"bytes"
	"embed"
	"encoding/json"
	"strings"
	"text/template"
)

//go:embed *.md.tmpl
var files embed.FS

var templates = template.Must(template.New("prompts").Option("missingkey=error").ParseFS(files, "*.md.tmpl"))

func render(name string, data any) string {
	var b strings.Builder
	if err := templates.ExecuteTemplate(&b, name+".md.tmpl", data); err != nil {
		panic(err)
	}
	return b.String()
}

type Issue struct {
	Skill, Title, Body, Milestone string
	Number                        int
	Checks                        []Check
}

type Check struct {
	Name string
	Run  []string
}

func (c Check) Command() string {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(c.Run); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func (i Issue) Render() string { return render("implementation", i) }

type Review struct {
	Issue
	PR, Branch       string
	Round, MaxRounds int
}

func (r Review) Render() string { return render("review", r) }

type ReviewRound struct {
	Round               int
	Head, Fix, Findings string
	Approved            bool
	CIRun               int64
}

func (r ReviewRound) Excerpt() ReviewRound {
	if len(r.Findings) > 2048 {
		r.Findings = strings.ToValidUTF8(r.Findings[:2048], "") + "…"
	}
	return r
}

func WithReviewHistory(prompt string, history []ReviewRound, budget int) string {
	if len(history) == 0 || budget <= 0 {
		return prompt
	}
	var rounds []ReviewRound
	var prefix string
	for i := len(history) - 1; i >= 0; i-- {
		rounds = append(rounds, history[i].Excerpt())
		block := render("review-history", rounds)
		if len(block) > budget {
			break
		}
		prefix = block
	}
	return prefix + prompt
}

type Comment struct{ Location, Severity, Text string }

type ReviewFix struct {
	Workflow, Branch, PR, Summary string
	Round, MaxRounds              int
	Comments                      []Comment
}

func (r ReviewFix) Render() string { return render("review-fix", r) }

type Conflict struct {
	Workflow, Subject, Branch, PR, Head, Base string
	Attempt, MaxAttempts                      int
}

func (c Conflict) Render() string { return render("conflict", c) }

type CheckboxResolution struct {
	Path  string
	Lines []int
}

func ConflictCheckboxes(hints []CheckboxResolution) string {
	return render("conflict-checkboxes", hints)
}

type CIRepair struct {
	Workflow, PR, Branch, Head, Evidence string
	Attempt, MaxAttempts                 int
	RunID                                int64
}

func (c CIRepair) Render() string { return render("ci-repair", c) }

type CheckRepair struct {
	Workflow, Branch, Head, Failure, Output string
	Check                                   Check
	Attempt, MaxAttempts                    int
	OmittedBytes                            int64
}

func (c CheckRepair) Render() string { return render("check-repair", c) }

type ConflictCheckRepair struct {
	Conflict, Replaced, Head, Base, Failure, Output string
	Check                                           Check
	Attempt, MaxAttempts                            int
	OmittedBytes                                    int64
}

func (c ConflictCheckRepair) Render() string { return render("conflict-check-repair", c) }

type Archive struct {
	Skill, Title, Branch, Date, Description string
	Number                                  int
	Changes                                 []string
}

func (a Archive) Render() string { return render("archive", a) }

type FeatureArchive struct {
	Skill, Branch, Date string
	Number              int
	Changes             []string
}

func (a FeatureArchive) Render() string { return render("feature-archive", a) }

type ACPReview struct {
	Repo, Branch, Base, MergeBase, Head string
	PR, Issue, Round, MaxRounds         int
	Changed, Documents, Criteria        string
	Instructions, ListCommand           string
}

func (a ACPReview) Render() string { return render("acp-review", a) }

func ACPCoder(server, attempt, prompt string) string {
	return render("acp-coder", struct{ Server, Attempt, Prompt string }{server, attempt, prompt})
}

func HostCommit(branch, prompt string, hostChecks bool) string {
	return render("host-commit", struct {
		Branch, Prompt string
		HostChecks     bool
	}{branch, prompt, hostChecks})
}

func AGYStart(prompt string) string { return render("agy-start", prompt) }
func AGYEnd() string                { return render("agy-end", nil) }
func ResumeArchive(snapshot ImplementationRetry) string {
	return render("resume-archive", snapshot)
}
func ResumeImplementation() string { return render("resume-implementation", nil) }
func ResumeReview(head string) string {
	return ResumeReviewWithSnapshot(head, nil)
}
func ResumeReviewWithSnapshot(head string, snapshot *ImplementationRetry) string {
	return render("resume-review", struct {
		Head     string
		Snapshot *ImplementationRetry
	}{head, snapshot})
}
func ResumeCIRepair(snapshot ImplementationRetry) string { return render("resume-ci", snapshot) }
func ResumeConflict(head, base string) string {
	return render("resume-conflict", struct{ Head, Base string }{head, base})
}

func ACPInstructions(diff, show string) string {
	return render("acp-instructions", struct{ DiffCommand, ShowCommand string }{diff, show})
}
