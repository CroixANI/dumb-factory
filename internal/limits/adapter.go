package limits

import (
	"context"

	"dumb-factory/internal/config"
	"dumb-factory/internal/store"
)

type Reason string

const (
	ReasonNotInstalled Reason = "not_installed"
	ReasonNotSignedIn  Reason = "not_signed_in"
	ReasonUnsupported  Reason = "unsupported"
	ReasonTimeout      Reason = "timeout"
	ReasonMalformed    Reason = "malformed"
	ReasonError        Reason = "error"
)

type Adapter func(context.Context, Program) ([]store.ProviderLimits, Reason)

var adapters = map[string]Adapter{
	config.ProviderCodex:       readCodex,
	config.ProviderAntigravity: readAntigravity,
}
