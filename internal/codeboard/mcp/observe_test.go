package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
)

type toolCalls []string

func (c *toolCalls) ToolCall(tool, outcome string, _ time.Duration) {
	*c = append(*c, tool+":"+outcome)
}

// TestObserveToolsLogsInternalCauses: a tool error the server could not
// classify reaches the caller as "internal error" only; its cause goes to
// the log, and nothing is left behind for it. Classified errors are not
// logged.
func TestObserveToolsLogsInternalCauses(t *testing.T) {
	var logs bytes.Buffer
	var calls toolCalls
	mw := observeTools(&calls, slog.New(slog.NewJSONHandler(&logs, nil)))
	call := func(err error) *mcp.CallToolResult {
		t.Helper()
		h := mw(func(context.Context, string, mcp.Request) (mcp.Result, error) { return errorResult(err), nil })
		res, perr := h(context.Background(), "tools/call", &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "graph_grep"}})
		if perr != nil {
			t.Fatal(perr)
		}
		return res.(*mcp.CallToolResult)
	}

	res := call(errors.New(`ERROR: invalid byte sequence for encoding "UTF8": 0x00 (SQLSTATE 22021)`))
	if body := string(res.StructuredContent.(json.RawMessage)); !strings.Contains(body, `"internal error"`) || strings.Contains(body, "0x00") {
		t.Fatalf("caller saw %s", body)
	}
	if !strings.Contains(logs.String(), `"msg":"tool failed"`) || !strings.Contains(logs.String(), "SQLSTATE 22021") ||
		!strings.Contains(logs.String(), `"tool":"graph_grep"`) {
		t.Fatalf("cause not logged: %s", logs.String())
	}
	n := 0
	internalCauses.Range(func(any, any) bool { n++; return true })
	if n != 0 {
		t.Fatalf("%d causes left behind", n)
	}

	logs.Reset()
	call(memory.ErrNotFound)
	if logs.Len() != 0 {
		t.Fatalf("a classified error was logged: %s", logs.String())
	}
	if strings.Join(calls, " ") != "graph_grep:tool_error graph_grep:tool_error" {
		t.Fatalf("observer saw %v", calls)
	}
}
