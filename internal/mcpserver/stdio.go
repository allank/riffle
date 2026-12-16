package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/allank/riffle/internal/output"
)

// StdioServer implements standard I/O (stdin/stdout) MCP server support.
type StdioServer struct {
	root     string
	idx      Indexer
	modeFunc func() string
}

// NewStdio creates a StdioServer.
func NewStdio(root string, idx Indexer, modeFunc func() string) *StdioServer {
	return &StdioServer{
		root:     root,
		idx:      idx,
		modeFunc: modeFunc,
	}
}

// Serve reads JSON-RPC requests from r, processes them, and writes responses to w.
func (s *StdioServer) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	dec := json.NewDecoder(r)
	enc := json.NewEncoder(w)

	// We run the read-process-write loop in a separate goroutine or handle it synchronously,
	// checking ctx.Done() periodically.
	type readResult struct {
		req jsonRPCRequest
		err error
	}

	ch := make(chan readResult, 1)

	go func() {
		for {
			var req jsonRPCRequest
			err := dec.Decode(&req)
			ch <- readResult{req: req, err: err}
			if err != nil {
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case res := <-ch:
			if res.err != nil {
				if errors.Is(res.err, io.EOF) {
					return nil
				}
				return fmt.Errorf("decode request: %w", res.err)
			}

			req := res.req

			// Notifications have no id and expect no response body.
			if req.Method == "notifications/initialized" {
				continue
			}

			var result any
			var rpcErr *jsonRPCError

			switch req.Method {
			case "initialize":
				result = s.handleInitialize()
			case "tools/list":
				result = s.handleToolsList()
			case "tools/call":
				result, rpcErr = s.handleToolsCall(ctx, req.Params)
			default:
				rpcErr = &jsonRPCError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}
			}

			resp := jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  result,
				Error:   rpcErr,
			}

			if err := enc.Encode(resp); err != nil {
				return fmt.Errorf("encode response: %w", err)
			}
		}
	}
}

func (s *StdioServer) handleInitialize() any {
	return map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": "riffle", "version": "2.0"},
	}
}

func (s *StdioServer) handleToolsList() any {
	return map[string]any{
		"tools": []any{
			map[string]any{
				"name":        "riffle_query",
				"description": "Find the most relevant chunk of content for a query, combining keyword and semantic matching.",
				"inputSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"q":         map[string]any{"type": "string", "description": "Natural-language search query"},
						"top":       map[string]any{"type": "integer", "default": 5},
						"threshold": map[string]any{"type": "number", "default": 0.0, "description": "Minimum similarity score (0.0-1.0)"},
					},
					"required": []string{"q"},
				},
			},
			map[string]any{
				"name":        "riffle_status",
				"description": "Return health and statistics for the current index.",
				"inputSchema": map[string]any{
					"type":       "object",
					"properties": map[string]any{},
				},
			},
			map[string]any{
				"name":        "riffle_graph",
				"description": "Return a note's subgraph — its neighbors out to a given depth, annotated with edge type and weight — for structured multi-hop reasoning about vault structure.",
				"inputSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"seed":       map[string]any{"type": "string", "description": "Path to the seed note, relative to the vault root"},
						"depth":      map[string]any{"type": "integer", "default": 2, "description": "Number of hops to traverse from the seed note"},
						"edge_types": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Edge type filter: explicit, semantic, tag (default: all)"},
					},
					"required": []string{"seed"},
				},
			},
		},
	}
}

func (s *StdioServer) handleToolsCall(ctx context.Context, params json.RawMessage) (any, *jsonRPCError) {
	var p toolCallParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &jsonRPCError{Code: -32602, Message: "invalid params"}
	}
	switch p.Name {
	case "riffle_query":
		return s.callQuery(ctx, p.Arguments)
	case "riffle_status":
		return s.callStatus()
	case "riffle_graph":
		return s.callGraph(p.Arguments)
	default:
		return nil, &jsonRPCError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", p.Name)}
	}
}

func (s *StdioServer) callQuery(ctx context.Context, rawArgs json.RawMessage) (any, *jsonRPCError) {
	var args queryArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, &jsonRPCError{Code: -32602, Message: "invalid arguments"}
	}
	if args.Q == "" {
		return nil, &jsonRPCError{Code: -32602, Message: "q is required"}
	}
	if args.Top <= 0 {
		args.Top = 5
	}

	results, err := s.idx.Query(ctx, args.Q, args.Top, args.Threshold)
	if err != nil {
		return nil, &jsonRPCError{Code: -32603, Message: err.Error()}
	}

	text, _ := json.Marshal(results)
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": string(text)}},
	}, nil
}

func (s *StdioServer) callGraph(rawArgs json.RawMessage) (any, *jsonRPCError) {
	var args graphArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, &jsonRPCError{Code: -32602, Message: "invalid arguments"}
	}
	if args.Seed == "" {
		return nil, &jsonRPCError{Code: -32602, Message: "seed is required"}
	}
	depth := 2
	if args.Depth != nil {
		depth = *args.Depth
	}
	if depth < 0 {
		return nil, &jsonRPCError{Code: -32602, Message: fmt.Sprintf("depth must be >= 0, got %d", depth)}
	}

	sg, err := s.idx.Graph(args.Seed, depth, args.EdgeTypes)
	if err != nil {
		return nil, &jsonRPCError{Code: -32603, Message: err.Error()}
	}

	text, _ := json.Marshal(output.GraphPayload(sg, depth, args.EdgeTypes))
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": string(text)}},
	}, nil
}

func (s *StdioServer) callStatus() (any, *jsonRPCError) {
	st := s.idx.Status()
	payload := map[string]any{
		"index":   st.Index,
		"notes":   st.Notes,
		"chunks":  st.Chunks,
		"size":    st.Size,
		"stale":   st.Stale,
		"ext":     st.Ext,
		"model":   st.Model,
		"built":   st.Built,
		"mode":    s.modeFunc(),
		"hygiene": st.Hygiene.ToMap(),
	}
	text, _ := json.Marshal(payload)
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": string(text)}},
	}, nil
}
