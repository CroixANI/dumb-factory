package codex

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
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
	codexHomeEnv  = "CODEX_HOME"
	configDir     = ".codex"
	configFile    = "config.toml"
	systemDir     = "/etc/codex"
	managedFile   = "managed_config.toml"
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
	checkout, err := os.Stat(a.Dir)
	if err != nil {
		return fmt.Errorf("%w: %w", errIsolation, err)
	}
	for _, private := range []string{a.Root, a.Child} {
		resolved, err := filepath.EvalSymlinks(private)
		if err != nil {
			return fmt.Errorf("%w: %w", errIsolation, err)
		}
		for _, path := range []string{private, resolved} {
			inside, err := insideDir(checkout, path)
			if err != nil {
				return fmt.Errorf("%w: %w", errIsolation, err)
			}
			if inside {
				return fmt.Errorf("%w: private state inside the checkout", errIsolation)
			}
		}
	}
	return checkConfigSources(a.Dir)
}

func insideDir(dir os.FileInfo, path string) (bool, error) {
	for {
		info, err := os.Stat(path)
		if err != nil {
			return false, err
		}
		if os.SameFile(dir, info) {
			return true, nil
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false, nil
		}
		path = parent
	}
}

func checkConfigSources(checkout string) error {
	sources, err := configSources(checkout)
	if err != nil {
		return fmt.Errorf("%w: %w", errIsolation, err)
	}
	for _, source := range sources {
		data, err := os.ReadFile(source)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%w: %w", errIsolation, err)
		}
		if mayRegisterServers(string(data)) {
			return fmt.Errorf("%w: %s may register MCP servers", errIsolation, source)
		}
	}
	return nil
}

func configSources(checkout string) ([]string, error) {
	home := os.Getenv(codexHomeEnv)
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		home = filepath.Join(user, configDir)
	}
	sources := []string{filepath.Join(home, configFile)}
	if runtime.GOOS != "windows" {
		sources = append(sources, filepath.Join(systemDir, configFile), filepath.Join(systemDir, managedFile))
	}
	resolved, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return nil, err
	}
	for _, dir := range []string{checkout, resolved} {
		for ; ; dir = filepath.Dir(dir) {
			sources = append(sources, filepath.Join(dir, configDir, configFile))
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	return sources, nil
}

func mayRegisterServers(config string) bool {
	if strings.Contains(config, serversConfig) {
		return true
	}
	for i := 0; i+1 < len(config); i++ {
		if config[i] != '\\' {
			continue
		}
		if next := config[i+1]; next == 'u' || next == 'U' {
			return true
		}
		i++
	}
	return false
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
