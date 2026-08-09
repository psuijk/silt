package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/psuijk/silt/internal/api"
)

// postMCPTo sends one JSON-RPC message to /mcp on the given server and returns the recorder.
func postMCPTo(t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// postMCP is postMCPTo against a default (empty-fake) server, for lifecycle tests that
// don't care about engine behavior.
func postMCP(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	return postMCPTo(t, New(context.Background(), &fakeEngine{}, fakeProjects{}, &fakeConns{}), body)
}

// toolText digs the text + isError out of a tools/call result.
func toolText(t *testing.T, resp jsonrpcResponse) (string, bool) {
	t.Helper()
	res, ok := resp.Result.(map[string]any)
	if !ok {
		t.Fatalf("result not an object: %v", resp.Result)
	}
	isErr, _ := res["isError"].(bool)
	content, _ := res["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("no content blocks: %v", res)
	}
	first, _ := content[0].(map[string]any)
	text, _ := first["text"].(string)
	return text, isErr
}

// decodeRPC unmarshals a JSON-RPC response body.
func decodeRPC(t *testing.T, rec *httptest.ResponseRecorder) jsonrpcResponse {
	t.Helper()
	var resp jsonrpcResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return resp
}

// initialize completes the handshake: it echoes the client's protocol version, declares
// the tools capability, and identifies the server as silt.
func TestMCPInitialize(t *testing.T) {
	rec := postMCP(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	resp := decodeRPC(t, rec)
	if resp.Error != nil {
		t.Fatalf("unexpected error: %+v", resp.Error)
	}
	res, ok := resp.Result.(map[string]any)
	if !ok {
		t.Fatalf("result is not an object: %T", resp.Result)
	}
	if res["protocolVersion"] != "2025-06-18" {
		t.Fatalf("protocolVersion = %v, want echoed 2025-06-18", res["protocolVersion"])
	}
	caps, _ := res["capabilities"].(map[string]any)
	if _, hasTools := caps["tools"]; !hasTools {
		t.Fatalf("capabilities missing tools: %v", res["capabilities"])
	}
	info, _ := res["serverInfo"].(map[string]any)
	if info["name"] != mcpServerName {
		t.Fatalf("serverInfo.name = %v, want %q", info["name"], mcpServerName)
	}
}

// With no protocolVersion from the client, initialize advertises our default.
func TestMCPInitializeDefaultsVersion(t *testing.T) {
	resp := decodeRPC(t, postMCP(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	res, _ := resp.Result.(map[string]any)
	if res["protocolVersion"] != mcpProtocolVersion {
		t.Fatalf("protocolVersion = %v, want default %q", res["protocolVersion"], mcpProtocolVersion)
	}
}

// tools/list advertises the four silt tools with their input schemas.
func TestMCPToolsListAdvertisesTools(t *testing.T) {
	resp := decodeRPC(t, postMCP(t, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
	if resp.Error != nil {
		t.Fatalf("unexpected error: %+v", resp.Error)
	}
	res, _ := resp.Result.(map[string]any)
	tools, ok := res["tools"].([]any)
	if !ok {
		t.Fatalf("tools not a list: %v", res["tools"])
	}
	names := map[string]map[string]any{}
	for _, tl := range tools {
		m, _ := tl.(map[string]any)
		name, _ := m["name"].(string)
		names[name] = m
	}
	for _, want := range []string{"silt_status", "silt_get_payload", "silt_ack_ingested", "silt_update"} {
		if _, ok := names[want]; !ok {
			t.Fatalf("tools/list missing %q; got %v", want, names)
		}
	}
	// silt_ack_ingested requires project + mark in its schema.
	schema, _ := names["silt_ack_ingested"]["inputSchema"].(map[string]any)
	req, _ := schema["required"].([]any)
	if len(req) != 2 {
		t.Fatalf("silt_ack_ingested required = %v, want [project mark]", req)
	}
}

// silt_ack_ingested advances the project's watermark to the given mark.
func TestMCPToolAck(t *testing.T) {
	eng := &fakeEngine{}
	s := New(context.Background(), eng, fakeProjects{}, &fakeConns{})
	resp := decodeRPC(t, postMCPTo(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"silt_ack_ingested","arguments":{"project":"axiom","mark":7}}}`))
	if _, isErr := toolText(t, resp); isErr {
		t.Fatalf("unexpected tool error: %+v", resp.Result)
	}
	if eng.ackedProject != "axiom" || eng.ackedMark != 7 {
		t.Fatalf("ack got %q/%d, want axiom/7", eng.ackedProject, eng.ackedMark)
	}
}

// A missing or non-positive mark is invalid params (a real ack mark is always ≥ 1).
func TestMCPToolAckRequiresPositiveMark(t *testing.T) {
	resp := decodeRPC(t, postMCP(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"silt_ack_ingested","arguments":{"project":"axiom"}}}`))
	if resp.Error == nil || resp.Error.Code != rpcInvalidParams {
		t.Fatalf("error = %+v, want code %d", resp.Error, rpcInvalidParams)
	}
}

// silt_update runs one ingestion pass for the project (synchronously) and does not ack.
func TestMCPToolUpdate(t *testing.T) {
	eng := &fakeEngine{}
	s := New(context.Background(), eng, fakeProjects{}, &fakeConns{})
	resp := decodeRPC(t, postMCPTo(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"silt_update","arguments":{"project":"axiom"}}}`))
	if _, isErr := toolText(t, resp); isErr {
		t.Fatalf("unexpected tool error: %+v", resp.Result)
	}
	if calls := eng.projectCalls(); len(calls) != 1 || calls[0] != "axiom" {
		t.Fatalf("update ran %v, want [axiom]", calls)
	}
	if eng.ackedMark != 0 {
		t.Fatalf("update advanced the watermark to %d — it must never ack", eng.ackedMark)
	}
}

// silt_status returns a JSON summary: pending count, ack mark, and newest source date.
func TestMCPToolStatus(t *testing.T) {
	when := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	eng := &fakeEngine{pendingStatus: api.PendingStatus{Pending: 3, Mark: 7, LatestOccurred: &when}}
	s := New(context.Background(), eng, fakeProjects{}, &fakeConns{})
	resp := decodeRPC(t, postMCPTo(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"silt_status","arguments":{"project":"axiom"}}}`))
	text, isErr := toolText(t, resp)
	if isErr {
		t.Fatalf("unexpected tool error: %s", text)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("status text isn't JSON (%q): %v", text, err)
	}
	if got["pending"] != float64(3) || got["mark"] != float64(7) || got["latestSourceDate"] != "2026-08-01" {
		t.Fatalf("status = %v, want pending 3 / mark 7 / date 2026-08-01", got)
	}
}

// silt_get_payload returns the payload text with the ack mark surfaced in a header.
func TestMCPToolGetPayload(t *testing.T) {
	eng := &fakeEngine{pendingText: "# silt payload\n- raw/x.txt", pendingMark: 12}
	s := New(context.Background(), eng, fakeProjects{}, &fakeConns{})
	resp := decodeRPC(t, postMCPTo(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"silt_get_payload","arguments":{"project":"axiom"}}}`))
	text, isErr := toolText(t, resp)
	if isErr {
		t.Fatalf("unexpected tool error: %s", text)
	}
	if !strings.Contains(text, "ingestion mark: 12") {
		t.Fatalf("payload missing mark header; got:\n%s", text)
	}
	if !strings.Contains(text, "# silt payload") {
		t.Fatalf("payload missing manifest body; got:\n%s", text)
	}
}

// A tool call missing the required project arg is invalid params (-32602).
func TestMCPToolStatusMissingProject(t *testing.T) {
	resp := decodeRPC(t, postMCP(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"silt_status","arguments":{}}}`))
	if resp.Error == nil || resp.Error.Code != rpcInvalidParams {
		t.Fatalf("error = %+v, want code %d", resp.Error, rpcInvalidParams)
	}
}

