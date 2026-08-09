package server

// MCP agent surface over streamable HTTP (0021), hand-rolled. MCP is JSON-RPC 2.0 over a
// transport; our tools are request/response only (no server-initiated push), so the
// streamable-HTTP transport collapses to its minimal conformant subset: a POST carries
// one JSON-RPC message and gets one JSON reply, and GET — the optional server→client
// stream — is answered 405, which well-behaved clients accept and fall back to POST-only.
//
// Scope so far: the transport + lifecycle (initialize / initialized / ping), plus the
// tool registry — tools/list advertises the silt_* tools with their input schemas and
// tools/call dispatches to them. The tool HANDLERS are wired in following sub-steps;
// until then a declared tool answers tools/call with an isError "not implemented".

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/psuijk/silt/internal/api"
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
	rpcInvalidParams  = -32602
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
		return s.mcpToolsList(), nil
	case "tools/call":
		return s.mcpToolsCall(req.Params)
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

// --- tools ------------------------------------------------------------------

// mcpTool is one registered MCP tool: the identity + input schema advertised by
// tools/list, and the handler invoked by tools/call. A nil handler means "declared but
// not wired yet" — tools/call answers with an isError result rather than running it.
type mcpTool struct {
	name        string
	description string
	inputSchema map[string]any                                            // JSON Schema for the arguments object
	handler     func(args json.RawMessage) (mcpToolResult, *jsonrpcError) // wired in 3.2 / 3.3
}

// mcpToolResult is a tools/call result: a list of content blocks (we only emit text),
// with isError distinguishing a tool-level failure (the model sees it and can react)
// from a JSON-RPC protocol error.
type mcpToolResult struct {
	Content []mcpContent `json:"content"`
	IsError bool         `json:"isError,omitempty"`
}

type mcpContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// textResult / errorResult build the two tool-result shapes we return.
func textResult(s string) mcpToolResult {
	return mcpToolResult{Content: []mcpContent{{Type: "text", Text: s}}}
}
func errorResult(s string) mcpToolResult {
	return mcpToolResult{Content: []mcpContent{{Type: "text", Text: s}}, IsError: true}
}

// strProp / intProp are JSON-Schema property fragments; objectSchema assembles them into
// an object schema with a required list. Kept tiny so each tool's schema reads clearly.
func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}
func intProp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}
func objectSchema(props map[string]any, required ...string) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": required}
}

// mcpTools is the tool registry (0021). Names, descriptions, and input schemas are the
// agent-facing contract — the model reads the descriptions to know when/how to call —
// so they live here in full now; the handlers are wired in the following sub-steps.
func (s *Server) mcpTools() []mcpTool {
	project := strProp("the silt project id — read it from the vault's silt.md")
	return []mcpTool{
		{
			name:        "silt_status",
			description: "Report a silt project's pending (un-ingested) changes: how many raw/ files are new or changed since the last ingestion, the newest source date, and the ingestion mark. Cheap — call it on interaction to decide whether to ingest.",
			inputSchema: objectSchema(map[string]any{"project": project}, "project"),
			handler:     s.toolStatus,
		},
		{
			name:        "silt_get_payload",
			description: "Get a silt project's payload: a manifest of pointers to the raw/ files new or changed since the last ingestion, plus an ingestion 'mark'. Open each listed file and merge it into wiki/, then call silt_ack_ingested with that mark.",
			inputSchema: objectSchema(map[string]any{"project": project}, "project"),
			handler:     s.toolGetPayload,
		},
		{
			name:        "silt_ack_ingested",
			description: "Mark a silt project's payload as ingested by advancing its watermark to 'mark' (the value from silt_get_payload). Removes those items from future payloads. Call only after you have merged them into the wiki.",
			inputSchema: objectSchema(map[string]any{
				"project": project,
				"mark":    intProp("the ingestion mark returned by silt_get_payload"),
			}, "project", "mark"),
			handler: s.toolAck,
		},
		{
			name:        "silt_update",
			description: "Run a silt ingestion for a project now: pull new/changed source material into raw/. Does NOT mark anything ingested. Call silt_get_payload afterward to see what changed.",
			inputSchema: objectSchema(map[string]any{"project": project}, "project"),
			handler:     s.toolUpdate,
		},
	}
}

// mcpToolsList answers tools/list with the registry's advertised contract.
func (s *Server) mcpToolsList() any {
	tools := s.mcpTools()
	out := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		out = append(out, map[string]any{
			"name":        t.name,
			"description": t.description,
			"inputSchema": t.inputSchema,
		})
	}
	return map[string]any{"tools": out}
}

// mcpToolsCall dispatches tools/call: find the named tool, run its handler. An unknown
// tool is invalid params (-32602); a declared-but-unwired tool returns an isError result
// so the surface stays coherent while handlers are filled in.
func (s *Server) mcpToolsCall(params json.RawMessage) (any, *jsonrpcError) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &jsonrpcError{Code: rpcInvalidParams, Message: "invalid tools/call params"}
	}
	for _, t := range s.mcpTools() {
		if t.name != p.Name {
			continue
		}
		if t.handler == nil {
			return errorResult("tool " + t.name + " is not implemented yet"), nil
		}
		res, rpcErr := t.handler(p.Arguments)
		if rpcErr != nil {
			return nil, rpcErr
		}
		return res, nil
	}
	return nil, &jsonrpcError{Code: rpcInvalidParams, Message: "unknown tool: " + p.Name}
}

