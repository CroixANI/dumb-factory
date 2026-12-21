package mcp

import (
	"slices"

	"dumb-factory/internal/runner"
)

const (
	legacyVersion = "2025-11-25"
	modernVersion = "2026-07-28"
	prefix        = "io.modelcontextprotocol/"
)

var (
	versions     = []string{modernVersion, legacyVersion}
	serverInfo   = object{"name": "dumb-factory", "version": "1"}
	capabilities = object{"tools": object{}}
)

type phase int

const (
	fresh phase = iota
	initializing
	ready
)

type session struct {
	tool      runner.SubmissionTool
	publish   func(runner.Submission) error
	phase     phase
	submitted bool
}

func (p fields) only(keys ...string) bool {
	for k := range p {
		if k != "_meta" && !slices.Contains(keys, k) {
			return false
		}
	}
	return true
}

func validInfo(info fields) bool {
	return asString(info["name"]) != "" && asString(info["version"]) != ""
}

func protocol(p fields) (bool, *rpcError) {
	if p["_meta"] == nil {
		return false, nil
	}
	meta := asFields(p["_meta"])
	if meta == nil {
		return false, badParams
	}
	version := meta[prefix+"protocolVersion"]
	if version == nil {
		return false, nil
	}
	v := asString(version)
	if v == "" {
		return false, badParams
	}
	if v != modernVersion {
		return false, &rpcError{Code: -32022, Message: "Unsupported protocol version", Data: object{"supported": versions, "requested": v}}
	}
	if asFields(meta[prefix+"clientCapabilities"]) == nil {
		return false, badParams
	}
	if raw := meta[prefix+"clientInfo"]; raw != nil && !validInfo(asFields(raw)) {
		return false, badParams
	}
	return true, nil
}

func (s *session) dispatch(method string, p fields, modern bool) (object, *rpcError) {
	switch method {
	case "initialize":
		if modern {
			return nil, unknownMethod
		}
		if s.phase != fresh {
			return nil, &rpcError{Code: -32600, Message: "Initialization already started"}
		}
		if !p.only("protocolVersion", "capabilities", "clientInfo") || asString(p["protocolVersion"]) == "" || asFields(p["capabilities"]) == nil || !validInfo(asFields(p["clientInfo"])) {
			return nil, badParams
		}
		s.phase = initializing
		return object{"protocolVersion": legacyVersion, "capabilities": capabilities, "serverInfo": serverInfo}, nil
	case "server/discover":
		if !modern {
			return nil, unknownMethod
		}
		if !p.only() {
			return nil, badParams
		}
		return object{"supportedVersions": versions, "capabilities": capabilities, "ttlMs": 0, "cacheScope": "private"}, nil
	case "ping":
		if !p.only() {
			return nil, badParams
		}
		return object{}, nil
	case "tools/list", "tools/call":
		if !modern && s.phase != ready {
			return nil, &rpcError{Code: -32600, Message: "Initialization required"}
		}
	default:
		return nil, unknownMethod
	}
	if method == "tools/call" {
		return s.call(p)
	}
	if !p.only("cursor") || (p["cursor"] != nil && string(p["cursor"]) != `""`) {
		return nil, badParams
	}
	result := object{"tools": []object{{"name": s.tool.Name(), "inputSchema": s.tool.InputSchema()}}}
	if modern {
		result["ttlMs"] = 0
		result["cacheScope"] = "private"
	}
	return result, nil
}

func (s *session) call(p fields) (object, *rpcError) {
	if !p.only("name", "arguments") || asString(p["name"]) != s.tool.Name() || asFields(p["arguments"]) == nil {
		return nil, badParams
	}
	if s.submitted {
		return toolResult("Result already submitted", true), nil
	}
	result, err := s.tool.Parse(s.tool.Name(), p["arguments"])
	if err != nil {
		return toolResult("Invalid submission", true), nil
	}
	if err := s.publish(result); err != nil {
		return toolResult("Publication failed", true), nil
	}
	s.submitted = true
	return toolResult("Submission accepted", false), nil
}

func toolResult(text string, failed bool) object {
	return object{"content": []object{{"type": "text", "text": text}}, "isError": failed}
}
