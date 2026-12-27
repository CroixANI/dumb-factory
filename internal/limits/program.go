package limits

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"time"

	"dumb-factory/internal/hostcmd"
)

const (
	maxProgramOutput    = 1 << 20
	exitGrace           = 2 * time.Second
	removalAttempts     = 20
	removalRetryPause   = 50 * time.Millisecond
	workingDirectoryTag = "dumb-factory-limits-"
)

var errNoLimits = errors.New("the program reported no limits")

type Program struct {
	Binary string
	stderr io.Writer
}

func (p Program) converse(ctx context.Context, talk func(io.Writer, io.Reader) Reason, args ...string) Reason {
	dir, err := os.MkdirTemp("", workingDirectoryTag)
	if err != nil {
		return ReasonError
	}
	defer removeDirectory(dir)
	var reason Reason
	err = hostcmd.Converse(ctx, hostcmd.Options{Dir: dir, WaitDelay: exitGrace, ConverseStderr: p.stderr}, func(in io.Writer, out io.Reader) error {
		bounded := &io.LimitedReader{R: out, N: maxProgramOutput + 1}
		reason = talk(in, bounded)
		if reason == "" {
			return nil
		}
		if bounded.N <= 0 {
			reason = ReasonMalformed
		}
		return errNoLimits
	}, p.Binary, args...)
	switch {
	case reason != "":
		return reason
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return ReasonNotInstalled
	case err != nil:
		return ReasonError
	}
	return ""
}

func (p Program) output(ctx context.Context, args ...string) ([]byte, Reason) {
	var output []byte
	reason := p.converse(ctx, func(in io.Writer, out io.Reader) Reason {
		if input, ok := in.(io.Closer); !ok || input.Close() != nil {
			return ReasonError
		}
		var err error
		output, err = io.ReadAll(out)
		switch {
		case len(output) > maxProgramOutput:
			return ReasonMalformed
		case err != nil || ctx.Err() != nil:
			return ReasonError
		}
		return ""
	}, args...)
	if reason != "" {
		return nil, reason
	}
	return output, ""
}

func removeDirectory(dir string) {
	for attempt := 1; os.RemoveAll(dir) != nil && attempt < removalAttempts; attempt++ {
		time.Sleep(removalRetryPause)
	}
}
