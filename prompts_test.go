package mcp

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// fixtureCustomPrompts 提供最小 CustomPrompt 集合,覆盖「无参」与「带参数」两种场景。
func fixtureCustomPrompts() []CustomPrompt {
	return []CustomPrompt{
		{
			Prompt: &mcpsdk.Prompt{
				Name:        "greeting",
				Description: "通用问候提示词(无参)",
			},
			Handler: func(_ context.Context, _ *mcpsdk.GetPromptRequest) (*mcpsdk.GetPromptResult, error) {
				return &mcpsdk.GetPromptResult{
					Description: "问候消息",
					Messages: []*mcpsdk.PromptMessage{
						{
							Role: "user",
							Content: &mcpsdk.TextContent{
								Text: "你好，请问有什么可以帮助你？",
							},
						},
					},
				}, nil
			},
		},
		{
			Prompt: &mcpsdk.Prompt{
				Name:        "code_review",
				Description: "代码审查提示词(带参数)",
				Arguments: []*mcpsdk.PromptArgument{
					{
						Name:        "code",
						Description: "待审查的代码片段",
						Required:    true,
					},
					{
						Name:        "language",
						Description: "代码编程语言",
						Required:    false,
					},
				},
			},
			Handler: func(_ context.Context, req *mcpsdk.GetPromptRequest) (*mcpsdk.GetPromptResult, error) {
				var code, lang string
				if req.Params != nil && req.Params.Arguments != nil {
					code = req.Params.Arguments["code"]
					lang = req.Params.Arguments["language"]
				}
				if lang == "" {
					lang = "text"
				}
				text := fmt.Sprintf("请审查以下 %s 代码：\n%s", lang, code)
				return &mcpsdk.GetPromptResult{
					Description: "代码审查指导",
					Messages: []*mcpsdk.PromptMessage{
						{
							Role: "user",
							Content: &mcpsdk.TextContent{
								Text: text,
							},
						},
					},
				}, nil
			},
		},
	}
}

// promptNames 将 Prompt 切片提取为 map[string]bool 便于断言。
func promptNames(prompts []*mcpsdk.Prompt) map[string]bool {
	m := make(map[string]bool, len(prompts))
	for _, p := range prompts {
		m[p.Name] = true
	}
	return m
}

// getPromptText 从 GetPromptResult 提取首个 TextContent 的文本。
func getPromptText(r *mcpsdk.GetPromptResult) string {
	if r == nil {
		return ""
	}
	for _, msg := range r.Messages {
		if tc, ok := msg.Content.(*mcpsdk.TextContent); ok {
			return tc.Text
		}
	}
	return ""
}

// TestVisibleCustomPrompts 验证 CustomPromptFilter 的语义:
// nil -> 全量; 返回 nil -> 全量; 返回空切片 -> 空; 返回子集 -> 该子集。
func TestVisibleCustomPrompts(t *testing.T) {
	ctx := context.Background()
	all := fixtureCustomPrompts()

	// 1. nil filter: 原样全量返回(向后兼容默认)。
	if got := visibleCustomPrompts(ctx, nil, nil, "any", all); len(got) != len(all) {
		t.Fatalf("nil filter: got %d prompts, want %d", len(got), len(all))
	}

	// 2. 返回 nil: 视为全量(向后兼容)。
	keepNil := CustomPromptFilter(func(_ context.Context, _ any, _ string, _ []CustomPrompt) []CustomPrompt { return nil })
	if got := visibleCustomPrompts(ctx, keepNil, nil, "any", all); len(got) != len(all) {
		t.Fatalf("nil-return filter: got %d prompts, want %d", len(got), len(all))
	}

	// 3. 返回空切片: 全部不可见。
	keepNone := CustomPromptFilter(func(_ context.Context, _ any, _ string, _ []CustomPrompt) []CustomPrompt { return []CustomPrompt{} })
	if got := visibleCustomPrompts(ctx, keepNone, nil, "any", all); len(got) != 0 {
		t.Fatalf("empty-slice filter: got %d prompts, want 0", len(got))
	}

	// 4. 返回子集: 仅保留 greeting。
	keepGreeting := CustomPromptFilter(func(_ context.Context, _ any, _ string, in []CustomPrompt) []CustomPrompt {
		var out []CustomPrompt
		for _, cp := range in {
			if cp.Prompt.Name == "greeting" {
				out = append(out, cp)
			}
		}
		return out
	})
	got := visibleCustomPrompts(ctx, keepGreeting, nil, "any", all)
	if len(got) != 1 || got[0].Prompt.Name != "greeting" {
		t.Fatalf("subset filter: got %+v, want [greeting]", got)
	}

	// 5. 验证 context/user/token 正确传导。
	var capturedUser any
	var capturedToken string
	inspectFilter := CustomPromptFilter(func(_ context.Context, user any, token string, _ []CustomPrompt) []CustomPrompt {
		capturedUser = user
		capturedToken = token
		return nil
	})
	visibleCustomPrompts(ctx, inspectFilter, "adminUser", "token-xyz", all)
	if capturedUser != "adminUser" || capturedToken != "token-xyz" {
		t.Fatalf("captured user=%v, token=%v; want adminUser, token-xyz", capturedUser, capturedToken)
	}
}

