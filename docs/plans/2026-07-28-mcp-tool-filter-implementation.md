# MCP 工具可见性过滤 Implementation Plan

> **For Claude:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal:** 让 MCP 网关支持按客户端 Bearer token 裁剪 `tools/list` 可见工具集(per-session 隔离),真权限仍由后端 casbin 兜底。

**Architecture:** 在 `Config` 新增 `ToolFilter` 钩子(由调用方实现);`HTTPHandler` 的 `getServer` 回调在新 session 建立时调用钩子,据 token 过滤出可见子集,为该 session 构建一个只注册可见工具的 server。go-sdk 的 `getServer` 仅在新 session 触发一次,故无需每请求重算。

**Tech Stack:** Go 1.26、`github.com/modelcontextprotocol/go-sdk v1.6.1`、标准 `net/http`+`httptest`。

**设计依据:** 见 `docs/plans/2026-07-28-mcp-tool-filter-design.md`。

---

## 关键 API 速查(已核查 SDK v1.6.1)

- 服务端:`mcpsdk.NewStreamableHTTPHandler(getServer func(*http.Request) *mcpsdk.Server, opts)` —— `getServer` 仅在**新 session 建立**时调用一次(`streamable.go:400`)。
- 工具注册:`s.AddTool(*mcpsdk.Tool, mcpsdk.ToolHandler)`(本项目已封装为 `registerGeneratedTools`)。
- 客户端(测试用):`&mcpsdk.StreamableClientTransport{Endpoint, HTTPClient, DisableStandaloneSSE}` + `client.Connect(ctx, transport, nil)`。
- `cs.ListTools(ctx, nil) → *ListToolsResult`(字段 `.Tools []*mcpsdk.Tool`)。
- `cs.CallTool(ctx, &mcpsdk.CallToolParams{Name, Arguments}) → (*CallToolResult, error)`。
- 被「藏掉」(未注册到该 server)的工具,callTool 返回 `jsonrpc.Error`(unknown tool)→ 客户端 `CallTool` 返回非 nil error。
- 注入 Bearer:无内置 header 字段,用自定义 `http.Client` + `RoundTripper` 给每个请求加 `Authorization`。

**测试约定(沿用现有风格):**
- `fixtureTools()`(已在 `server_test.go`)返回 `products_list`、`products_get` 两个 tool。
- `withBackend(t, handler)`(已在 `forward_test.go`)起 httptest 后端。
- 断言用 `t.Fatalf` / `t.Errorf`,无第三方断言库。
- package 为 `mcp`(根目录),测试命令在仓库根执行 `go test -run <Name> -v .`。

---

## Task 1: `ToolFilter` 钩子类型 + `visibleTools` 纯函数

**Files:**
- Modify: `config.go`(加 `ToolFilter` 类型 + `Config.ToolFilter` 字段)
- Modify: `tools_register.go`(加 `visibleTools` 纯函数)
- Create: `filter_test.go`(单元测试)

**Step 1: 写失败测试** — 创建 `filter_test.go`:

```go
package mcp

import (
	"context"
	"testing"
)

// TestVisibleTools 验证 ToolFilter 的 nil/空/子集 语义。
func TestVisibleTools(t *testing.T) {
	all := fixtureTools() // products_list, products_get

	t.Run("nil filter returns all", func(t *testing.T) {
		got := visibleTools(context.Background(), nil, "tok", all)
		if len(got) != len(all) {
			t.Fatalf("nil filter: got %d tools, want %d", len(got), len(all))
		}
	})

	t.Run("filter returning nil returns all", func(t *testing.T) {
		f := ToolFilter(func(_ context.Context, _ string, _ []ToolSpec) []ToolSpec { return nil })
		got := visibleTools(context.Background(), f, "tok", all)
		if len(got) != len(all) {
			t.Fatalf("nil-returning filter: got %d tools, want %d", len(got), len(all))
		}
	})

	t.Run("filter returning empty hides all", func(t *testing.T) {
		f := ToolFilter(func(_ context.Context, _ string, _ []ToolSpec) []ToolSpec { return []ToolSpec{} })
		got := visibleTools(context.Background(), f, "tok", all)
		if len(got) != 0 {
			t.Fatalf("empty-returning filter: got %d tools, want 0", len(got))
		}
	})

	t.Run("filter returns subset with params intact", func(t *testing.T) {
		f := ToolFilter(func(_ context.Context, _ string, a []ToolSpec) []ToolSpec { return []ToolSpec{a[0]} })
		got := visibleTools(context.Background(), f, "tok", all)
		if len(got) != 1 || got[0].Name != all[0].Name {
			t.Fatalf("subset filter: got %+v, want [%s]", got, all[0].Name)
		}
		if len(got[0].Params) != len(all[0].Params) {
			t.Errorf("subset tool params lost: got %d, want %d", len(got[0].Params), len(all[0].Params))
		}
	})
}
```