// An unknown tool name is invalid params (-32602).
func TestMCPToolsCallUnknownTool(t *testing.T) {
	resp := decodeRPC(t, postMCP(t, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"nope","arguments":{}}}`))
	if resp.Error == nil || resp.Error.Code != rpcInvalidParams {
		t.Fatalf("error = %+v, want code %d", resp.Error, rpcInvalidParams)
	}
}

// A notification (no id) is acknowledged with 202 and no JSON-RPC body.
func TestMCPNotificationHasNoBody(t *testing.T) {
	rec := postMCP(t, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d, want 202", rec.Code)
	}
	if body := strings.TrimSpace(rec.Body.String()); body != "" {
		t.Fatalf("notification body = %q, want empty", body)
	}
}

// GET is 405 — we expose no server-initiated stream.
func TestMCPGetNotAllowed(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, &fakeConns{})
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status %d, want 405", rec.Code)
	}
}

// An unknown method returns JSON-RPC method-not-found (-32601) with the id echoed.
func TestMCPUnknownMethod(t *testing.T) {
	rec := postMCP(t, `{"jsonrpc":"2.0","id":9,"method":"does/not/exist"}`)
	resp := decodeRPC(t, rec)
	if resp.Error == nil || resp.Error.Code != rpcMethodNotFound {
		t.Fatalf("error = %+v, want code %d", resp.Error, rpcMethodNotFound)
	}
	if string(resp.ID) != "9" {
		t.Fatalf("id = %s, want 9 echoed", resp.ID)
	}
}
