package mcp

import (
	"context"
	"net/http"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// CHAOS-7873: a hosted 429 with a Retry-After reaches the MCP caller through a
// real tools/call as a rate_limit tool error whose text carries the retry hint.
func TestToolsCallRateLimitedCarriesRetryAfterHint(t *testing.T) {
	h := newDTHosted(t)
	h.catalog = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		dtRaw(w, http.StatusTooManyRequests, `{"schema_version":"error.v1","request_id":"req_server","error":{"code":"rate_limited","message":"Fixed hosted message","http_status":429,"retryable":true}}`)
	}
	boot := h.boot(t, dtAllTools...)
	cs, closeSession := connectedClient(t, boot)
	defer closeSession()

	result, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: toolDataCatalog, Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("tools/call: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected a tool error")
	}
	text := dtText(t, result)
	if !strings.HasPrefix(text, "rate_limit: ") {
		t.Fatalf("category = %q, want the rate_limit prefix", text)
	}
	if !strings.Contains(text, "retry_after=7s") {
		t.Fatalf("the error text lacks the retry hint retry_after=7s: %q", text)
	}
}
