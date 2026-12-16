package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/indexer"
	"github.com/allank/riffle/internal/mcpserver"
	"github.com/allank/riffle/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeIndexer struct {
	results  []indexer.QueryResult
	status   indexer.Status
	queryErr error
	subgraph indexbuild.SubgraphResult
	graphErr error
	// lastGraphDepth records the depth argument Graph was actually called
	// with, so tests can verify an explicit depth:0 isn't silently
	// overwritten by the default (see TestMCPGraphExplicitZeroDepth).
	lastGraphDepth int
}

func (f *fakeIndexer) Query(_ context.Context, _ string, _ int, _ float64) ([]indexer.QueryResult, error) {
	return f.results, f.queryErr
}

func (f *fakeIndexer) Status() indexer.Status {
	return f.status
}

func (f *fakeIndexer) Graph(_ string, depth int, _ []string) (indexbuild.SubgraphResult, error) {
	f.lastGraphDepth = depth
	return f.subgraph, f.graphErr
}

func newTestServer(t *testing.T, idx mcpserver.Indexer, mode string) *mcpserver.Server {
	t.Helper()
	srv := mcpserver.New("127.0.0.1:0", "/vault", idx, func() string { return mode })
	require.NoError(t, srv.Start())
	t.Cleanup(func() { srv.Shutdown(context.Background()) })
	return srv
}

func postMCP(t *testing.T, addr, body string) map[string]any {
	t.Helper()
	resp, err := http.Post("http://"+addr+"/mcp", "application/json", strings.NewReader(body))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, 200, resp.StatusCode)
	var result map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
	return result
}

func TestHealthEndpoint(t *testing.T) {
	srv := newTestServer(t, &fakeIndexer{}, "events")

	resp, err := http.Get("http://" + srv.Addr() + "/health")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, 200, resp.StatusCode)

	var body map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	assert.Equal(t, true, body["ok"])
	assert.Equal(t, "/vault", body["watching"])
	assert.Equal(t, "events", body["mode"])
}

func TestHealthPollingMode(t *testing.T) {
	srv := newTestServer(t, &fakeIndexer{}, "polling")

	resp, err := http.Get("http://" + srv.Addr() + "/health")
	require.NoError(t, err)
	defer resp.Body.Close()

	var body map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	assert.Equal(t, "polling", body["mode"])
}

func TestMCPInitialize(t *testing.T) {
	srv := newTestServer(t, &fakeIndexer{}, "events")
	result := postMCP(t, srv.Addr(), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`)

	assert.Equal(t, "2.0", result["jsonrpc"])
	assert.Equal(t, float64(1), result["id"])
	rpcResult := result["result"].(map[string]any)
	assert.Equal(t, "2024-11-05", rpcResult["protocolVersion"])
	serverInfo := rpcResult["serverInfo"].(map[string]any)
	assert.Equal(t, "riffle", serverInfo["name"])
}

func TestMCPNotificationsInitialized(t *testing.T) {
	srv := newTestServer(t, &fakeIndexer{}, "events")

	resp, err := http.Post("http://"+srv.Addr()+"/mcp", "application/json",
		strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, 204, resp.StatusCode)
}

func TestMCPToolsList(t *testing.T) {
	srv := newTestServer(t, &fakeIndexer{}, "events")
	result := postMCP(t, srv.Addr(), `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)

	rpcResult := result["result"].(map[string]any)
	tools := rpcResult["tools"].([]any)
	assert.Len(t, tools, 3)

	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.(map[string]any)["name"].(string)
	}
	assert.ElementsMatch(t, []string{"riffle_query", "riffle_status", "riffle_graph"}, names)
}

