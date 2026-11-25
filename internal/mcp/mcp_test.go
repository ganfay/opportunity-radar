package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type echoArgs struct {
	Text string `json:"text"`
}

func TestProtocol(t *testing.T) {
	srv := &Server{Name: "t", Version: "1", Tools: []Tool{
		{Name: "echo", InputSchema: map[string]any{"type": "object"},
			Handler: Typed(func(_ context.Context, a echoArgs) (any, error) {
				if a.Text == "" {
					return nil, errors.New("text required")
				}
				return map[string]string{"echo": a.Text + " & more"}, nil
			})},
	}}
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"echo","arguments":{"txt":"typo"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"nope"}}`,
		`{"jsonrpc":"2.0","id":6,"method":"resources/list"}`,
		`not json`,
	}, "\n")
	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 7 { // the notification gets no answer
		t.Fatalf("want 7 responses, got %d:\n%s", len(lines), out.String())
	}
	var resp []map[string]any
	for _, l := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		resp = append(resp, m)
	}
	if v := resp[0]["result"].(map[string]any)["protocolVersion"]; v != "2025-03-26" {
		t.Fatalf("version = %v", v)
	}
	if !strings.Contains(lines[1], `"name":"echo"`) || strings.Contains(lines[1], "Handler") {
		t.Fatalf("tools/list = %s", lines[1])
	}
	if !strings.Contains(lines[2], `hi & more`) || strings.Contains(lines[2], "isError") {
		t.Fatalf("call = %s", lines[2])
	}
	if !strings.Contains(lines[3], `"isError":true`) || !strings.Contains(lines[3], "unknown field") {
		t.Fatalf("strict args = %s", lines[3])
	}
	if resp[4]["error"] == nil || resp[5]["error"] == nil || resp[6]["error"] == nil {
		t.Fatalf("errors expected: %s", out.String())
	}
}
