// Package mcp is a minimal Model Context Protocol server over stdio:
// newline-delimited JSON-RPC 2.0 with initialize, ping, tools/list and tools/call.
// It has no dependencies; stdout carries protocol messages only, logs go to stderr.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"time"
)

type Handler func(ctx context.Context, args json.RawMessage) (any, error)

type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Handler     Handler        `json:"-"`
}

type Server struct {
	Name, Version string
	Instructions  string
	Tools         []Tool
	// OnCall, if set, sees every tool call (metrics). errText is "" on success.
	OnCall func(ctx context.Context, tool string, ok bool, d time.Duration, errText string)
}

// Typed decodes arguments strictly (unknown fields are an error the AI can fix).
func Typed[T any](f func(context.Context, T) (any, error)) Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var v T
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&v); err != nil {
			return nil, fmt.Errorf("invalid arguments: %v", err)
		}
		return f(ctx, v)
	}
}

var supportedVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

type request struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type callResult struct {
	Content []content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

// Serve handles requests one by one until r is closed.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if resp := s.handle(ctx, line); resp != nil {
			if err := enc.Encode(resp); err != nil {
				return err
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return sc.Err()
}

func (s *Server) handle(ctx context.Context, line []byte) *response {
	var req request
	if err := json.Unmarshal(line, &req); err != nil {
		return &response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}}
	}
	notification := len(req.ID) == 0
	var result any
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := supportedVersions[0]
		if slices.Contains(supportedVersions, p.ProtocolVersion) {
			version = p.ProtocolVersion
		}
		result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": s.Name, "version": s.Version},
			"instructions":    s.Instructions,
		}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		result = map[string]any{"tools": s.Tools}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, -32602, "invalid params")
		}
		i := slices.IndexFunc(s.Tools, func(t Tool) bool { return t.Name == p.Name })
		if i < 0 {
			return errResp(req.ID, -32602, "unknown tool: "+p.Name)
		}
		result = s.call(ctx, s.Tools[i], p.Arguments)
	default:
		if notification { // notifications/initialized, notifications/cancelled, ...
			return nil
		}
		return errResp(req.ID, -32601, "method not found: "+req.Method)
	}
	if notification {
		return nil
	}
	return &response{JSONRPC: "2.0", ID: req.ID, Result: result}
}

func errResp(id json.RawMessage, code int, msg string) *response {
	if len(id) == 0 {
		return nil
	}
	return &response{JSONRPC: "2.0", ID: id, Error: &rpcError{code, msg}}
}

// call runs a tool. Tool errors go back to the model as isError results, so it can fix its input.
func (s *Server) call(ctx context.Context, t Tool, args json.RawMessage) (res callResult) {
	start := time.Now()
	defer func() {
		if r := recover(); r != nil {
			res = callResult{Content: []content{{"text", fmt.Sprintf("internal error in %s", t.Name)}}, IsError: true}
		}
		if s.OnCall != nil {
			errText := ""
			if res.IsError {
				errText = res.Content[0].Text
			}
			s.OnCall(ctx, t.Name, !res.IsError, time.Since(start), errText)
		}
	}()
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage("{}")
	}
	out, err := t.Handler(ctx, args)
	if err != nil {
		return callResult{Content: []content{{"text", err.Error()}}, IsError: true}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // keep "&" in links readable
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return callResult{Content: []content{{"text", "encode result: " + err.Error()}}, IsError: true}
	}
	return callResult{Content: []content{{"text", buf.String()}}}
}