func TestMCPQueryTool(t *testing.T) {
	fi := &fakeIndexer{
		results: []indexer.QueryResult{
			{Path: "security/oauth2", Score: 0.91},
			{Path: "projects/auth", Score: 0.87},
		},
	}
	srv := newTestServer(t, fi, "events")

	result := postMCP(t, srv.Addr(), `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"riffle_query","arguments":{"q":"OAuth token","top":5}}}`)

	assert.Nil(t, result["error"])
	rpcResult := result["result"].(map[string]any)
	content := rpcResult["content"].([]any)
	require.Len(t, content, 1)
	item := content[0].(map[string]any)
	assert.Equal(t, "text", item["type"])

	// Same shape as the CLI's query result (ADR-0005, review D2): the
	// query, the absolute vault root and the results array.
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(item["text"].(string)), &payload))
	assert.Equal(t, "OAuth token", payload["query"])
	assert.Equal(t, "/vault", payload["root"])
	assert.Equal(t, true, payload["relative"])
	results := payload["results"].([]any)
	require.Len(t, results, 2)
	first := results[0].(map[string]any)
	assert.Equal(t, "security/oauth2", first["path"])
	assert.InDelta(t, 0.91, first["score"], 0.001)
	assert.Equal(t, []any{}, first["reached_via"], "reached_via is always present, empty when there is no path")
}

func TestMCPQueryMissingQ(t *testing.T) {
	srv := newTestServer(t, &fakeIndexer{}, "events")
	result := postMCP(t, srv.Addr(), `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"riffle_query","arguments":{}}}`)

	assert.NotNil(t, result["error"])
	rpcErr := result["error"].(map[string]any)
	assert.Contains(t, rpcErr["message"], "q is required")
}

func TestMCPGraphTool(t *testing.T) {
	fi := &fakeIndexer{
		subgraph: indexbuild.SubgraphResult{
			Seed: "notes/hub.md",
			Nodes: []indexbuild.SubgraphNode{
				{Path: "notes/hub.md", Hop: 0},
				{Path: "notes/leaf.md", Hop: 1},
			},
			Edges: []indexbuild.SubgraphEdge{
				{Source: "notes/hub.md", Target: "notes/leaf.md", Type: store.EdgeExplicit, Weight: 1.0, Context: "See leaf for detail."},
			},
		},
	}
	srv := newTestServer(t, fi, "events")

	result := postMCP(t, srv.Addr(), `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"riffle_graph","arguments":{"seed":"notes/hub.md","depth":1}}}`)

	assert.Nil(t, result["error"])
	rpcResult := result["result"].(map[string]any)
	content := rpcResult["content"].([]any)
	require.Len(t, content, 1)
	item := content[0].(map[string]any)
	assert.Equal(t, "text", item["type"])

	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(item["text"].(string)), &payload))
	assert.Equal(t, "notes/hub.md", payload["seed"])
	nodes := payload["nodes"].([]any)
	require.Len(t, nodes, 2)
	edges := payload["edges"].([]any)
	require.Len(t, edges, 1)
	edge := edges[0].(map[string]any)
	assert.Equal(t, "explicit", edge["type"])
	assert.InDelta(t, 1.0, edge["weight"], 0.001)
}

// TestMCPGraphExplicitZeroDepth guards the reason graphArgs.Depth is a
// *int rather than a plain int: an explicit {"depth":0} ("just the seed,
// no neighbors") must survive as 0, not get silently overwritten by the
// default depth of 2 the way omitting depth entirely does.
func TestMCPGraphExplicitZeroDepth(t *testing.T) {
	fi := &fakeIndexer{}
	srv := newTestServer(t, fi, "events")

	result := postMCP(t, srv.Addr(), `{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"riffle_graph","arguments":{"seed":"notes/hub.md","depth":0}}}`)

	assert.Nil(t, result["error"])
	assert.Equal(t, 0, fi.lastGraphDepth, "an explicit depth:0 must not be overwritten by the default")
}

