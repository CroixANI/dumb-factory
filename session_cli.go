package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"dumb-factory/internal/git"
	"dumb-factory/internal/store"
)

const (
	sessionCommand        = "session"
	sessionRecordCommand  = "record"
	sessionUsage          = sessionCommand + " " + sessionRecordCommand + " --provider <claude|codex> [--category <name>] [--cwd <folder>] [--task <text>]..."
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
	folder   string
	setTasks bool
	tasks    []string
}

func (c *sessionRecordCall) finishTasks() error {
	if !slices.Contains(c.tasks, "") {
		return nil
	}
	if len(c.tasks) > 1 {
		return errors.New("an empty --task removes all labels and cannot be combined with other labels")
	}
	c.tasks = []string{}
	return nil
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
		_, _ = fmt.Fprintf(os.Stderr, "session cannot follow --%s; it accepts only --provider, --category, --cwd and --task after the command\n", misplaced)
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
	if call.folder != "" {
		return recordFolderSessions(ctx, call, env)
	}
	code, err := recordCurrentSession(ctx, call, env)
	if err != nil {
		reportSessionError(env, err)
	}
	return code
}

func reportSessionError(env sessionEnv, err error) {
	_, _ = fmt.Fprintf(env.stderr, "dumb-factory session record: %v\n", err)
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
	categories := strings.Join(store.SessionCategories(), ", ")
	flags := flag.NewFlagSet(sessionCommand+" "+sessionRecordCommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = usage
	flags.Func("provider", "harness of the sessions: claude or codex", func(value string) error {
		if _, ok := sessionProviders[value]; !ok {
			return errors.New("unknown provider; use claude or codex")
		}
		call.provider = value
		return nil
	})
	flags.Func("category", "kind of work: "+categories, func(value string) error {
		if !store.ValidSessionCategory(value) {
			return errors.New("unknown category; use one of " + categories)
		}
		call.category = value
		return nil
	})
	flags.Func("cwd", "record every root session that started in this folder instead of the current session; needs --category", func(value string) error {
		if strings.TrimSpace(value) == "" {
			return errors.New("the folder is empty")
		}
		call.folder = value
		return nil
	})
	flags.Func("task", "label of a task, such as a pull request URL; repeat it for several tasks; a single empty label removes all labels", func(value string) error {
		if !utf8.ValidString(value) {
			return errors.New("the label is not valid UTF-8")
		}
		call.setTasks = true
		call.tasks = append(call.tasks, value)
		return nil
	})
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return call, exitOK, false
		}
		return call, exitUsage, false
	}
	tasksErr := call.finishTasks()
	switch {
	case tasksErr != nil:
		_, _ = fmt.Fprintln(stderr, tasksErr)
	case flags.NArg() > 0:
		_, _ = fmt.Fprintf(stderr, "unexpected argument %+q\n", flags.Arg(0))
	case call.provider == "":
		_, _ = fmt.Fprintln(stderr, "--provider is required")
	case call.folder != "" && call.category == "":
		_, _ = fmt.Fprintln(stderr, "--cwd needs --category with one of "+categories)
	default:
		return call, exitOK, true
	}
	usage()
	return call, exitUsage, false
}

type sessionRecorder struct {
	ctx       context.Context
	call      sessionRecordCall
	env       sessionEnv
	provider  sessionProvider
	home      string
	stateRoot string
	dir       string
	folders   sessionFolders
}

func newSessionRecorder(ctx context.Context, call sessionRecordCall, env sessionEnv) (*sessionRecorder, error) {
	provider := sessionProviders[call.provider]
	home, err := provider.home(env.getenv, env.userHome)
	if err != nil {
		return nil, err
	}
	stateRoot, err := env.stateRoot()
	if err != nil {
		return nil, fmt.Errorf("resolve state directory: %w", err)
	}
	dir, err := store.SessionsDir(stateRoot)
	if err != nil {
		return nil, err
	}
	return &sessionRecorder{
		ctx:       ctx,
		call:      call,
		env:       env,
		provider:  provider,
		home:      home,
		stateRoot: stateRoot,
		dir:       dir,
		folders:   sessionFolders{ctx: ctx, resolve: env.resolveFolder, seen: map[string]git.WorkFolder{}},
	}, nil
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
	recorder, err := newSessionRecorder(ctx, call, env)
	if err != nil {
		return exitFailure, err
	}
	result, code, err := recorder.record(id)
	if err != nil {
		return code, err
	}
	reportSessionRecord(env, result)
	return exitOK, nil
}

