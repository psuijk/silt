package server

// MCP agent surface over streamable HTTP (0021), hand-rolled. MCP is JSON-RPC 2.0 over a
// transport; our tools are request/response only (no server-initiated push), so the
// streamable-HTTP transport collapses to its minimal conformant subset: a POST carries
// one JSON-RPC message and gets one JSON reply, and GET — the optional server→client
// stream — is answered 405, which well-behaved clients accept and fall back to POST-only.
//
// This file is the TRANSPORT + lifecycle only (increment 2): initialize / initialized /
// ping / tools-list (empty). tools/call and the real silt_* tools land next.

import (
	"encoding/json"
	"net/http"
)

const (
	// mcpProtocolVersion is the version we advertise when a client sends none; when it
	// does send one we echo it back for maximum compatibility.
	mcpProtocolVersion = "2025-06-18"
	mcpServerName      = "silt"
	mcpServerVersion   = "0.1.0"
	mcpMaxBody         = 1 << 20 // 1 MiB cap on a request body — tool args are small
)

// JSON-RPC 2.0 error codes (subset we emit).
const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInternalError  = -32603
)

// jsonrpcRequest is one incoming JSON-RPC message. A request carries an ID (echoed in
// the reply); a NOTIFICATION omits it entirely (ID stays nil) and gets no response body.
type jsonrpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"` // absent on notifications; opaque, echoed verbatim
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonrpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonrpcError   `json:"error,omitempty"`
}

type jsonrpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// handleMCP is the streamable-HTTP MCP endpoint (POST /mcp). It reads one JSON-RPC
// message, dispatches it, and writes one JSON reply. A notification (no ID) is
// acknowledged with 202 and no body. GET is 405 — we expose no server-initiated stream.
func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		// The optional server→client SSE stream isn't offered; 405 is the spec-sanctioned
		// answer and clients fall back to POST-only request/response.
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req jsonrpcRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, mcpMaxBody)).Decode(&req); err != nil {
		writeRPCError(w, nil, rpcParseError, "parse error")
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		writeRPCError(w, req.ID, rpcInvalidRequest, "invalid request: expected jsonrpc 2.0 with a method")
		return
	}

	result, rpcErr := s.dispatchMCP(&req)

	// No ID → notification: acknowledge, never send a JSON-RPC response body.
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	resp := jsonrpcResponse{JSONRPC: "2.0", ID: req.ID}
	if rpcErr != nil {
		resp.Error = rpcErr
	} else {
		resp.Result = result
	}
	writeJSON(w, resp)
}

// dispatchMCP routes one JSON-RPC method to its handler. Increment 2 wires only the
// lifecycle + discovery; tools/call and the real tools arrive in the next increment.
func (s *Server) dispatchMCP(req *jsonrpcRequest) (any, *jsonrpcError) {
	switch req.Method {
	case "initialize":
		return s.mcpInitialize(req.Params), nil
	case "notifications/initialized":
		return nil, nil // client's post-handshake notification; nothing to return
	case "ping":
		return struct{}{}, nil
	case "tools/list":
		// No tools registered yet (increment 3). An empty list is a valid, complete reply.
		return map[string]any{"tools": []any{}}, nil
	default:
		return nil, &jsonrpcError{Code: rpcMethodNotFound, Message: "method not found: " + req.Method}
	}
}

// mcpInitialize answers the handshake: echo the client's protocol version when it sends
// one (max compatibility), else advertise ours; declare only the tools capability.
func (s *Server) mcpInitialize(params json.RawMessage) any {
	version := mcpProtocolVersion
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err == nil && p.ProtocolVersion != "" {
			version = p.ProtocolVersion
		}
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": mcpServerName, "version": mcpServerVersion},
	}
}

// writeRPCError writes a JSON-RPC error response. HTTP stays 200 — the transport
// succeeded; the error lives in the JSON-RPC envelope, per spec. It reuses the server's
// writeJSON (application/json + encode).
func writeRPCError(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	writeJSON(w, jsonrpcResponse{JSONRPC: "2.0", ID: id, Error: &jsonrpcError{Code: code, Message: msg}})
}
