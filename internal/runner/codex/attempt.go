package codex

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"dumb-factory/internal/store"
)

const (
	configFlag    = "-c"
	serverPrefix  = "attempt_"
	serversConfig = "mcp_servers"
)

var (
	errIsolation = errors.New("cannot isolate the Codex App Server attempt")

	isolationConfig = []string{
		`notify=[]`,
		`web_search="disabled"`,
		`history.persistence="none"`,
		`features.apps=false`,
		`features.codex_hooks=false`,
		`features.multi_agent=false`,
		`features.plugins=false`,
	}
)

type Attempt struct {
	Executable string
	Dir        string
	Root       string
	Child      string
	Scope      store.AttemptScope
}

func startAttempt(ctx context.Context, a Attempt) (*server, *store.Attempt, error) {
	if err := checkIsolation(a); err != nil {
		return nil, nil, err
	}
	attempt, err := store.NewAttempt(a.Root, a.Scope)
	if err != nil {
		return nil, nil, fmt.Errorf("allocate Codex submission: %w", err)
	}
	config, err := attemptConfig(serverPrefix+attempt.ID(), a.Child, attempt.ServerArgs(a.Scope))
	if err == nil {
		var s *server
		if s, err = start(ctx, Launch{Executable: a.Executable, Dir: a.Dir, Config: config}); err == nil {
			return s, attempt, nil
		}
	}
	if cleanup := attempt.Cleanup(); cleanup != nil {
		err = errors.Join(err, fmt.Errorf("remove Codex submission: %w", cleanup))
	}
	return nil, nil, err
}

func checkIsolation(a Attempt) error {
	if !filepath.IsAbs(a.Dir) || !filepath.IsAbs(a.Root) || !filepath.IsAbs(a.Child) {
		return errIsolation
	}
	checkout, err := filepath.EvalSymlinks(a.Dir)
	if err != nil {
		return fmt.Errorf("%w: %w", errIsolation, err)
	}
	for _, private := range []string{a.Root, a.Child} {
		resolved, err := filepath.EvalSymlinks(private)
		if err != nil {
			return fmt.Errorf("%w: %w", errIsolation, err)
		}
		if within(checkout, resolved) || within(checkout, private) {
			return fmt.Errorf("%w: private state inside the checkout", errIsolation)
		}
	}
	return nil
}

func within(parent, path string) bool {
	rel, err := filepath.Rel(parent, path)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

func attemptConfig(name, command string, args []string) ([]string, error) {
	quoted := make([]string, 0, len(args))
	for _, arg := range append([]string{command}, args...) {
		value, err := tomlString(arg)
		if err != nil {
			return nil, err
		}
		quoted = append(quoted, value)
	}
	server := serversConfig + "={" + name + "={command=" + quoted[0] + ",args=[" + strings.Join(quoted[1:], ",") + "]}}"
	return append([]string{server}, isolationConfig...), nil
}

func tomlString(s string) (string, error) {
	if !utf8.ValidString(s) || strings.ContainsFunc(s, unicode.IsControl) {
		return "", fmt.Errorf("%w: unsupported characters in the MCP child launch", errIsolation)
	}
	return strconv.Quote(s), nil
}
