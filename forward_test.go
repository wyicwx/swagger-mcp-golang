package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"app/internal/app"

	"github.com/zhangpanda/gomcp"
)

// withBackend 启动一个返回给定 utils.response JSON 的 httptest 后端，
// 并把 MCPBackendURL 指向它，返回其引用以便断言收到的请求。
func withBackend(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	prev := app.Config.Server.MCPBackendURL
	app.Config.Server.MCPBackendURL = srv.URL
	t.Cleanup(func() {
		srv.Close()
		app.Config.Server.MCPBackendURL = prev
	})
	return srv
}

// TestForward_ForwardsTokenAndPath 验证 forward 将 token 作为 Authorization: Bearer 透传，
// 访问正确的 /api/v1/* 路径，并在后端成功时回传 data。
func TestForward_ForwardsTokenAndPath(t *testing.T) {
	var gotAuth, gotPath string
	withBackend(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"code":    "",
			"message": "OK",
			"data":    []map[string]any{{"id": 1, "name": "Widget"}},
		})
	})

	res, err := forward(context.Background(), "sk_live_test", http.MethodGet, "/api/v1/products", "page=1&page_size=20", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success result, got error: %s", textOf(res))
	}
	if gotAuth != "Bearer sk_live_test" {
		t.Errorf("Authorization header = %q, want %q", gotAuth, "Bearer sk_live_test")
	}
	if gotPath != "/api/v1/products" {
		t.Errorf("path = %q, want %q", gotPath, "/api/v1/products")
	}
}

// TestForward_BackendError 验证后端 success==false 时返回 isError 结果。
func TestForward_BackendError(t *testing.T) {
	withBackend(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": false,
			"code":    "FORBIDDEN",
			"message": "no permission",
		})
	})

	res, err := forward(context.Background(), "sk_live_test", http.MethodGet, "/api/v1/products", "", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected isError result for backend failure, got success: %s", textOf(res))
	}
	if body := textOf(res); body == "" {
		t.Errorf("expected non-empty error message")
	}
}

// TestForward_PostBody 验证 POST 请求体被正确序列化并带 Content-Type。
func TestForward_PostBody(t *testing.T) {
	var gotCT string
	var gotBody map[string]any
	withBackend(t, func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"id": 9}})
	})

	res, err := forward(context.Background(), "sk_live_test", http.MethodPost, "/api/v1/products", "",
		map[string]any{"name": "Gadget", "price": 12.5})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success, got error: %s", textOf(res))
	}
	if gotCT != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", gotCT)
	}
	if gotBody["name"] != "Gadget" {
		t.Errorf("body name = %v, want Gadget", gotBody["name"])
	}
}

// textOf 提取 CallToolResult 第一个文本内容块，便于断言。
func textOf(res *gomcp.CallToolResult) string {
	if res == nil || len(res.Content) == 0 {
		return ""
	}
	return res.Content[0].Text
}
