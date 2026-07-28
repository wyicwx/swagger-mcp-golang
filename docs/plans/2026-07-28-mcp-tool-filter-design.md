# MCP 工具可见性过滤设计

> 状态:已设计,待实现
> 日期:2026-07-28

## 背景与目标

`swagger-mcp-golang` 当前把 `GeneratedTools` 全量注册到 MCP server(`tools_register.go:36-44` 的 `registerGeneratedTools` 无差别遍历),MCP 层不感知「谁该看到哪些工具」。所有持有有效 Bearer token 的客户端看到的工具列表完全相同。

本设计的目标:**支持按客户端(API Key)裁剪可见工具集**,主要动机是「按客户端隔离」——让不同客户端在 `tools/list` 中看到不同的工具子集,保持 LLM 工具列表干净、减少信息泄露。

## 核心设计决策

讨论中确立了三个互锁决策:

1. **仅裁剪可见性(soft)** —— MCP 层只决定 `tools/list` 给 LLM 看哪些工具;「能不能调用」仍完全由后端 casbin 判定。不破坏现有「MCP 层不做业务鉴权」原则(`server.go` / `config.go` / `forward.go` 注释反复声明)。后端 casbin 始终是唯一权限真相源与兜底安全边界。

2. **MCP 层配置驱动** —— 规则不依赖后端运行时,契合本项目「声明式轻量网关」定位。

3. **钩子由调用方注入** —— MCP 层**不预设**任何一种规则组织方式(不内置角色 / token / 黑名单模型),而是暴露一个 `ToolFilter` 钩子函数,由主项目(调用方)实现。具体怎么算可见集——查角色、查 token、查 casbin、默认全开黑名单……——全由调用方决定。这与现有 `TokenValidator func(ctx, token) error`(`config.go:21`)完全同构:**MCP 层定义钩子,调用方填实现**。

## go-sdk 能力核查(可行性依据)

对 `github.com/modelcontextprotocol/go-sdk v1.6.1` 的核查结论:

- `AddTool(t *Tool, h ToolHandler)`(`server.go:238`)签名朴素,无 per-session matcher;工具存在 server 级别的全局表 `s.tools`;`listTools`(`server.go:729`)与 `callTool`(`server.go:743`)**都忽略 session / request**。SDK **不提供原生的 per-client 工具可见性钩子**。
- 唯一能按请求做区分的入口是 `NewStreamableHTTPHandler(getServer func(*http.Request) *Server, …)`。关键事实(`streamable.go:400-401`):
  ```go
  if sessInfo == nil {            // 仅当「没有已知 session」时
      server := h.getServer(req)  // 才调用一次 getServer
  }
  ```
  即 `getServer` **只在建立新 session 时调用一次**(通常是客户端 `initialize`)。session 建立后,该 session 的后续请求(tools/list、callTool)复用已绑定的 server,不再调 getServer。
- → **在新 session 建立时据 token 过滤工具集、绑定到 session,是当前 SDK 下最干净的落点**,且无需每请求重算。
- SDK 自带 session 防劫持(`streamable.go:309-317`):session 创建时若绑定了 userID,后续请求 token 的 userID 不符即 403。可顺带利用。

## 设计详述

### 1. 核心抽象:`ToolFilter` 钩子

```go
// ToolFilter 由调用方实现:给定 token 与全量工具表,返回该 token 可见的子集。
// 返回 nil  = 全部可见(向后兼容,默认行为)
// 返回空切片 = 全部不可见
type ToolFilter func(ctx context.Context, token string, all []ToolSpec) []ToolSpec

type Config struct {
    Name           string
    Version        string
    BackendURL     string
    TokenValidator TokenValidator
    ToolsSpec      []ToolSpec
    ToolFilter     ToolFilter // 可选:nil 时全量暴露,行为与现在完全一致
}
```

- 传入 `all []ToolSpec`:调用方可基于 Name / Method / Path 任意维度过滤,MCP 层不预设。
- 向后兼容:`ToolFilter == nil` 走原有全量注册路径,现有调用方零改动。
- 复用现有 token:`requireToken` 已把 token 注入 context,钩子里 `tokenFromContext` 直接取。

### 2. 接入点:`getServer` 回调改造

把 `registerGeneratedTools` 的「注册什么」参数化,让回调在新 session 建立时按 token 过滤:

```go
func HTTPHandler(config *Config) http.Handler {
    h := mcpsdk.NewStreamableHTTPHandler(func(r *http.Request) *mcpsdk.Server {
        specs := config.ToolsSpec
        if config.ToolFilter != nil {
            token := tokenFromContext(r.Context()) // requireToken 已注入,白拿
            specs = config.ToolFilter(r.Context(), token, config.ToolsSpec)
        }
        return newServerWithTools(config, specs)
    }, nil)
    return requireToken(config.TokenValidator, h)
}

// newServerWithTools 抽出原 NewServer 的构建+注册逻辑,注册集由参数决定。
func newServerWithTools(config *Config, specs []ToolSpec) *mcpsdk.Server {
    s := mcpsdk.NewServer(&mcpsdk.Implementation{Name: config.Name, Version: config.Version}, nil)
    registerGeneratedTools(s, config.BackendURL, specs)
    return s
}
```

正确性要点:
- 中间件顺序成立:`requireToken` 包在 `h` 外层,回调拿到的 `r.Context()` 已含 token。
- 走到回调时 token 必有效:非法 token 在 `requireToken` 就 401 拦掉。
- 每新 session 一个 server:session 间互不污染。
- `NewServer`(直接用全部 `ToolsSpec`)保留不变,供「不过滤」旧路径与测试用。

### 3. server 实例管理

getServer 每 session 才调一次,「每新 session new 一个 server」的全部开销 = session 建立时一次性注册 N 个工具,而 session 建立是低频操作。故采用最简策略:

**方案 B —— 每新 session 独立构建 server**(第 2 段 `newServerWithTools` 原样用)
- 最简单:无共享状态、无并发 map、无缓存失效逻辑。
- 契合「规则由调用方决定」:无论 ToolFilter 返回什么子集,直接 new 一个对应 server。
- SDK 明确允许每次返回新实例。

留两条按需优化(不急着做):
- **nil 即全量复用**:`ToolFilter == nil` 或返回 nil 时,共享一个预构建的全量 server(最常见路径只构建一次)。
- **升级到方案 A(指纹缓存)**:仅当实测 session 建立是热点、且可见集种类很少(固定几种角色)时,按「可见工具名排序后的指纹」缓存 server。引入并发 map,属过早优化。

明确不做:**方案 C(启动期枚举所有角色预构建)** —— 与「规则由调用方运行时决定」冲突,无法枚举。

### 4. 语义边界与安全

**返回值语义**:
- `ToolFilter == nil` 或返回 `nil` → 全部可见。
- 返回空切片 `[]ToolSpec{}` → 该 session 一个工具都看不到。
- 只有「注册到该 server 的工具」才能被 list 和 call,故**藏掉的工具在该 session 内既看不到也调不到**——list 与 call 天然一致,无「看不到却调得到」的裂缝。

**可见性是 session 建立时的快照**:工具集在 initialize 时据当时的 token 算定、绑定 session,之后该 session 内不再变。若客户端在同一 session 中途换 token:正常不会出现(token 与 API Key 绑定);真要防「换 token 复用 session」,启用 SDK 自带 userID 防劫持(`streamable.go:309`)——session 建立时绑 userID,后续请求 token 的 userID 不符即 403。可选增强。

**安全边界声明(核心)**:MCP 层只裁剪「视图」,不是安全边界。跨 key/session 的真权限仍由后端 casbin 兜底——`forward.go` 透传逻辑不变,任何调用都带 token 到 `/api/v1/*`,后端 APIKeyAuth + casbin 是唯一权限真相源。可见性配错只影响「看不看得到」,绝不放行越权调用。

### 5. 测试策略

分层测,契合项目现有风格(把可测逻辑抽成纯函数):

1. **纯函数单元测**(核心、轻量):抽出
   ```go
   func visibleTools(f ToolFilter, token string, all []ToolSpec) []ToolSpec
   ```
   断言:`f==nil`→all、返回 nil→all、返回空→空、返回子集→该子集、子集 ToolSpec 完整。

2. **集成测(per-session 隔离,真值证明)**:用 go-sdk client 起一个 in-process streamable server(项目已有 `streamable_*_test.go` 同款手段),注入「按 token 返回不同子集」的 ToolFilter,断言:token A 的 session `tools/list` 只见 A 的子集、token B 只见 B 的;同一 session 内被藏工具 call 返回 `unknown tool`。

3. **回归保护**:`ToolFilter == nil` 时,现有 `server_test.go` / `forward_test.go` 行为不变。

4. **明确不测**:调用方的 ToolFilter 实现本身(主项目职责,MCP 层只验钩子契约)。

## 不做(YAGNI)

- per-session matcher(SDK 不提供,也不需要)。
- MCP 层调用拦截(hard)。
- 复用 casbin 策略(耦合过重)。
- 启动期枚举角色预构建 / 指纹缓存(过早优化)。

## 向后兼容性

`ToolFilter == nil` 时行为与当前完全一致:全量注册、所有客户端看到全部工具。现有调用方与测试零改动。
