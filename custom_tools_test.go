package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// fixtureCustomTools 是一组最小 CustomTool,覆盖「不经后端透传」的本地逻辑。
// 第一个返回当前时间(无参),第二个回显参数(一个 string 参数)。
func fixtureCustomTools() []CustomTool {
	return []CustomTool{
		{
			Tool: &mcpsdk.Tool{
				Name:        "now",
				Description: "返回当前本地时间(RFC3339)",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			},
			Handler: func(_ context.Context, _ *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
				// 故意直接返回本地计算结果,不经 forward/callBackend,证明自定义工具不转发到后端。
				return textResult(time.Now().Format(time.RFC3339)), nil
			},
		},
		{
			Tool: &mcpsdk.Tool{
				Name:        "echo",
				Description: "原样回显输入文本",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"text": map[string]any{"type": "string", "description": "待回显文本"},
					},
					"required": []string{"text"},
				},
			},
			Handler: func(_ context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
				var args struct {
					Text string `json:"text"`
				}
				if req.Params != nil && len(req.Params.Arguments) > 0 {
					_ = json.Unmarshal(req.Params.Arguments, &args)
				}
				return textResult(args.Text), nil
			},
		},
	}
}

// TestVisibleCustomTools 验证 CustomToolFilter 的语义:
// nil -> 全量;返回空切片 -> 空;返回子集 -> 该子集。
func TestVisibleCustomTools(t *testing.T) {
	ctx := context.Background()
	all := fixtureCustomTools()

	// nil filter:原样全量返回(向后兼容)。
	if got := visibleCustomTools(ctx, nil, nil, "any", all); len(got) != len(all) {
		t.Fatalf("nil filter: got %d tools, want %d", len(got), len(all))
	}

	// 返回 nil:视为全量(向后兼容)。
	keepNil := CustomToolFilter(func(_ context.Context, _ any, _ string, _ []CustomTool) []CustomTool { return nil })
	if got := visibleCustomTools(ctx, keepNil, nil, "any", all); len(got) != len(all) {
		t.Fatalf("nil-return filter: got %d tools, want %d", len(got), len(all))
	}

	// 返回空切片:全部不可见。
	keepNone := CustomToolFilter(func(_ context.Context, _ any, _ string, _ []CustomTool) []CustomTool { return []CustomTool{} })
	if got := visibleCustomTools(ctx, keepNone, nil, "any", all); len(got) != 0 {
		t.Fatalf("empty-slice filter: got %d tools, want 0", len(got))
	}

	// 返回子集:仅保留 now。
	keepNow := CustomToolFilter(func(_ context.Context, _ any, _ string, in []CustomTool) []CustomTool {
		var out []CustomTool
		for _, ct := range in {
			if ct.Tool.Name == "now" {
				out = append(out, ct)
			}
		}
		return out
	})
	got := visibleCustomTools(ctx, keepNow, nil, "any", all)
	if len(got) != 1 || got[0].Tool.Name != "now" {
		t.Fatalf("subset filter: got %+v, want [now]", got)
	}
}

// TestRegisterCustomTools 验证自定义工具被正确注册(通过 in-memory client 的 tools/list 反射)。
func TestRegisterCustomTools(t *testing.T) {
	ctx := context.Background()
	s := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "test", Version: "1.0"}, nil)
	registerCustomTools(s, fixtureCustomTools())

	cTransport, sTransport := mcpsdk.NewInMemoryTransports()
	ss, err := s.Connect(ctx, sTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer ss.Close()

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client"}, nil)
	cs, err := client.Connect(ctx, cTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := toolNames(res.Tools)
	for _, want := range []string{"now", "echo"} {
		if !names[want] {
			t.Errorf("tool %q not registered; registered: %v", want, names)
		}
	}
	for _, tool := range res.Tools {
		if tool.Description == "" {
			t.Errorf("tool %q missing description", tool.Name)
		}
	}

	// 调用 echo 验证 handler 执行且不经后端:返回值应等于入参。
	callRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Name:      "echo",
		Arguments: map[string]any{"text": "hello-mcp"},
	})
	if err != nil {
		t.Fatalf("CallTool echo: %v", err)
	}
	if got := callToolText(callRes); got != "hello-mcp" {
		t.Errorf("echo result = %q, want %q", got, "hello-mcp")
	}
}

