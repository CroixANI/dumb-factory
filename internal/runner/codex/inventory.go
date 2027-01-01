package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"dumb-factory/internal/runner"
)

const (
	inventoryMethod   = "mcpServerStatus/list"
	connectedStatus   = "connected"
	noAuthStatus      = "unsupported"
	maxInventoryPages = 16
)

var errInventory = errors.New("unverified Codex App Server MCP inventory")

type inventoryParams struct {
	ThreadID string `json:"threadId"`
	Cursor   string `json:"cursor,omitempty"`
}

type inventoryPage struct {
	Data       []serverStatus  `json:"data"`
	NextCursor json.RawMessage `json:"nextCursor"`
}

type serverStatus struct {
	Name              string                `json:"name"`
	RuntimeStatus     string                `json:"runtimeStatus"`
	AuthStatus        string                `json:"authStatus"`
	Tools             map[string]toolStatus `json:"tools"`
	Resources         []json.RawMessage     `json:"resources"`
	ResourceTemplates []json.RawMessage     `json:"resourceTemplates"`
}

type toolStatus struct {
	Name        string          `json:"name"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func (s *server) verifyInventory(ctx context.Context, threadID, name string, tool runner.SubmissionTool) error {
	cursors := make(map[string]bool)
	params := inventoryParams{ThreadID: threadID}
	found := false
	for page := 0; page < maxInventoryPages; page++ {
		var page inventoryPage
		if err := s.conn.call(ctx, inventoryMethod, params, &page, rejectInventoryEvent); err != nil {
			return fmt.Errorf("list Codex App Server MCP servers: %w", err)
		}
		if page.Data == nil {
			return s.conn.fail(fmt.Errorf("%w: incomplete page", errInventory))
		}
		for _, status := range page.Data {
			if status.Name != name || found {
				return s.conn.fail(fmt.Errorf("%w: additional server", errInventory))
			}
			if err := status.verify(tool); err != nil {
				return s.conn.fail(err)
			}
			found = true
		}
		next, more, err := nextCursor(page.NextCursor)
		if err != nil {
			return s.conn.fail(err)
		}
		if !more {
			if !found {
				return s.conn.fail(fmt.Errorf("%w: missing assigned server", errInventory))
			}
			return nil
		}
		if cursors[next] {
			return s.conn.fail(fmt.Errorf("%w: repeated cursor", errInventory))
		}
		cursors[next] = true
		params.Cursor = next
	}
	return s.conn.fail(fmt.Errorf("%w: too many pages", errInventory))
}

func rejectInventoryEvent(m message) error {
	if m.kind != notification {
		return errUnexpectedTraffic
	}
	return rejectStartupEvent(m.method)
}

func nextCursor(raw json.RawMessage) (string, bool, error) {
	if raw == nil {
		return "", false, fmt.Errorf("%w: incomplete page", errInventory)
	}
	var cursor *string
	if json.Unmarshal(raw, &cursor) != nil {
		return "", false, errMalformed
	}
	if cursor == nil {
		return "", false, nil
	}
	if *cursor == "" {
		return "", false, fmt.Errorf("%w: empty cursor", errInventory)
	}
	return *cursor, true, nil
}

func (s serverStatus) verify(want runner.SubmissionTool) error {
	if s.RuntimeStatus != connectedStatus || s.AuthStatus != noAuthStatus {
		return fmt.Errorf("%w: server not ready", errInventory)
	}
	if !emptyList(s.Resources) || !emptyList(s.ResourceTemplates) {
		return fmt.Errorf("%w: server resources", errInventory)
	}
	tool, ok := s.Tools[want.Name()]
	if len(s.Tools) != 1 || !ok || tool.Name != want.Name() {
		return fmt.Errorf("%w: server tools", errInventory)
	}
	if !sameJSON(tool.InputSchema, want.InputSchema()) {
		return fmt.Errorf("%w: tool schema", errInventory)
	}
	return nil
}

func emptyList(list []json.RawMessage) bool {
	return list != nil && len(list) == 0
}

func sameJSON(a, b json.RawMessage) bool {
	var left, right any
	return decodeValue(a, &left) == nil && decodeValue(b, &right) == nil && reflect.DeepEqual(left, right)
}

func decodeValue(raw json.RawMessage, value *any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(value)
}
