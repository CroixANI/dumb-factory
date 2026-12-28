package panel

import "dumb-factory/internal/store"

type OutsideWork struct {
	Label string
	Noun  string
}

func NewOutsideWork(kind string) OutsideWork {
	switch kind {
	case store.KindArchive:
		return OutsideWork{Label: "Release archive", Noun: "release archive"}
	case store.KindIssue, store.KindResume:
		return OutsideWork{Label: "PR repair", Noun: "PR repair"}
	default:
		return OutsideWork{Label: "Other work", Noun: "other work"}
	}
}
