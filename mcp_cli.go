package main

import (
	"flag"
	"fmt"
	"io"

	"dumb-factory/internal/mcp"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func runMCP(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var scope store.AttemptScope
	flags := flag.NewFlagSet("mcp", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&scope.Repository, "repo", "", "host repository (owner/repo)")
	flags.IntVar(&scope.Issue, "issue", 0, "issue number")
	flags.StringVar(&scope.Run, "run", "", "host run ID")
	flags.StringVar(&scope.Role, "role", "", "coder or reviewer")
	flags.BoolVar(&scope.Edit, "edit", false, "host-managed coder edit result")
	flags.IntVar(&scope.Round, "round", 0, "review round")
	flags.StringVar(&scope.Base, "base", "", "review base revision")
	flags.StringVar(&scope.Head, "head", "", "review head revision")
	session := flags.String("coder-session-dir", "", "private directory for turn-bound coder submissions")
	id := flags.String("attempt", "", "host attempt ID")
	dir := flags.String("attempt-dir", "", "absolute private attempt directory")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if flags.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "mcp: unexpected positional argument")
		return exitUsage
	}

	var endpoint runner.SubmissionEndpoint
	var err error
	if *session != "" && *dir == "" && *id == "" {
		endpoint, err = store.OpenTurnEndpoint(*session, scope)
	} else if *session == "" {
		endpoint, err = store.OpenSubmissionEndpoint(*dir, *id, scope)
	} else {
		return exitUsage
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "mcp: invalid or unavailable submission attempt")
		return exitFailure
	}
	if err := mcp.Serve(stdin, stdout, endpoint); err != nil {
		_, _ = fmt.Fprintln(stderr, "mcp:", err)
		return exitFailure
	}
	return exitOK
}