// TestHTTPHandler_CustomToolVisibility 验证按 token 裁剪自定义工具可见性:
// 不同 token 的 session 看到不同子集;被藏工具 call 返回错误(unknown tool)。
func TestHTTPHandler_CustomToolVisibility(t *testing.T) {
	// admin 全开(nil);其他 token 只能看 now。
	filter := CustomToolFilter(func(_ context.Context, _ any, token string, all []CustomTool) []CustomTool {
		if token == "admin" {
			return nil
		}
		var out []CustomTool
		for _, ct := range all {
			if ct.Tool.Name == "now" {
				out = append(out, ct)
			}
		}
		return out
	})

	alwaysOK := func(ctx context.Context, _ string) (any, context.Context, error) { return nil, ctx, nil }
	cfg := &Config{
		Name:             "test",
		Version:          "1.0",
		BackendURL:       "http://example.test",
		TokenValidator:   alwaysOK,
		CustomTools:      fixtureCustomTools(),
		CustomToolFilter: filter,
	}
	srv := httptest.NewServer(HTTPHandler(cfg))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// admin 看到 2 个自定义工具。
	adminCS := connectMCP(t, ctx, srv.URL, "admin")
	res, err := adminCS.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("admin ListTools: %v", err)
	}
	if len(res.Tools) != 2 {
		t.Fatalf("admin sees %d custom tools, want 2 (%v)", len(res.Tools), toolNames(res.Tools))
	}

	// 普通用户只看到 now。
	userCS := connectMCP(t, ctx, srv.URL, "user")
	res, err = userCS.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("user ListTools: %v", err)
	}
	names := toolNames(res.Tools)
	if len(res.Tools) != 1 || !names["now"] {
		t.Fatalf("user sees %v, want only now", names)
	}
	if names["echo"] {
		t.Errorf("user should NOT see echo")
	}

	// 被藏工具 echo 对普通用户 call 应失败(unknown tool)。
	if _, err := userCS.CallTool(ctx, &mcpsdk.CallToolParams{Name: "echo"}); err == nil {
		t.Errorf("calling hidden custom tool should fail, got nil error")
	}
}

// TestCustomToolsCoexist 验证生成工具与自定义工具在同一 session 并存、互不干扰。
func TestCustomToolsCoexist(t *testing.T) {
	alwaysOK := func(ctx context.Context, _ string) (any, context.Context, error) { return nil, ctx, nil }
	cfg := &Config{
		Name:           "test",
		Version:        "1.0",
		BackendURL:     "http://example.test",
		TokenValidator: alwaysOK,
		ToolsSpec:      fixtureTools(),       // 生成工具:products_list / products_get
		CustomTools:    fixtureCustomTools(), // 自定义工具:now / echo
	}
	srv := httptest.NewServer(HTTPHandler(cfg))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cs := connectMCP(t, ctx, srv.URL, "any")
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := toolNames(res.Tools)
	for _, want := range []string{"products_list", "products_get", "now", "echo"} {
		if !names[want] {
			t.Errorf("tool %q not registered; registered: %v", want, names)
		}
	}
	if len(res.Tools) != 4 {
		t.Errorf("total tools = %d, want 4 (%v)", len(res.Tools), names)
	}

	// 调用自定义工具 now:不经后端,应返回非空时间串。
	nowRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "now"})
	if err != nil {
		t.Fatalf("CallTool now: %v", err)
	}
	if txt := callToolText(nowRes); txt == "" {
		t.Errorf("now returned empty text")
	}
}

// callToolText 从 CallToolResult 中取出首个 TextContent 的文本,便于断言。
func callToolText(r *mcpsdk.CallToolResult) string {
	if r == nil {
		return ""
	}
	for _, c := range r.Content {
		if tc, ok := c.(*mcpsdk.TextContent); ok {
			return tc.Text
		}
	}
	return ""
}
