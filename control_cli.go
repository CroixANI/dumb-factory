package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"unicode"

	"dumb-factory/internal/git"
	"dumb-factory/internal/repoid"
	"dumb-factory/internal/store"
)

const (
	agentsCommand = "agents"
	agentsUsage   = agentsCommand + " [--repo <owner/repo>]"
	reloadUsage   = store.ControlReload + " [--repo <owner/repo>]"
	switchUsage   = store.ControlSwitch + " <coder|reviewer> [--repo <owner/repo>] (--reset | [--provider <name>] [--binary <program>] [--transport <name>] [--model <name>] [--effort <level>])"

	selectFactoryHint = "name the factory with --repo <owner/repo>; dumb-factory agents lists the running factories"
)

//go:embed agents.txt.tmpl
var agentsText string

var agentsTemplate = template.Must(template.New("agents").Funcs(template.FuncMap{
	"value": printableValue,
	"setting": func(value string) string {
		if value == "" {
			return "CLI default"
		}
		return printableValue(value)
	},
}).Parse(agentsText))

func printableValue(value string) string {
	if strings.ContainsFunc(value, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(value)
	}
	return value
}

type controlCall struct {
	repo    string
	command store.ControlCommand
}

func runControlCLI(name string, args []string) int {
	call, code, ok := parseControlCall(name, args)
	if !ok {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	root, err := store.StateRoot()
	if err == nil && name == agentsCommand {
		err = printAgents(os.Stdout, root, call.repo)
	} else if err == nil {
		err = sendControl(ctx, os.Stdout, root, call)
	}
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "dumb-factory %s: %v\n", name, err)
		return exitFailure
	}
	return exitOK
}

func parseControlCall(name string, args []string) (call controlCall, code int, ok bool) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	usage := map[string]string{agentsCommand: agentsUsage, store.ControlReload: reloadUsage, store.ControlSwitch: switchUsage}[name]
	flags.Usage = func() { _, _ = fmt.Fprintln(flags.Output(), "Usage: dumb-factory "+usage) }
	refuse := func(reason string) (controlCall, int, bool) {
		_, _ = fmt.Fprintln(flags.Output(), reason)
		flags.Usage()
		return controlCall{}, exitUsage, false
	}
	var misplaced string
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "config", "debug", "once", "slots", "ui":
			misplaced = f.Name
		}
	})
	if misplaced == "config" {
		return refuse(configRefusal(name))
	}
	if misplaced != "" {
		return refuse(fmt.Sprintf("%s cannot be combined with --%s", name, misplaced))
	}

	call.command.Name = name
	if name == store.ControlSwitch && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		call.command.Role, args = args[0], args[1:]
	}
	var repo *string
	once := func(flagName, help string, target **string) {
		flags.Func(flagName, help, func(value string) error {
			if *target != nil {
				return errors.New("supply it once")
			}
			*target = &value
			return nil
		})
	}
	once("repo", "repository of the running factory", &repo)
	flags.Func("config", "refused", func(string) error { return errors.New(configRefusal(name)) })
	var change store.ControlChange
	reset := false
	if name == store.ControlSwitch {
		once("provider", "agent provider", &change.Provider)
		once("binary", "agent program", &change.Binary)
		once("transport", "agent transport", &change.Transport)
		once("model", "agent model", &change.Model)
		once("effort", "agent effort", &change.Effort)
		flags.BoolVar(&reset, "reset", false, "restore the accepted file settings of the role")
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return controlCall{}, exitOK, false
		}
		return controlCall{}, exitUsage, false
	}
	if flags.NArg() > 0 {
		return refuse(fmt.Sprintf("unexpected argument %+q", flags.Arg(0)))
	}
	if repo != nil {
		if call.repo = *repo; !repoid.Valid(call.repo) {
			return refuse(fmt.Sprintf("invalid --repo %q, want owner/repo", call.repo))
		}
	}
	if name != store.ControlSwitch {
		return call, exitOK, true
	}
	if role := call.command.Role; role != "coder" && role != "reviewer" {
		return refuse("name the role first: coder or reviewer")
	}
	named := change != (store.ControlChange{})
	switch {
	case reset && named:
		return refuse("--reset cannot be combined with new settings")
	case reset:
		call.command.Name = store.ControlReset
	case !named:
		return refuse("name at least one setting or --reset")
	default:
		call.command.Change = &change
	}
	return call, exitOK, true
}

func configRefusal(name string) string {
	return name + " does not accept --config, because a running factory keeps its own startup file; " + selectFactoryHint
}

func printAgents(out io.Writer, root, repository string) error {
	if repository == "" {
		factories, err := store.ListLiveFactories(root)
		if err != nil && len(factories) == 0 {
			return err
		}
		return errors.Join(agentsTemplate.Execute(out, factories), err)
	}
	owner, repo, _ := repoid.Split(repository)
	factory, err := store.ReadLiveFactory(root, owner, repo)
	if err != nil {
		return fmt.Errorf("%s: %w", repository, err)
	}
	return agentsTemplate.Execute(out, []store.LiveFactory{factory})
}

func sendControl(ctx context.Context, out io.Writer, root string, call controlCall) error {
	repository := call.repo
	if repository == "" {
		var err error
		if repository, err = git.OriginRepository(ctx, ""); err != nil {
			return fmt.Errorf("cannot tell the repository from the current checkout: %w; %s", err, selectFactoryHint)
		}
	}
	owner, repo, _ := repoid.Split(repository)
	ticket, err := store.SubmitControl(ctx, root, owner, repo, call.command)
	if errors.Is(err, store.ErrControlUnavailable) {
		return fmt.Errorf("%s: %w; a stopping factory, --once and a foreground resume accept none", repository, err)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", repository, err)
	}
	result, err := ticket.Wait(ctx)
	switch {
	case err != nil:
		return fmt.Errorf("%s: unconfirmed: %w; the change may have been applied, so compare dumb-factory agents --repo %s before you repeat the command (request %s)",
			repository, err, repository, ticket.Request().ID)
	case result.Outcome == store.ControlRefused:
		return fmt.Errorf("%s: refused: %s", repository, printableValue(result.Detail))
	}
	detail := ""
	if result.Detail != "" {
		detail = "; " + printableValue(result.Detail)
	}
	_, err = fmt.Fprintf(out, "%s: %s%s\n", repository, result.Outcome, detail)
	return err
}
