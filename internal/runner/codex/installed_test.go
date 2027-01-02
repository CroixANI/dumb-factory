package codex

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"text/template"
	"time"

	"dumb-factory/internal/mcp"
	"dumb-factory/internal/testcmd"
	"dumb-factory/internal/testcmd/codexpeer"
)

const (
	installedCLIEnv  = "CODEX_APP_SERVER_CLI"
	childMode        = "codex-mcp-child"
	installedModel   = "gpt-6.2-sol"
	installedEffort  = "high"
	installedTimeout = 2 * time.Minute
)

var (
	//go:embed testdata/installed/config.toml
	installedConfig string
	//go:embed testdata/installed/submit_review.js
	installedCall string
)

func serveSubmissionChild(c testcmd.Command) int {
	endpoint, err := endpointFor(c.Args)
	testcmd.Must(err)
	testcmd.Must(mcp.Serve(os.Stdin, os.Stdout, endpoint))
	return 0
}

func syntheticModel(t *testing.T) *httptest.Server {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("read the model request: %v", err)
		}
		number := requests.Add(1)
		item := map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "done"}}}
		if number == 1 {
			item = map[string]any{"type": "custom_tool_call", "call_id": "call-1", "namespace": "functions", "name": "exec", "input": installedCall}
		}
		response := map[string]any{"id": fmt.Sprintf("response-%d", number)}
		completed := map[string]any{"id": response["id"], "usage": map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2}}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []map[string]any{
			{"type": "response.created", "response": response},
			{"type": "response.output_item.done", "item": item},
			{"type": "response.completed", "response": completed},
		} {
			data, err := json.Marshal(event)
			if err == nil {
				_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], data)
			}
			if err != nil {
				t.Errorf("write the model response: %v", err)
			}
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestInstalledCodexDeliversTheSubmission(t *testing.T) {
	cli := os.Getenv(installedCLIEnv)
	if cli == "" {
		t.Skipf("set %s to the Codex CLI %s to run one turn against a local synthetic model", installedCLIEnv, codexpeer.Version)
	}
	executable, err := exec.LookPath(cli)
	if err != nil {
		t.Fatal(err)
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		t.Fatal(err)
	}
	root := runtimeRoot(t, resolvedTempDir(t))
	a := newAttempt(t, root)
	a.Executable, a.Child = executable, install(t, childMode)
	a.Settings = Settings{Model: installedModel, Effort: installedEffort}

	home := t.TempDir()
	var config strings.Builder
	if err := template.Must(template.New("config").Parse(installedConfig)).Execute(&config, struct{ BaseURL string }{syntheticModel(t).URL + "/v1"}); err != nil {
		t.Fatal(err)
	}
	testcmd.Write(filepath.Join(home, configFile), config.String())
	t.Setenv(codexHomeVar, home)

	ctx, cancel := context.WithTimeout(context.Background(), installedTimeout)
	defer cancel()
	turn, report, err := Run(ctx, a, "Call submit_review once.")
	if err != nil || turn.Submission.Review == nil || turn.Submission.Review.Verdict != "approve" {
		t.Fatalf("Run = %+v, %v in phase %q; want the approved synthetic review", turn, err, report.Attempt.FailurePhase)
	}
	assertEmpty(t, root)
}