func recordFolderSessions(ctx context.Context, call sessionRecordCall, env sessionEnv) int {
	recorder, err := newSessionRecorder(ctx, call, env)
	if err != nil {
		reportSessionError(env, err)
		return exitFailure
	}
	harness := recorder.provider.harness
	found, err := store.SelectFolderSessions(call.provider, recorder.home, call.folder, recorder.folders.check)
	switch {
	case errors.Is(err, git.ErrFactoryFolder):
		err = errors.New("the folder is inside a factory runtime directory, and the factory already counts its sessions")
	case errors.Is(err, errSessionFolder):
		err = errors.New("cannot inspect the folder")
	}
	if err != nil {
		reportSessionError(env, err)
		return exitFailure
	}
	if found.MayMissSessions() {
		_, _ = fmt.Fprintf(env.stderr, "warning: some %s logs cannot be identified, so sessions of this folder can be missing\n", harness)
	}
	total := len(found.RootIDs)
	if total == 0 {
		reportSessionError(env, fmt.Errorf("no %s session started in this folder; nothing was recorded", harness))
		return exitFailure
	}
	failed := 0
	for index, id := range found.RootIDs {
		if ctx.Err() != nil {
			failed += total - index
			break
		}
		result, _, err := recorder.record(id)
		if err != nil {
			failed++
			reportSessionError(env, fmt.Errorf("session %s: %w", id, err))
			continue
		}
		reportSessionRecord(env, result)
	}
	_, _ = fmt.Fprintf(env.stdout, "recorded %d of %d %s sessions\n", total-failed, total, harness)
	if failed > 0 {
		reportSessionError(env, fmt.Errorf("%d of %d sessions failed", failed, total))
		return exitFailure
	}
	return exitOK
}

func (r *sessionRecorder) record(id string) (store.SessionRecordResult, int, error) {
	noUsage := fmt.Errorf("the %s logs of this session hold no readable usage; nothing was recorded", r.provider.harness)
	session, err := r.provider.resolve(r.home, id, r.folders.check)
	if errors.Is(err, git.ErrFactoryFolder) {
		return store.SessionRecordResult{}, exitFailure, errors.New("the session runs in a factory runtime directory, and the factory already counts its usage")
	}
	if err != nil {
		return store.SessionRecordResult{}, exitFailure, err
	}
	if err := r.ctx.Err(); err != nil {
		return store.SessionRecordResult{}, exitFailure, err
	}
	lock, err := store.AcquireSessionLock(r.stateRoot, r.call.provider, session.root.ID)
	if errors.Is(err, store.ErrSessionLocked) {
		return store.SessionRecordResult{}, exitFailure, err
	}
	if err != nil {
		return store.SessionRecordResult{}, exitFailure, fmt.Errorf("cannot write session records in %s: %w", r.dir, err)
	}
	defer func() { _ = lock.Release() }()
	usage, err := session.read()
	if errors.Is(err, store.ErrNoSessionUsage) || errors.Is(err, store.ErrNoCodexCallRecords) {
		return store.SessionRecordResult{}, exitFailure, noUsage
	}
	if err != nil {
		return store.SessionRecordResult{}, exitFailure, err
	}
	if err := r.ctx.Err(); err != nil {
		return store.SessionRecordResult{}, exitFailure, err
	}
	result, err := lock.Record(store.SessionReading{
		Category:        r.call.category,
		SetTasks:        r.call.setTasks,
		Tasks:           r.call.tasks,
		Repository:      r.folders.seen[session.root.Folder].Repo,
		RecordedAt:      r.env.now(),
		Partial:         usage.Partial,
		ApproximateDays: usage.ApproximateDays,
		Usage:           usage.Usage,
	})
	if errors.Is(err, store.ErrSessionCategoryRequired) {
		return store.SessionRecordResult{}, exitUsage, fmt.Errorf("%w; pass --category with one of %s", err, strings.Join(store.SessionCategories(), ", "))
	}
	if errors.Is(err, store.ErrNoSessionUsage) {
		return store.SessionRecordResult{}, exitFailure, noUsage
	}
	if err != nil {
		return store.SessionRecordResult{}, exitFailure, fmt.Errorf("cannot write session records in %s: %w", r.dir, err)
	}
	return result, exitOK, nil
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
	for _, task := range r.Tasks {
		_, _ = fmt.Fprintf(env.stdout, "task: %q\n", task)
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
