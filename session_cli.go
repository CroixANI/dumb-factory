package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/store"
)

const (
	sessionCommand        = "session"
	sessionRecordCommand  = "record"
	sessionUsage          = sessionCommand + " " + sessionRecordCommand + " --provider <claude|codex> [--category <name>]"
	claudeSessionVariable = "CLAUDE_CODE_SESSION_ID"
	codexSessionVariable  = "CODEX_THREAD_ID"
)

var errSessionFolder = errors.New("cannot inspect the working folder of the session")

type resolvedSession struct {
	root store.SessionLog
	read func() (store.SessionLogUsage, error)
}

type sessionProvider struct {
	variable, harness string
	home              func(func(string) string, func() (string, error)) (string, error)
	resolve           func(home, id string, checkFolder func(string) error) (resolvedSession, error)
}

var sessionProviders = map[string]sessionProvider{
	store.SessionProviderClaude: {claudeSessionVariable, "Claude Code", store.ClaudeHome, resolveClaudeSession},
	store.SessionProviderCodex:  {codexSessionVariable, "Codex", store.CodexHome, resolveCodexSession},
}

func resolveClaudeSession(home, id string, checkFolder func(string) error) (resolvedSession, error) {
	tree, err := store.ResolveClaudeSessionTree(home, id, checkFolder)
	if err != nil {
		return resolvedSession{}, err
	}
	return resolvedSession{root: tree.Root, read: func() (store.SessionLogUsage, error) {
		usage, err := store.ReadClaudeTreeUsage(tree)
		return usage.SessionLogUsage, err
	}}, nil
}

func resolveCodexSession(home, id string, checkFolder func(string) error) (resolvedSession, error) {
	tree, err := store.ResolveCodexSessionTree(home, id, checkFolder)
	if err != nil {
		return resolvedSession{}, err
	}
	return resolvedSession{root: tree.Root, read: func() (store.SessionLogUsage, error) {
		usage, err := store.ReadCodexTreeUsage(tree)
		return usage.SessionLogUsage, err
	}}, nil
}

type sessionEnv struct {
	getenv        func(string) string
	userHome      func() (string, error)
	stateRoot     func() (string, error)
	now           func() time.Time
	resolveFolder func(context.Context, string) (git.WorkFolder, error)
	stdout        io.Writer
	stderr        io.Writer
}

type sessionRecordCall struct {
	provider string
	category string
}

func runSessionCLI(args []string) int {
	var misplaced string
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "config", "debug", "once", "slots", "ui":
			misplaced = f.Name
		}
	})
	if misplaced != "" {
		_, _ = fmt.Fprintf(os.Stderr, "session cannot follow --%s; it accepts only --provider and --category after the command\n", misplaced)
		_, _ = fmt.Fprintln(os.Stderr, "Usage: dumb-factory "+sessionUsage)
		return exitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runSession(ctx, args, sessionEnv{
		getenv:        os.Getenv,
		userHome:      os.UserHomeDir,
		stateRoot:     store.StateRoot,
		now:           time.Now,
		resolveFolder: git.ResolveWorkFolder,
		stdout:        os.Stdout,
		stderr:        os.Stderr,
	})
}

func runSession(ctx context.Context, args []string, env sessionEnv) int {
	call, code, ok := parseSessionRecord(args, env.stderr)
	if !ok {
		return code
	}
	code, err := recordCurrentSession(ctx, call, env)
	if err != nil {
		_, _ = fmt.Fprintf(env.stderr, "dumb-factory session record: %v\n", err)
	}
	return code
}

func parseSessionRecord(args []string, stderr io.Writer) (sessionRecordCall, int, bool) {
	usage := func() { _, _ = fmt.Fprintln(stderr, "Usage: dumb-factory "+sessionUsage) }
	var call sessionRecordCall
	if len(args) == 0 || args[0] != sessionRecordCommand {
		if len(args) == 0 {
			_, _ = fmt.Fprintln(stderr, "session needs the record command")
		} else {
			_, _ = fmt.Fprintf(stderr, "unknown session command %+q\n", args[0])
		}
		usage()
		return call, exitUsage, false
	}
	flags := flag.NewFlagSet(sessionCommand+" "+sessionRecordCommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = usage
	flags.Func("provider", "harness of the current session: claude or codex", func(value string) error {
		if _, ok := sessionProviders[value]; !ok {
			return errors.New("unknown provider; use claude or codex")
		}
		call.provider = value
		return nil
	})
	flags.Func("category", "kind of work: "+strings.Join(store.SessionCategories(), ", "), func(value string) error {
		if !store.ValidSessionCategory(value) {
			return errors.New("unknown category; use one of " + strings.Join(store.SessionCategories(), ", "))
		}
		call.category = value
		return nil
	})
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return call, exitOK, false
		}
		return call, exitUsage, false
	}
	switch {
	case flags.NArg() > 0:
		_, _ = fmt.Fprintf(stderr, "unexpected argument %+q\n", flags.Arg(0))
	case call.provider == "":
		_, _ = fmt.Fprintln(stderr, "--provider is required")
	default:
		return call, exitOK, true
	}
	usage()
	return call, exitUsage, false
}