// TestRegisterCustomPrompts 验证自定义 Prompt 被正确注册与执行(通过 in-memory client 的 prompts/list 和 prompts/get)。
func TestRegisterCustomPrompts(t *testing.T) {
	ctx := context.Background()
	s := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "test", Version: "1.0"}, nil)
	registerCustomPrompts(s, fixtureCustomPrompts())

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

	// 检查 prompts/list
	res, err := cs.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatalf("ListPrompts: %v", err)
	}
	names := promptNames(res.Prompts)
	for _, want := range []string{"greeting", "code_review"} {
		if !names[want] {
			t.Errorf("prompt %q not registered; registered: %v", want, names)
		}
	}

	// 检查 code_review 参数元数据
	var codeReviewPrompt *mcpsdk.Prompt
	for _, p := range res.Prompts {
		if p.Name == "code_review" {
			codeReviewPrompt = p
			break
		}
	}
	if codeReviewPrompt == nil {
		t.Fatalf("code_review prompt not found")
	}
	if len(codeReviewPrompt.Arguments) != 2 {
		t.Fatalf("code_review arguments count = %d, want 2", len(codeReviewPrompt.Arguments))
	}

	// 调用无参 prompt
	greetRes, err := cs.GetPrompt(ctx, &mcpsdk.GetPromptParams{Name: "greeting"})
	if err != nil {
		t.Fatalf("GetPrompt greeting: %v", err)
	}
	if got := getPromptText(greetRes); got != "你好，请问有什么可以帮助你？" {
		t.Errorf("greeting prompt text = %q, want %q", got, "你好，请问有什么可以帮助你？")
	}

	// 调用带参数 prompt
	reviewRes, err := cs.GetPrompt(ctx, &mcpsdk.GetPromptParams{
		Name: "code_review",
		Arguments: map[string]string{
			"code":     "func main() {}",
			"language": "golang",
		},
	})
	if err != nil {
		t.Fatalf("GetPrompt code_review: %v", err)
	}
	wantText := "请审查以下 golang 代码：\nfunc main() {}"
	if got := getPromptText(reviewRes); got != wantText {
		t.Errorf("code_review prompt text = %q, want %q", got, wantText)
	}
}

