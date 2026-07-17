package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/allank/riffle/internal/indexer"
	"github.com/allank/riffle/internal/mcpserver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStdioServer(t *testing.T) {
	fi := &fakeIndexer{
		results: []indexer.QueryResult{
			{Path: "security/oauth2", Score: 0.91},
		},
		status: indexer.Status{
			Notes: 12,
		},
	}

	srv := mcpserver.NewStdio("/vault", fi, func() string { return "events" })

	// Multiple requests separated by newlines or valid consecutive JSONs
	input := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"riffle_query","arguments":{"q":"OAuth token","top":5}}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"riffle_status","arguments":{}}}
{"jsonrpc":"2.0","id":5,"method":"unknown_method","params":{}}
`

	inBuf := strings.NewReader(input)
	var outBuf bytes.Buffer

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	err := srv.Serve(ctx, inBuf, &outBuf)
	require.NoError(t, err)

	// Now decode and verify responses
	dec := json.NewDecoder(&outBuf)

	// Response 1: initialize
	var resp1 map[string]any
	require.NoError(t, dec.Decode(&resp1))
	assert.Equal(t, "2.0", resp1["jsonrpc"])
	assert.Equal(t, float64(1), resp1["id"])
	rpcResult := resp1["result"].(map[string]any)
	assert.Equal(t, "2024-11-05", rpcResult["protocolVersion"])

	// Response 2: notifications/initialized expects NO response

	// Response 3: tools/list
	var resp3 map[string]any
	require.NoError(t, dec.Decode(&resp3))
	assert.Equal(t, float64(2), resp3["id"])
	toolsResult := resp3["result"].(map[string]any)
	tools := toolsResult["tools"].([]any)
	assert.Len(t, tools, 2)

	// Response 4: riffle_query
	var resp4 map[string]any
	require.NoError(t, dec.Decode(&resp4))
	assert.Equal(t, float64(3), resp4["id"])
	queryResult := resp4["result"].(map[string]any)
	content := queryResult["content"].([]any)
	require.Len(t, content, 1)
	item := content[0].(map[string]any)
	assert.Equal(t, "text", item["type"])
	var queryResults []indexer.QueryResult
	require.NoError(t, json.Unmarshal([]byte(item["text"].(string)), &queryResults))
	require.Len(t, queryResults, 1)
	assert.Equal(t, "security/oauth2", queryResults[0].Path)

	// Response 5: riffle_status
	var resp5 map[string]any
	require.NoError(t, dec.Decode(&resp5))
	assert.Equal(t, float64(4), resp5["id"])
	statusResult := resp5["result"].(map[string]any)
	statusContent := statusResult["content"].([]any)
	item = statusContent[0].(map[string]any)
	var st map[string]any
	require.NoError(t, json.Unmarshal([]byte(item["text"].(string)), &st))
	assert.Equal(t, float64(12), st["notes"])
	assert.Equal(t, "events", st["mode"])

	// Response 6: unknown_method
	var resp6 map[string]any
	require.NoError(t, dec.Decode(&resp6))
	assert.Equal(t, float64(5), resp6["id"])
	assert.NotNil(t, resp6["error"])
	rpcErr := resp6["error"].(map[string]any)
	assert.Equal(t, float64(-32601), rpcErr["code"])
}
