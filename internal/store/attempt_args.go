package store

import "strconv"

func (s AttemptScope) ServerArgs() []string {
	args := []string{"mcp", "--repo", s.Repository, "--issue", strconv.Itoa(s.Issue), "--run", s.Run, "--role", s.Role}
	if s.Edit {
		return append(args, "--edit")
	}
	return append(args, "--round", strconv.Itoa(s.Round), "--base", s.Base, "--head", s.Head)
}

func (a *Attempt) ServerArgs(scope AttemptScope) []string {
	return append(scope.ServerArgs(), "--attempt", a.ID(), "--attempt-dir", a.Dir())
}
