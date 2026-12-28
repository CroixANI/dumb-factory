package git

import (
	"bufio"
	"context"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"dumb-factory/internal/hostcmd"
)

const (
	maxTaskResolutionFiles = 8
	maxTaskResolutionLines = 64
	maxTaskBlobBytes       = 128 << 10
)

type TaskResolution struct {
	Path  string
	Lines []int
}

type taskConflictStages struct {
	mode  string
	blobs [3]string
}

var taskChangeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func (s *ConflictMerge) PlanTaskResolutions(ctx context.Context) ([]TaskResolution, error) {
	if err := s.manager.lock(ctx); err != nil {
		return nil, err
	}
	defer s.manager.mu.Unlock()
	if err := s.verifyState(ctx); err != nil {
		return nil, err
	}
	stages := taskStages(s.files, s.index)
	if stages == nil {
		return nil, nil
	}
	plans := make([]TaskResolution, 0, len(stages))
	remaining := maxTaskResolutionLines
	for _, path := range s.files {
		blobs, err := readTaskBlobs(ctx, s.dir, stages[path].blobs)
		if err != nil {
			return nil, ctx.Err()
		}
		lines := taskCompletionLines(blobs[0], blobs[1], blobs[2])
		if len(lines) == 0 || len(lines) > remaining {
			return nil, nil
		}
		remaining -= len(lines)
		plans = append(plans, TaskResolution{Path: path, Lines: lines})
	}
	return plans, ctx.Err()
}

func taskStages(paths []string, index string) map[string]taskConflictStages {
	if len(paths) == 0 || len(paths) > maxTaskResolutionFiles {
		return nil
	}
	stages := make(map[string]taskConflictStages, len(paths))
	for _, path := range paths {
		relative, active := strings.CutPrefix(path, changesDir)
		name, file, _ := strings.Cut(relative, "/")
		if !active || !taskChangeName.MatchString(name) || strings.EqualFold(name, "archive") || file != "tasks.md" {
			return nil
		}
		stages[path] = taskConflictStages{}
	}
	for index != "" {
		var entry string
		entry, index, _ = strings.Cut(index, "\x00")
		meta, path, _ := strings.Cut(entry, "\t")
		if !strings.HasPrefix(meta, "M ") {
			continue
		}
		file, ok := stages[path]
		fields := strings.Fields(meta)
		if !ok || len(fields) != 4 {
			return nil
		}
		mode, oid := fields[1], fields[2]
		stage, err := strconv.Atoi(fields[3])
		if err != nil || stage < 1 || stage > 3 || file.blobs[stage-1] != "" || !IsCommitID(oid) {
			return nil
		}
		if (mode != "100644" && mode != "100755") || (file.mode != "" && file.mode != mode) {
			return nil
		}
		file.mode, file.blobs[stage-1] = mode, oid
		stages[path] = file
	}
	for _, file := range stages {
		if slices.Contains(file.blobs[:], "") {
			return nil
		}
	}
	return stages
}

func readTaskBlobs(ctx context.Context, dir string, ids [3]string) ([3]string, error) {
	var blobs [3]string
	err := hostcmd.Converse(ctx, hostcmd.Options{Dir: dir}, func(in io.Writer, out io.Reader) error {
		r := bufio.NewReaderSize(out, 128)
		for i, oid := range ids {
			if _, err := io.WriteString(in, oid+"\n"); err != nil {
				return err
			}
			header, err := r.ReadSlice('\n')
			if err != nil {
				return err
			}
			length, ok := strings.CutPrefix(strings.TrimSuffix(string(header), "\n"), oid+" blob ")
			size, err := strconv.Atoi(length)
			if !ok || err != nil || size < 0 || size > maxTaskBlobBytes {
				return errors.New("unsupported checklist blob")
			}
			data := make([]byte, size+1)
			if _, err := io.ReadFull(r, data); err != nil {
				return err
			}
			if data[size] != '\n' {
				return errors.New("invalid checklist blob boundary")
			}
			blobs[i] = string(data[:size])
		}
		return nil
	}, "git", "--no-replace-objects", "--no-lazy-fetch", "cat-file", "--batch")
	return blobs, err
}

var (
	checklistProse = regexp.MustCompile(`^(#{1,6} |[\pL\pN])`)
	orderedList    = regexp.MustCompile(`^[0-9]{1,9}[.)]( |\r?$)`)
)

func taskCompletionLines(base, head, main string) []int {
	if base == head || base == main || !utf8.ValidString(base) {
		return nil
	}
	original := strings.Split(base, "\n")
	left, right := strings.Split(head, "\n"), strings.Split(main, "\n")
	if len(original) != len(left) || len(original) != len(right) {
		return nil
	}
	seen := make(map[string]bool)
	var lines []int
	for i, line := range original {
		if strings.ContainsAny(strings.TrimSuffix(line, "\r"), "\x00\t\r<>") {
			return nil
		}
		text, task := taskCheckboxText(line)
		if !task {
			if line != left[i] || line != right[i] || !plainChecklistLine(line) {
				return nil
			}
			continue
		}
		if seen[text] || !checkboxCompletion(line, left[i]) || !checkboxCompletion(line, right[i]) {
			return nil
		}
		seen[text] = true
		if line != left[i] || line != right[i] {
			lines = append(lines, i+1)
			if len(lines) > maxTaskResolutionLines {
				return nil
			}
		}
	}
	return lines
}

func plainChecklistLine(line string) bool {
	return strings.TrimSpace(line) == "" || (checklistProse.MatchString(line) && !orderedList.MatchString(line))
}

func taskCheckboxText(line string) (string, bool) {
	if len(line) < 7 || (!strings.HasPrefix(line, "- [") && !strings.HasPrefix(line, "* [")) ||
		!strings.ContainsRune(" xX", rune(line[3])) || line[4:6] != "] " {
		return "", false
	}
	text := strings.Join(strings.Fields(line[6:]), " ")
	return text, text != ""
}

func checkboxCompletion(base, side string) bool {
	return base == side || (len(side) == len(base) && side[:3] == base[:3] && side[4:] == base[4:] &&
		base[3] == ' ' && (side[3] == 'x' || side[3] == 'X'))
}
