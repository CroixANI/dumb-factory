package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"
	"time"
)

const budget = 120 * time.Second

//go:embed budget.md.tmpl
var summarySource string

var summaryTemplate = template.Must(template.New("budget").Parse(summarySource))

var annotationEscaper = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")

type record struct {
	Job      string  `json:"job"`
	Mode     string  `json:"mode"`
	Seconds  float64 `json:"seconds"`
	ExitCode int     `json:"exit_code"`
}

type jobTime struct {
	record
	Recorded bool
	Over     float64
}

type summary struct {
	Enforced bool
	Budget   float64
	Jobs     []jobTime
	Slowest  jobTime
	Problems []string
}

func (r record) write(path string) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0600)
}

func readRecord(path string) (record, error) {
	var r record
	data, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return r, err
	}
	if r.Job == "" || r.Seconds <= 0 {
		return r, errors.New("the job or the time is missing")
	}
	return r, nil
}

func readRecords(dir string) (records map[string]record, problems []string) {
	records = make(map[string]record)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		r, err := readRecord(path)
		if err != nil {
			problems = append(problems, fmt.Sprintf("the record %s is invalid: %v", filepath.Base(path), err))
			return nil
		}
		if _, found := records[r.Job]; found {
			problems = append(problems, r.Job+" has more than one record")
		}
		records[r.Job] = r
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		problems = append(problems, fmt.Sprintf("the records cannot be read: %v", err))
	}
	return records, problems
}

func expectedJobs(suites []string) ([]string, error) {
	var jobs []string
	for _, value := range suites {
		if value == restPackages {
			jobs = append(jobs, part{suite: restPackages}.String())
			continue
		}
		name, count, _ := strings.Cut(value, "/")
		total, err := strconv.Atoi(count)
		if shardedPackages[name] == "" || err != nil || total < 1 {
			return nil, fmt.Errorf("invalid test jobs %q: want <package>/<total> or rest", value)
		}
		for index := 1; index <= total; index++ {
			jobs = append(jobs, part{suite: name, index: index, total: total}.String())
		}
	}
	if len(jobs) == 0 {
		return nil, errors.New("no test jobs to check")
	}
	return jobs, nil
}

func summarize(jobs []string, records map[string]record, problems []string) summary {
	s := summary{Budget: budget.Seconds(), Problems: problems}
	expected := make(map[string]bool)
	for _, job := range jobs {
		expected[job] = true
		r, found := records[job]
		if !found {
			s.Jobs = append(s.Jobs, jobTime{record: record{Job: job}})
			s.Problems = append(s.Problems, job+" has no record: its test command did not finish")
			continue
		}
		measured := jobTime{record: r, Recorded: true, Over: max(0, r.Seconds-s.Budget)}
		s.Jobs = append(s.Jobs, measured)
		if measured.Seconds > s.Slowest.Seconds {
			s.Slowest = measured
		}
		if measured.Over > 0 {
			s.Problems = append(s.Problems, fmt.Sprintf("%s took %.2f s, %.2f s over the budget of %g s", job, r.Seconds, measured.Over, s.Budget))
		}
		if r.ExitCode != 0 {
			s.Problems = append(s.Problems, fmt.Sprintf("%s exited with code %d, so its time does not confirm the budget", job, r.ExitCode))
		}
	}
	for job := range records {
		if !expected[job] {
			s.Problems = append(s.Problems, job+" has a record but is not an expected job")
		}
	}
	return s
}

func (s summary) write(out io.Writer, path string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return errors.Join(summaryTemplate.Execute(io.MultiWriter(out, file), s), file.Close())
}

func checkBudget(args []string, out io.Writer) int {
	flags := flag.NewFlagSet("testshard budget", flag.ContinueOnError)
	enforce := flags.Bool("enforce", false, "fail when the budget is exceeded or not confirmed")
	dir := flags.String("records", "", "read the records from this `directory`")
	results := flags.String("results", "", "space-separated `results` of the test jobs")
	path := flags.String("summary", "", "append the Markdown summary to this `file`")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	jobs, err := expectedJobs(flags.Args())
	if err != nil {
		log.Print(err)
		return 2
	}
	records, problems := readRecords(*dir)
	for _, result := range strings.Fields(*results) {
		if result != "success" {
			problems = append(problems, "the test jobs did not all succeed: "+*results)
			break
		}
	}
	s := summarize(jobs, records, problems)
	s.Enforced = *enforce
	if err := s.write(out, *path); err != nil {
		log.Printf("write the summary: %v", err)
		return 1
	}
	if !s.Enforced {
		return 0
	}
	for _, problem := range s.Problems {
		if _, err := fmt.Fprintf(out, "::error title=Test budget::%s\n", annotationEscaper.Replace(problem)); err != nil {
			log.Print(err)
		}
	}
	if len(s.Problems) > 0 {
		return 1
	}
	return 0
}