// TestServer_Instructions 验证通过 Config.Instructions 传递的全局提示词正确生效。
func TestServer_Instructions(t *testing.T) {
	ctx := context.Background()

	// 1. 配置 Instructions
	cfgWithInst := &Config{
		Name:         "test-instructions",
		Version:      "1.0",
		Instructions: "请始终使用中文回答，并优先使用代码示例。",
	}
	s := NewServer(cfgWithInst)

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

	initResult := cs.InitializeResult()
	if initResult == nil {
		t.Fatalf("cs.InitializeResult() is nil")
	}
	if initResult.Instructions != cfgWithInst.Instructions {
		t.Errorf("Instructions = %q, want %q", initResult.Instructions, cfgWithInst.Instructions)
	}

	// 2. 未配置 Instructions 时应为空字符串
	cfgEmpty := &Config{Name: "test-empty", Version: "1.0"}
	sEmpty := NewServer(cfgEmpty)
	cTransport2, sTransport2 := mcpsdk.NewInMemoryTransports()
	ss2, err := sEmpty.Connect(ctx, sTransport2, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer ss2.Close()

	client2 := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client-2"}, nil)
	cs2, err := client2.Connect(ctx, cTransport2, nil)
	if err != nil {
		t.Fatalf("client2 connect: %v", err)
	}
	defer cs2.Close()

	if cs2.InitializeResult().Instructions != "" {
		t.Errorf("expected empty instructions, got %q", cs2.InitializeResult().Instructions)
	}
}

// TestHTTPHandler_CustomPromptVisibility 验证按 token 裁剪自定义 Prompt 可见性:
// 不同 token 的 session 看到不同子集; 被藏 Prompt 调用返回错误(unknown prompt)。
func TestHTTPHandler_CustomPromptVisibility(t *testing.T) {
	// admin 全开(nil); 其他 token 只能看 greeting。
	filter := CustomPromptFilter(func(_ context.Context, _ any, token string, all []CustomPrompt) []CustomPrompt {
		if token == "admin" {
			return nil
		}
		var out []CustomPrompt
		for _, cp := range all {
			if cp.Prompt.Name == "greeting" {
				out = append(out, cp)
			}
		}
		return out
	})

	alwaysOK := func(ctx context.Context, _ string) (any, context.Context, error) { return nil, ctx, nil }
	cfg := &Config{
		Name:               "test-prompts-http",
		Version:            "1.0",
		BackendURL:         "http://example.test",
		TokenValidator:     alwaysOK,
		CustomPrompts:      fixtureCustomPrompts(),
		CustomPromptFilter: filter,
	}
	srv := httptest.NewServer(HTTPHandler(cfg))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// admin 看到 2 个自定义 Prompt。
	adminCS := connectMCP(t, ctx, srv.URL, "admin")
	res, err := adminCS.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatalf("admin ListPrompts: %v", err)
	}
	if len(res.Prompts) != 2 {
		t.Fatalf("admin sees %d custom prompts, want 2 (%v)", len(res.Prompts), promptNames(res.Prompts))
	}

	// 普通用户只看到 greeting。
	userCS := connectMCP(t, ctx, srv.URL, "user")
	res, err = userCS.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatalf("user ListPrompts: %v", err)
	}
	names := promptNames(res.Prompts)
	if len(res.Prompts) != 1 || !names["greeting"] {
		t.Fatalf("user sees %v, want only greeting", names)
	}
	if names["code_review"] {
		t.Errorf("user should NOT see code_review")
	}

	// 普通用户可以正常调用可见的 greeting。
	greetRes, err := userCS.GetPrompt(ctx, &mcpsdk.GetPromptParams{Name: "greeting"})
	if err != nil {
		t.Fatalf("user GetPrompt greeting: %v", err)
	}
	if txt := getPromptText(greetRes); txt != "你好，请问有什么可以帮助你？" {
		t.Errorf("user greeting text = %q", txt)
	}

	// 被藏 Prompt code_review 对普通用户调用应失败(unknown prompt)。
	if _, err := userCS.GetPrompt(ctx, &mcpsdk.GetPromptParams{Name: "code_review"}); err == nil {
		t.Errorf("calling hidden custom prompt should fail, got nil error")
	}
}

// TestAllFeaturesCoexist 验证 Instructions、生成工具、自定义工具、自定义 Prompt 在同一会话中共存、互不干扰。
func TestAllFeaturesCoexist(t *testing.T) {
	alwaysOK := func(ctx context.Context, _ string) (any, context.Context, error) { return nil, ctx, nil }
	cfg := &Config{
		Name:           "test-coexist",
		Version:        "1.0",
		Instructions:   "全局指令测试",
		BackendURL:     "http://example.test",
		TokenValidator: alwaysOK,
		ToolsSpec:      fixtureTools(),         // 2 个生成工具
		CustomTools:    fixtureCustomTools(),   // 2 个自定义工具
		CustomPrompts:  fixtureCustomPrompts(), // 2 个自定义 Prompt
	}
	srv := httptest.NewServer(HTTPHandler(cfg))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cs := connectMCP(t, ctx, srv.URL, "any-token")

	// 1. 验证 Instructions
	if cs.InitializeResult().Instructions != "全局指令测试" {
		t.Errorf("Instructions = %q, want %q", cs.InitializeResult().Instructions, "全局指令测试")
	}

	// 2. 验证 Tools (4个)
	toolRes, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	tNames := toolNames(toolRes.Tools)
	if len(toolRes.Tools) != 4 {
		t.Errorf("total tools = %d, want 4 (%v)", len(toolRes.Tools), tNames)
	}

	// 3. 验证 Prompts (2个)
	promptRes, err := cs.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatalf("ListPrompts: %v", err)
	}
	pNames := promptNames(promptRes.Prompts)
	if len(promptRes.Prompts) != 2 {
		t.Errorf("total prompts = %d, want 2 (%v)", len(promptRes.Prompts), pNames)
	}

	// 4. 调用自定义工具
	callRes, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "echo", Arguments: map[string]any{"text": "coexist-ok"}})
	if err != nil {
		t.Fatalf("CallTool echo: %v", err)
	}
	if got := callToolText(callRes); got != "coexist-ok" {
		t.Errorf("call echo got %q, want coexist-ok", got)
	}

	// 5. 调用自定义 Prompt
	pRes, err := cs.GetPrompt(ctx, &mcpsdk.GetPromptParams{
		Name:      "code_review",
		Arguments: map[string]string{"code": "fmt.Println()", "language": "go"},
	})
	if err != nil {
		t.Fatalf("GetPrompt code_review: %v", err)
	}
	if got := getPromptText(pRes); got != "请审查以下 go 代码：\nfmt.Println()" {
		t.Errorf("prompt text = %q", got)
	}
}