// --- tool handlers ----------------------------------------------------------

// projectArg pulls the required `project` argument out of a tool call. A missing or
// empty project is a protocol-level invalid-params error (-32602), not a tool result —
// the client sent a malformed call.
func projectArg(args json.RawMessage) (string, *jsonrpcError) {
	var a struct {
		Project string `json:"project"`
	}
	if err := json.Unmarshal(args, &a); err != nil || a.Project == "" {
		return "", &jsonrpcError{Code: rpcInvalidParams, Message: "missing required argument: project"}
	}
	return a.Project, nil
}

// toolStatus is silt_status: the cheap pending check. Returns a small JSON summary
// (pending count, ack mark, newest source date) as text content.
func (s *Server) toolStatus(args json.RawMessage) (mcpToolResult, *jsonrpcError) {
	project, rpcErr := projectArg(args)
	if rpcErr != nil {
		return mcpToolResult{}, rpcErr
	}
	st, err := s.engine.PendingStatus(project)
	if err != nil {
		// A bad project / store failure is a tool-level error: the model sees it and can
		// react (e.g. re-read silt.md), rather than the call failing at the protocol level.
		return errorResult("silt_status: " + err.Error()), nil
	}
	out := map[string]any{"project": project, "pending": st.Pending, "mark": st.Mark}
	if st.LatestOccurred != nil {
		out["latestSourceDate"] = st.LatestOccurred.Format("2006-01-02")
	}
	b, _ := json.Marshal(out)
	return textResult(string(b)), nil
}

// toolGetPayload is silt_get_payload: the delta manifest plus its ack mark. The mark is
// surfaced in a header line so the model can pass it back to silt_ack_ingested after
// merging — the payload text itself (0008) follows unchanged.
func (s *Server) toolGetPayload(args json.RawMessage) (mcpToolResult, *jsonrpcError) {
	project, rpcErr := projectArg(args)
	if rpcErr != nil {
		return mcpToolResult{}, rpcErr
	}
	text, mark, err := s.engine.PendingPayload(project)
	if err != nil {
		return errorResult("silt_get_payload: " + err.Error()), nil
	}
	header := fmt.Sprintf(
		"ingestion mark: %d\n(after merging every file listed below into the wiki, call silt_ack_ingested with project=%q and mark=%d)\n\n",
		mark, project, mark)
	return textResult(header + text), nil
}

// toolAck is silt_ack_ingested: advance the project's watermark to mark (0011/0021) —
// the only op that marks a payload consumed. mark must be positive (seqs start at 1; a
// 0/absent mark means "nothing to ack" and is a client mistake). Idempotent downstream.
func (s *Server) toolAck(args json.RawMessage) (mcpToolResult, *jsonrpcError) {
	var a struct {
		Project string  `json:"project"`
		Mark    api.Seq `json:"mark"`
	}
	if err := json.Unmarshal(args, &a); err != nil || a.Project == "" || a.Mark < 1 {
		return mcpToolResult{}, &jsonrpcError{Code: rpcInvalidParams, Message: "silt_ack_ingested requires project and a positive mark"}
	}
	if err := s.engine.Ack(a.Project, a.Mark); err != nil {
		return errorResult("silt_ack_ingested: " + err.Error()), nil
	}
	return textResult(fmt.Sprintf("acked project %q up to mark %d", a.Project, a.Mark)), nil
}

// toolUpdate is silt_update: run one ingestion pass now (synchronously — the agent waits
// for the report). It NEVER advances the watermark (only ack does, 0021); the model
// calls silt_get_payload afterward to see what changed. Uses a NopSink — there's no live
// progress consumer on the MCP path.
func (s *Server) toolUpdate(args json.RawMessage) (mcpToolResult, *jsonrpcError) {
	project, rpcErr := projectArg(args)
	if rpcErr != nil {
		return mcpToolResult{}, rpcErr
	}
	report, err := s.engine.Run(s.ctx, project, nil, false, api.NopSink{})
	if err != nil {
		return errorResult("silt_update: " + err.Error()), nil
	}
	sources := make([]map[string]any, 0, len(report.Sources))
	for _, sr := range report.Sources {
		sources = append(sources, map[string]any{
			"key": sr.Key, "pulled": sr.Pulled, "written": sr.Written,
			"failed": sr.Failed, "errors": sr.Errors,
		})
	}
	b, _ := json.Marshal(map[string]any{"project": project, "sources": sources})
	return textResult(string(b)), nil
}

// writeRPCError writes a JSON-RPC error response. HTTP stays 200 — the transport
// succeeded; the error lives in the JSON-RPC envelope, per spec. It reuses the server's
// writeJSON (application/json + encode).
func writeRPCError(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	writeJSON(w, jsonrpcResponse{JSONRPC: "2.0", ID: id, Error: &jsonrpcError{Code: code, Message: msg}})
}
