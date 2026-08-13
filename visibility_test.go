package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// bearerRoundTripper 给每个请求注入 Authorization: Bearer <token>,
// 让 StreamableClientTransport 的握手与后续请求都通过 requireToken 一刀切鉴权。
type bearerRoundTripper struct {
	token string
	base  http.RoundTripper
}

func (r bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+r.token)
	return r.base.RoundTrip(req)
}

func bearerClient(token string) *http.Client {
	return &http.Client{Transport: bearerRoundTripper{token: token, base: http.DefaultTransport}}
}

// connectMCP 用给定 token 连到 HTTPHandler,返回已 initialize 的会话。
func connectMCP(t *testing.T, ctx context.Context, url, token string) *mcpsdk.ClientSession {
	t.Helper()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client"}, nil)
	cs, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint:             url,
		HTTPClient:           bearerClient(token),
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("client connect with token %q: %v", token, err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func toolNames(tools []*mcpsdk.Tool) map[string]bool {
	m := make(map[string]bool, len(tools))
	for _, t := range tools {
		m[t.Name] = true
	}
	return m
}

// TestHTTPHandler_PerClientVisibility 验证按 token 裁剪可见工具集:
// 不同 token 的 session 看到不同子集;被藏工具 call 返回 unknown tool 错误。
func TestHTTPHandler_PerClientVisibility(t *testing.T) {
	// token "admin" 全开(nil);其他 token 只能看 products_get。
	filter := ToolFilter(func(_ context.Context, _ any, token string, all []ToolSpec) []ToolSpec {
		if token == "admin" {
			return nil
		}
		var out []ToolSpec
		for _, ts := range all {
			if ts.Name == "products_get" {
				out = append(out, ts)
			}
		}
		return out
	})

	alwaysOK := func(ctx context.Context, _ string) (any, context.Context, error) { return nil, ctx, nil }
	cfg := &Config{
		Name:           "test",
		Version:        "1.0",
		BackendURL:     "http://example.test",
		TokenValidator: alwaysOK,
		ToolsSpec:      fixtureTools(),
		ToolFilter:     filter,
	}
	srv := httptest.NewServer(HTTPHandler(cfg))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// admin 看到 2 个工具。
	adminCS := connectMCP(t, ctx, srv.URL, "admin")
	res, err := adminCS.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("admin ListTools: %v", err)
	}
	if len(res.Tools) != 2 {
		t.Fatalf("admin sees %d tools, want 2 (%v)", len(res.Tools), toolNames(res.Tools))
	}

	// 普通用户只看到 products_get。
	userCS := connectMCP(t, ctx, srv.URL, "user")
	res, err = userCS.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("user ListTools: %v", err)
	}
	names := toolNames(res.Tools)
	if len(res.Tools) != 1 || !names["products_get"] {
		t.Fatalf("user sees %v, want only products_get", names)
	}
	if names["products_list"] {
		t.Errorf("user should NOT see products_list")
	}

	// 被藏工具 products_list 对普通用户 call 应失败(unknown tool)。
	if _, err := userCS.CallTool(ctx, &mcpsdk.CallToolParams{Name: "products_list"}); err == nil {
		t.Errorf("calling hidden tool should fail, got nil error")
	}
}