**Step 2: 跑测试验证失败**

Run: `go test -run TestVisibleTools -v .`
Expected: FAIL / 编译错误 — `undefined: ToolFilter` / `undefined: visibleTools`。

**Step 3: 写最小实现**

`config.go` —— 在 `Config` 结构体后新增 `ToolFilter` 类型,并给 `Config` 加字段:

```go
// ToolFilter 由调用方实现:给定 token 与全量工具表,返回该 token 可见的子集。
// 返回 nil  = 全部可见(向后兼容,默认行为)。
// 返回空切片 = 全部不可见。
// 仅裁剪 tools/list 的可见性;真正的调用鉴权仍由后端 casbin 承担(MCP 层不做业务鉴权)。
type ToolFilter func(ctx context.Context, token string, all []ToolSpec) []ToolSpec
```

```go
type Config struct {
	Name           string
	Version        string
	BackendURL     string
	TokenValidator TokenValidator
	ToolsSpec      []ToolSpec
	// ToolFilter 可选:按 token 过滤对外暴露的工具。nil 时全量暴露(默认行为,向后兼容)。
	// 由调用方实现:MCP 层不预设角色/token/黑名单任何规则模型。
	ToolFilter ToolFilter
}
```

`tools_register.go` —— 在 `registerGeneratedTools` 之前新增纯函数:

```go
// visibleTools 应用 ToolFilter,返回最终要注册到 server 的工具集。
// f 为 nil 或返回 nil 时原样返回 all(全量,向后兼容);返回空切片则全部不可见。
// 抽成纯函数(不依赖 mcpsdk.Server)便于独立测试。
func visibleTools(ctx context.Context, f ToolFilter, token string, all []ToolSpec) []ToolSpec {
	if f == nil {
		return all
	}
	if got := f(ctx, token, all); got != nil {
		return got
	}
	return all
}
```

**Step 4: 跑测试验证通过**

Run: `go test -run TestVisibleTools -v .`
Expected: PASS(ok,4 个子测试)。

**Step 5: 回归 + 提交**

Run: `go test ./...`(确认未破坏现有测试)
Expected: PASS。

```bash
git add config.go tools_register.go filter_test.go
git commit -m "$(cat <<'EOF'
feat(mcp): 加 ToolFilter 钩子与 visibleTools 过滤纯函数

为按 token 裁剪可见工具集做铺垫:Config 新增可选 ToolFilter 钩子
(由调用方实现),并抽出 visibleTools 纯函数承载 nil/空/子集语义。
nil 时行为与现状完全一致(向后兼容)。

Co-Authored-By: Claude <noreply@anthropic.com>
EOF
)"
```

---

## Task 2: 抽 `newServerWithTools`(无行为变化的重构)

**Files:**
- Modify: `server.go`(把 `NewServer` 的构建+注册逻辑抽成 `newServerWithTools(config, specs)`)

**Step 1: 重构** — 编辑 `server.go`,把现有 `NewServer` 改为复用新抽出的 `newServerWithTools`:

```go
// NewServer 构建注册了全部 ToolsSpec 的 MCP server(供「不过滤」路径与测试使用)。
func NewServer(config *Config) *mcpsdk.Server {
	return newServerWithTools(config, config.ToolsSpec)
}

// newServerWithTools 构建一个注册了指定工具子集的 server。
// HTTPHandler 的 getServer 回调按 token 过滤出可见子集后调用本函数,
// 为每个新 session 构建独立的 server(注册集由参数决定)。
func newServerWithTools(config *Config, specs []ToolSpec) *mcpsdk.Server {
	s := mcpsdk.NewServer(&mcpsdk.Implementation{
		Name:    config.Name,
		Version: config.Version,
	}, nil)
	registerGeneratedTools(s, config.BackendURL, specs)
	return s
}
```

