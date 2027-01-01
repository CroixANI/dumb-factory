package store

import (
	"strings"
	"time"
)

const maxControlJSON = 64 << 10

const (
	ControlSwitch = "switch"
	ControlReset  = "reset"
	ControlReload = "reload"
)

type ControlOutcome string

const (
	ControlApplied   ControlOutcome = "applied"
	ControlUnchanged ControlOutcome = "unchanged"
	ControlRefused   ControlOutcome = "refused"
)

func (o ControlOutcome) valid() bool {
	return o == ControlApplied || o == ControlUnchanged || o == ControlRefused
}

type ControlRole struct {
	Enabled   bool   `json:"enabled"`
	Provider  string `json:"provider"`
	Binary    string `json:"binary"`
	Transport string `json:"transport"`
	Model     string `json:"model"`
	Effort    string `json:"effort"`
	Temporary bool   `json:"temporary"`
}

func (r *ControlRole) UnmarshalJSON(data []byte) error {
	type fields ControlRole
	return decodeResumeJSON(data, (*fields)(r), "enabled provider binary transport model effort temporary")
}

type ControlAgents struct {
	Coder    ControlRole `json:"coder"`
	Reviewer ControlRole `json:"reviewer"`
}

type ControlChange struct {
	Provider  *string `json:"provider,omitempty"`
	Binary    *string `json:"binary,omitempty"`
	Transport *string `json:"transport,omitempty"`
	Model     *string `json:"model,omitempty"`
	Effort    *string `json:"effort,omitempty"`
}

func (c *ControlChange) UnmarshalJSON(data []byte) error {
	type fields ControlChange
	return decodeResumeJSON(data, (*fields)(c), "", "provider", "binary", "transport", "model", "effort")
}

type ControlCommand struct {
	Name   string         `json:"command"`
	Role   string         `json:"role,omitempty"`
	Change *ControlChange `json:"change,omitempty"`
}

type ControlRequest struct {
	Version    int       `json:"version"`
	Generation string    `json:"generation"`
	ID         string    `json:"id"`
	Repository string    `json:"repository"`
	Deadline   time.Time `json:"deadline"`
	ControlCommand
}

type ControlResult struct {
	Outcome ControlOutcome
	Detail  string
	Agents  *ControlAgents
}

type controlOwner struct {
	Version    int    `json:"version"`
	Repository string `json:"repository"`
	Generation string `json:"generation"`
	ControlAgents
}

type controlReply struct {
	Version    int            `json:"version"`
	Generation string         `json:"generation"`
	ID         string         `json:"id"`
	Repository string         `json:"repository"`
	Outcome    ControlOutcome `json:"outcome"`
	Detail     string         `json:"detail"`
}

const (
	controlOwnerFields   = "version repository generation coder reviewer"
	controlRequestFields = "version generation id repository deadline command"
	controlReplyFields   = "version generation id repository outcome detail"
)

func boundControlDetail(detail string) string {
	runes := []rune(strings.ToValidUTF8(detail, "�"))
	if len(runes) <= maxControlDetail {
		return string(runes)
	}
	return string(runes[:maxControlDetail]) + "…"
}
