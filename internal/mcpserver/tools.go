package mcpserver

import (
	"context"
	"encoding/json"

	"github.com/allank/riffle/internal/indexer"
	"github.com/allank/riffle/internal/output"
)

// The riffle_query and riffle_status tools return the same payloads as
// `riffle query` and `riffle status` (ADR-0005, review D2), shared here
// by the HTTP and stdio transports.

// textContent wraps a payload as an MCP tool result with one JSON text
// block.
func textContent(payload any) map[string]any {
	text, _ := json.Marshal(payload)
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": string(text)}},
	}
}

// runQueryTool handles riffle_query. root is the absolute vault root;
// result paths are relative to it.
func runQueryTool(ctx context.Context, idx Indexer, root string, rawArgs json.RawMessage) (any, *jsonRPCError) {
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
	results, err := idx.Query(ctx, args.Q, args.Top, args.Threshold)
	if err != nil {
		return nil, &jsonRPCError{Code: -32603, Message: err.Error()}
	}
	return textContent(output.NewQueryPayload(args.Q, root, true, results)), nil
}

// runStatusTool handles riffle_status. mode is the watcher's mode.
func runStatusTool(idx Indexer, mode string) (any, *jsonRPCError) {
	return textContent(statusInfo(idx.Status()).Payload(mode)), nil
}

func statusInfo(st indexer.Status) output.StatusInfo {
	return output.StatusInfo{
		IndexPath:  st.Index,
		Notes:      st.Notes,
		Chunks:     st.Chunks,
		SizeMB:     st.SizeMB,
		Stale:      st.Stale,
		Extensions: st.Ext,
		Relative:   true,
		Model:      st.Model,
		BuiltAt:    st.Built,
		Hygiene:    st.Hygiene,
	}
}