**Step 2: 跑回归验证行为不变**

Run: `go test -run TestRegisterGeneratedTools -v .`
Expected: PASS(原有反射 tools/list 的测试仍通过,证明重构未改变行为)。

Run: `go build ./...`
Expected: 编译通过。

**Step 3: 提交**

```bash
git add server.go
git commit -m "$(cat <<'EOF'
refactor(mcp): 抽 newServerWithTools 复用 server 构建+注册逻辑

为下一步 HTTPHandler 按 token 构建不同工具子集的 server 做准备。
NewServer 行为不变(注册全部 ToolsSpec),纯重构。

Co-Authored-By: Claude <noreply@anthropic.com>
EOF
)"
```

---

## Task 3: `HTTPHandler` 按 token per-session 裁剪可见工具集

**Files:**
- Modify: `server.go`(改造 `HTTPHandler` 的 `getServer` 回调)
- Create: `visibility_test.go`(per-session 隔离集成测)

**Step 1: 写失败测试** — 创建 `visibility_test.go`:

```go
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
	filter := ToolFilter(func(_ context.Context, token string, all []ToolSpec) []ToolSpec {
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

	alwaysOK := func(_ context.Context, _ string) error { return nil }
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
```

**Step 2: 跑测试验证失败**

Run: `go test -run TestHTTPHandler_PerClientVisibility -v .`
Expected: FAIL —— admin 与 user 都看到 2 个工具(HTTPHandler 当前无过滤,全量注册)。

**Step 3: 改造 `HTTPHandler`** — 编辑 `server.go`,把回调从「忽略 request 返回全量 server」改为「按 token 过滤」:

```go
// HTTPHandler 返回套好一刀切鉴权的 MCP HTTP handler(Streamable HTTP),供 http 层挂载到 /mcp。
// 新 session 建立时(getServer 回调)据 token 调用 ToolFilter 裁剪可见工具集,
// 为该 session 构建只注册可见子集的 server;真权限仍由后端 casbin 承担。
func HTTPHandler(config *Config) http.Handler {
	h := mcpsdk.NewStreamableHTTPHandler(func(r *http.Request) *mcpsdk.Server {
		specs := config.ToolsSpec
		if config.ToolFilter != nil {
			token := tokenFromContext(r.Context()) // requireToken 已注入,白拿
			specs = visibleTools(r.Context(), config.ToolFilter, token, config.ToolsSpec)
		}
		return newServerWithTools(config, specs)
	}, nil)

	return requireToken(config.TokenValidator, h)
}
```

**Step 4: 跑测试验证通过**

Run: `go test -run TestHTTPHandler_PerClientVisibility -v .`
Expected: PASS。

**Step 5: 全量回归 + 提交**

Run: `go test ./...`
Expected: PASS(含原有 `TestRegisterGeneratedTools`、`TestRequireToken`、`TestForward_*`)。

```bash
git add server.go visibility_test.go
git commit -m "$(cat <<'EOF'
feat(mcp): HTTPHandler 按 token per-session 裁剪可见工具集

getServer 回调在新 session 建立时调用 ToolFilter,据 token 过滤出
可见子集并构建独立 server。不同客户端看到不同工具;被藏工具在该
session 既不可见也不可调用。ToolFilter==nil 时行为不变(向后兼容)。

Co-Authored-By: Claude <noreply@anthropic.com>
EOF
)"
```

---

## 完成标准

- `go test ./...` 全绿,含新增 `TestVisibleTools`、`TestHTTPHandler_PerClientVisibility` 与原有全部测试。
- `go build ./...` 通过。
- `ToolFilter == nil` 时与改造前行为逐字节一致(向后兼容)。
- 三次提交各自独立、可回滚,符合 TDD(测试先于/伴随实现)。

## 备注 / 已知风险

- `DisableStandaloneSSE: true` 用于简化测试(避免起 SSE GET);若 Step 4 因此卡住,移除该字段并确认 server 的 GET(`/mcp`,被 gin `Any` 覆盖)能正常返回 SSE 流。
- 本设计**不**做 MCP 层调用拦截(hard);若未来需要,再单独设计,不在此扩。
