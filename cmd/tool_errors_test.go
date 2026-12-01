package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/Endgame-Labs/endgame-cli/pkg/endgame"
)

const syntheticToolErrorText = "synthetic tool failure: account_ids must be a non-empty array"

// toolErrorMCPServer answers MCP requests in memory: initialize succeeds and
// every tools/call returns a JSON-RPC success whose result has isError: true.
type toolErrorMCPServer struct{}

func (toolErrorMCPServer) RoundTrip(req *http.Request) (*http.Response, error) {
	var rpcReq struct {
		ID     int    `json:"id"`
		Method string `json:"method"`
	}
	if req.Body != nil {
		if err := json.NewDecoder(req.Body).Decode(&rpcReq); err != nil {
			return nil, err
		}
	}

	var result any
	switch rpcReq.Method {
	case "initialize":
		result = map[string]any{}
	case "tools/call":
		result = map[string]any{
			"content": []map[string]string{{"type": "text", "text": syntheticToolErrorText}},
			"isError": true,
		}
	default:
		return nil, errors.New("unexpected MCP method " + rpcReq.Method)
	}

	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": rpcReq.ID, "result": result})
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    req,
	}, nil
}

func useToolErrorMCPServer(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(autoSyncEnvVar, "1")

	old := newMCPClient
	newMCPClient = func() (*endgame.Client, error) {
		return endgame.NewClient(&http.Client{Transport: toolErrorMCPServer{}})
	}
	t.Cleanup(func() { newMCPClient = old })
}

func TestToolErrorCommandsReturnError(t *testing.T) {
	useToolErrorMCPServer(t)

	dynamic := newDynamicToolCommand(endgame.Tool{Name: "synthetic_tool", Description: "Synthetic tool for tests."})
	toolsCmd.AddCommand(dynamic)
	t.Cleanup(func() { toolsCmd.RemoveCommand(dynamic) })

	cases := map[string][]string{
		"tools":           {"tools", "synthetic_tool", "--json", "{}"},
		"graph list":      {"graph", "list", "account"},
		"thread new":      {"thread", "new", "--prompt", "What closed this week?"},
		"thread continue": {"thread", "continue", "--thread-id", "thread-1", "--prompt", "And last week?"},
		"thread followup": {"thread", "followup", "op-1"},
	}

	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			rootCmd.SetArgs(args)
			rootCmd.SetOut(&stdout)
			rootCmd.SetErr(&stderr)
			t.Cleanup(func() {
				rootCmd.SetArgs(nil)
				rootCmd.SetOut(nil)
				rootCmd.SetErr(nil)
			})

			err := rootCmd.Execute()
			if err == nil {
				t.Fatalf("endgame %s succeeded with stdout %q, want an error", strings.Join(args, " "), stdout.String())
			}
			if !strings.Contains(err.Error(), syntheticToolErrorText) {
				t.Fatalf("endgame %s error = %q, want it to carry the tool's text", strings.Join(args, " "), err)
			}
		})
	}
}

// TestToolErrorExitsNonzero runs the real Execute entrypoint in a child
// process, so it checks the process exit status scripts actually see.
func TestToolErrorExitsNonzero(t *testing.T) {
	if os.Getenv("ENDGAME_TOOL_ERROR_CHILD") == "1" {
		useToolErrorMCPServer(t)
		rootCmd.SetArgs([]string{"graph", "list", "account"})
		Execute()
		os.Exit(0)
	}

	child := exec.Command(os.Args[0], "-test.run=^TestToolErrorExitsNonzero$")
	child.Env = append(os.Environ(), "ENDGAME_TOOL_ERROR_CHILD=1")
	var stderr bytes.Buffer
	child.Stderr = &stderr
	err := child.Run()

	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("child exited with err = %v, want a nonzero exit; stderr: %s", err, stderr.String())
	}
	if exitErr.ExitCode() == 0 {
		t.Fatalf("child exit code = 0, want nonzero")
	}
	if !strings.Contains(stderr.String(), syntheticToolErrorText) {
		t.Fatalf("child stderr = %q, want the tool's error text", stderr.String())
	}
}