func recordCurrentSession(ctx context.Context, call sessionRecordCall, env sessionEnv) (int, error) {
	provider := sessionProviders[call.provider]
	id := env.getenv(provider.variable)
	if id == "" {
		return exitFailure, fmt.Errorf("%s is not set; run the command inside a %s session", provider.variable, provider.harness)
	}
	if !store.ValidSessionID(id) {
		return exitFailure, errors.New(provider.variable + " does not hold a valid session ID")
	}
	noUsage := fmt.Errorf("the %s logs of this session hold no readable usage; nothing was recorded", provider.harness)
	home, err := provider.home(env.getenv, env.userHome)
	if err != nil {
		return exitFailure, err
	}
	stateRoot, err := env.stateRoot()
	if err != nil {
		return exitFailure, fmt.Errorf("resolve state directory: %w", err)
	}
	dir, err := store.SessionsDir(stateRoot)
	if err != nil {
		return exitFailure, err
	}
	folders := sessionFolders{ctx: ctx, resolve: env.resolveFolder, seen: map[string]git.WorkFolder{}}
	session, err := provider.resolve(home, id, folders.check)
	if errors.Is(err, git.ErrFactoryFolder) {
		return exitFailure, errors.New("the session runs in a factory runtime directory, and the factory already counts its usage")
	}
	if err != nil {
		return exitFailure, err
	}
	if err := ctx.Err(); err != nil {
		return exitFailure, err
	}
	lock, err := store.AcquireSessionLock(stateRoot, call.provider, session.root.ID)
	if errors.Is(err, store.ErrSessionLocked) {
		return exitFailure, err
	}
	if err != nil {
		return exitFailure, fmt.Errorf("cannot write session records in %s: %w", dir, err)
	}
	defer func() { _ = lock.Release() }()
	usage, err := session.read()
	if errors.Is(err, store.ErrNoSessionUsage) || errors.Is(err, store.ErrNoCodexCallRecords) {
		return exitFailure, noUsage
	}
	if err != nil {
		return exitFailure, err
	}
	if err := ctx.Err(); err != nil {
		return exitFailure, err
	}
	result, err := lock.Record(store.SessionReading{
		Category:        call.category,
		Repository:      folders.seen[session.root.Folder].Repo,
		RecordedAt:      env.now(),
		Partial:         usage.Partial,
		ApproximateDays: usage.ApproximateDays,
		Usage:           usage.Usage,
	})
	if errors.Is(err, store.ErrSessionCategoryRequired) {
		return exitUsage, fmt.Errorf("%w; pass --category with one of %s", err, strings.Join(store.SessionCategories(), ", "))
	}
	if errors.Is(err, store.ErrNoSessionUsage) {
		return exitFailure, noUsage
	}
	if err != nil {
		return exitFailure, fmt.Errorf("cannot write session records in %s: %w", dir, err)
	}
	reportSessionRecord(env, result)
	return exitOK, nil
}

func reportSessionRecord(env sessionEnv, result store.SessionRecordResult) {
	r := result.Record
	if result.KeptEarlierUsage {
		_, _ = fmt.Fprintln(env.stderr, "warning: the logs show less usage than the earlier record; the earlier usage stays and the record is marked partial")
	}
	_, _ = fmt.Fprintf(env.stdout, "recorded %s session %s as %s\n", r.Provider, r.SessionID, r.Category)
	if r.Repository != "" {
		_, _ = fmt.Fprintf(env.stdout, "repository: %s\n", r.Repository)
	}
	if r.Partial {
		_, _ = fmt.Fprintln(env.stdout, "usage is incomplete; the record is marked partial")
	}
	if r.ApproximateDays {
		_, _ = fmt.Fprintln(env.stdout, "some usage may belong to an earlier day")
	}
}

type sessionFolders struct {
	ctx     context.Context
	resolve func(context.Context, string) (git.WorkFolder, error)
	seen    map[string]git.WorkFolder
}

func (f sessionFolders) check(folder string) error {
	if _, ok := f.seen[folder]; ok {
		return nil
	}
	resolved, err := f.resolve(f.ctx, folder)
	if errors.Is(err, git.ErrFactoryFolder) {
		return err
	}
	if err != nil {
		return errSessionFolder
	}
	f.seen[folder] = resolved
	return nil
}
