package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// postMCP sends one JSON-RPC message to /mcp and returns the recorder.
func postMCP(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, &fakeConns{})
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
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

// A declared-but-unwired tool call returns an isError result (not a protocol error), so
// the surface is coherent while handlers are filled in (sub-steps 3.2/3.3).
func TestMCPToolsCallStubIsError(t *testing.T) {
	resp := decodeRPC(t, postMCP(t, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"silt_status","arguments":{"project":"p"}}}`))
	if resp.Error != nil {
		t.Fatalf("unexpected protocol error: %+v", resp.Error)
	}
	res, _ := resp.Result.(map[string]any)
	if isErr, _ := res["isError"].(bool); !isErr {
		t.Fatalf("result isError = %v, want true (stub not implemented); result=%v", res["isError"], res)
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