func TestMCPGraphDefaultDepthWhenOmitted(t *testing.T) {
	fi := &fakeIndexer{}
	srv := newTestServer(t, fi, "events")

	result := postMCP(t, srv.Addr(), `{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"riffle_graph","arguments":{"seed":"notes/hub.md"}}}`)

	assert.Nil(t, result["error"])
	assert.Equal(t, 2, fi.lastGraphDepth, "omitting depth entirely should default to 2")
}

func TestMCPGraphMissingSeed(t *testing.T) {
	srv := newTestServer(t, &fakeIndexer{}, "events")
	result := postMCP(t, srv.Addr(), `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"riffle_graph","arguments":{}}}`)

	assert.NotNil(t, result["error"])
	rpcErr := result["error"].(map[string]any)
	assert.Contains(t, rpcErr["message"], "seed is required")
}

func TestMCPGraphPropagatesSubgraphError(t *testing.T) {
	fi := &fakeIndexer{graphErr: fmt.Errorf("note not found: nonexistent.md")}
	srv := newTestServer(t, fi, "events")
	result := postMCP(t, srv.Addr(), `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"riffle_graph","arguments":{"seed":"nonexistent.md"}}}`)

	assert.NotNil(t, result["error"])
	rpcErr := result["error"].(map[string]any)
	assert.Contains(t, rpcErr["message"], "note not found")
}

func TestMCPStatusTool(t *testing.T) {
	fi := &fakeIndexer{
		status: indexer.Status{
			Index:  "/vault/.riffle/index.bin",
			Notes:  42,
			Chunks: 130,
			SizeMB: 1.25,
			Ext:    []string{".md"},
			Model:  "bge-small-en-v1.5",
			Built:  "2026-05-02T10:00:00Z",
		},
	}
	srv := newTestServer(t, fi, "polling")

	result := postMCP(t, srv.Addr(), `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"riffle_status","arguments":{}}}`)

	assert.Nil(t, result["error"])
	rpcResult := result["result"].(map[string]any)
	content := rpcResult["content"].([]any)
	item := content[0].(map[string]any)

	var st map[string]any
	require.NoError(t, json.Unmarshal([]byte(item["text"].(string)), &st))
	// Same field names as `riffle status` (ADR-0005, review D2).
	assert.Equal(t, "/vault/.riffle/index.bin", st["index_path"])
	assert.Equal(t, float64(42), st["notes_count"])
	assert.Equal(t, float64(130), st["chunks_count"])
	assert.Equal(t, 1.25, st["index_size_mb"])
	assert.Equal(t, []any{".md"}, st["extensions"])
	assert.Equal(t, "bge-small-en-v1.5", st["embedding_model"])
	assert.Equal(t, "2026-05-02T10:00:00Z", st["last_built"])
	assert.Equal(t, "polling", st["mode"]) // mode comes from modeFunc, not Status struct
	for _, old := range []string{"index", "notes", "chunks", "size", "ext", "built"} {
		assert.NotContains(t, st, old, "MCP-only field name %q must be gone", old)
	}
}

func TestMCPUnknownTool(t *testing.T) {
	srv := newTestServer(t, &fakeIndexer{}, "events")
	result := postMCP(t, srv.Addr(), `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"no_such_tool","arguments":{}}}`)

	assert.NotNil(t, result["error"])
}

func TestMCPUnknownMethod(t *testing.T) {
	srv := newTestServer(t, &fakeIndexer{}, "events")
	result := postMCP(t, srv.Addr(), `{"jsonrpc":"2.0","id":7,"method":"no/such/method","params":{}}`)

	assert.NotNil(t, result["error"])
	rpcErr := result["error"].(map[string]any)
	assert.Equal(t, float64(-32601), rpcErr["code"])
}

func TestHealthWrongMethod(t *testing.T) {
	srv := newTestServer(t, &fakeIndexer{}, "events")

	resp, err := http.Post("http://"+srv.Addr()+"/health", "application/json", bytes.NewReader(nil))
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, 405, resp.StatusCode)
}
