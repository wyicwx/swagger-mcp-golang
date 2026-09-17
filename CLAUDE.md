# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

`swagger-mcp-golang` 是一个 Go **库**(非独立可执行程序,仓库内没有 `main` 包),模块路径 `git.nas.hexwoo.com/hexwoo/swagger-mcp-golang`,根包名 `mcp`。它把 `modelcontextprotocol/go-sdk` 的 MCP server 嵌成一个**透明网关**:消费方项目在自己的 gin 进程里挂载后,MCP 客户端的工具调用会被原样回环转发到本进程的 `/api/v1/*` HTTP 接口,并以客户端传入的 Bearer token(API Key)作为凭据。

代码注释普遍用中文,改动请沿用同样风格。

## Commands

```bash
go build ./...                    # 编译全部包
go vet ./...                      # 静态检查
go test ./...                     # 跑全部测试
go test -run TestRegisterGeneratedTools ./        # 单测:根包(mcp)
go test -run TestRun_ ./gen       # 单测:gen 包
```

Go 版本见 `go.mod`(`go 1.26.5`)。无 Makefile、无 linter 配置。

### 生成工具声明(`gen-mcp-tools`)

本仓库没有独立入口,`gen-mcp-tools` 子命令由**消费方项目**通过 `cli.RegisterCLI(rootCmd)` 挂到它的 cobra rootCmd 上,再以 `<消费方二进制> gen-mcp-tools` 运行。默认 flag 假设消费方布局:`--swagger internal/http/docs/swagger.json`、`--output internal/http/mcp/generated.go`、`--prefix /web`、`--replace-prefix /api/v1`。本仓库的 `gen` 包只提供生成器与 fixture,不持有真实 swagger.json。

## Architecture

### 两阶段流水线

1. **构建期(代码生成)**:`gen` 包解析 Swagger 2.0 文档,经 `text/template` + `go/format` 渲染出 `var GeneratedTools = []swaggerMcp.ToolSpec{...}` 字面量(`DO NOT EDIT`)。`cli` 包用 cobra 包一层暴露为子命令,可注入声明式权限表。
2. **运行期(网关)**:`mcp` 根包构建 go-sdk server,把每个 `ToolSpec` 注册成 tool,其 handler 统一透传到 `/api/v1/*`。

### 包边界(刻意为之,勿破)

- **`gen` 故意不 import 根 `mcp` 包**——避免把运行时依赖拉进构建期工具。生成器用内部 `toolDef`/`paramDef` 类型,产物通过模块路径 `swaggerMcp "git.nas.hexwoo.com/hexwoo/swagger-mcp-golang"` 引用 `ToolSpec`/`ParamSpec`。若要改 `ToolSpec` 字段,必须**同时**改 `gen` 的 `toolDef`、模板(`generator.go` 末尾 `toolsTemplateText`)与根包类型,三者保持对齐。
- **`cli` 自包含**:`PersistentPreRunE` 返回 nil 以覆盖消费方 rootCmd 的 `app.Setup`,命令不依赖运行时配置/基础设施。
- **`http` 是挂载层**:`Mount(r *gin.Engine, config)` 注册 `/mcp`,用 `Any` 覆盖 POST/GET(SSE)/DELETE。

### 核心设计原则:MCP 层不做业务鉴权

这是贯穿全仓的约束,`server.go` / `config.go` / `forward.go` 注释反复声明:

- `requireToken`(auth.go)是**一刀切**的 token 存在性校验:对每个请求(含 initialize 握手)都要求有效 Bearer token,通过后把 token 注入 context。它**不做任何业务权限判断**。
- 真正的认证与 RBAC 由后端 `/api/v1/*` 的 `APIKeyAuth + casbin` 承担。`forward.go` 只是带上 `Authorization: Bearer <token>` 回环调用,后端 casbin 是唯一权限真相源与兜底安全边界。
- **不要**在本层加角色/黑名单/业务鉴权逻辑——那是消费方或后端的事。
- 自定义工具(`CustomTool`)的 handler 直通 go-sdk,**不走 forward**,自然也不会经后端鉴权。它保持同一约束:库不给自定义工具加任何鉴权,若需要则由消费方在 handler 内自行处理。

### 可见性过滤是「软」的,调用鉴权仍归后端

`ToolFilter func(ctx, token, all []ToolSpec) []ToolSpec`(`config.go`)是**消费方注入的钩子**(与 `TokenValidator` 同构:库定义钩子,调用方填实现)。它只裁剪 `tools/list` 里 LLM 能看到哪些工具,不影响「能不能调」——被藏掉的工具在 session 内既看不到也调不到(list/call 天然一致),但跨 token 的真权限仍由后端 casbin 兜底。可见性配错绝不会放行越权调用。

落点依赖 go-sdk 的 session 模型:`NewStreamableHTTPHandler` 的 `getServer` 回调**仅在新 session 建立时(initialize)调用一次**(SDK `streamable.go` 行为,设计文档 `docs/plans/2026-07-28-mcp-tool-filter-design.md` 有核查),故每个 session 用 `newServerWithTools` 独立构建、按当时 token 算定的工具子集绑定。`ToolFilter == nil` 或返回 `nil` → 全量(向后兼容,默认);返回空切片 → 该 session 一个工具都看不到。

`CustomToolFilter`(`config.go`)与 `ToolFilter` 同构(`func(ctx, token, all []CustomTool) []CustomTool`),独立裁剪**自定义工具**的可见性,二者互不影响:任一为 nil 时对应那一类全量。HTTPHandler 里两个 filter 各自判 nil(见下「透传 handler 与自定义工具的注册分流」)。同构的还有 `CustomPromptFilter`(`config.go`),独立裁剪**自定义 Prompt**的可见性。此外,`Config.Instructions` 可选配置 MCP Server 的全局系统指令,在 initialize 握手时传给客户端。

### context 注入流向

两条同模式的数据流,均「HTTP 层注入 → forward 层读取」:

- token:`requireToken` 写入 `tokenCtxKey` → `tokenFromContext` 取出 → `forward` 设为 `Authorization` 头。
- 客户端 IP:`http/mount.go` 的 `injectClientIP` 用 `WithClientIP` 写入 → `ClientIPFromContext` 取出 → `forward` 设为 `X-Real-IP` 头(供后端审计/风控)。

### 透传 handler 的参数装配(`tools_register.go`)

`ToolSpec.handler` 是所有 tool 共用的闭包:从 MCP `Arguments` 取参,按 `ParamSpec.In`(`path`/`query`/`body`)分别填 `{name}` 占位 / 拼 query string / 聚 body,委托 `callBackend` → `forward`。注意无 body 参数时传 `untyped nil`,避免 forward 把持有 map 类型的 nil interface 误判为非 nil 而发送空请求体。

`ParamSpec.Properties`(`[]ParamSpec`,描述 object 字段,对齐 JSON Schema properties)与 `ParamSpec.Items`(`*ParamSpec`,描述 array 的单个元素,对齐 JSON Schema items)分工表达嵌套结构体:object 字段带自身 properties,array 字段(元素为 object)把元素结构放在 items 下;标量参数两者皆空。**array 的元素结构必须走 items 而非 properties**——`properties` 仅对 object 有效,这是 JSON Schema 规范铁律(go-sdk 的 `AddTool` 只校验顶层 `type==object`,但客户端/LLM 按规范解析)。生成器据 swagger 关联结构体递归展开,深度受 `gen.maxBodySchemaDepth`(=3)上限兜底,越界降级为不透明 `object` 并在 desc 标注「嵌套过深,已省略」(防自引用无限递归)。`inputSchema()`(`tools_register.go`)的 `toInputProp` 递归渲染:object→properties、array→items、标量→仅 type/desc。handler 无需感知嵌套--body 参数值(含嵌套 map/slice)原样聚进请求体透传,后端照常解析。 注意:ExpandSpec 对**自引用结构**(如 `contracts.ProductAttribute` 含 `array<ProductAttribute>`)在**深层位置会保留 `$ref` 不内联**(环检测截断),仅首次遇到的引用被展开。`expandSchema` 入口的 `resolveSchemaRef` 负责解析这些截断处的 `$ref`(`spec.ResolveRef`),递归仍由 `maxBodySchemaDepth` 兜底;改展开逻辑时务必同时处理未内联的 `$ref`。

后端响应的处理抽成 `Config.ResponseHandler`(`config.go`,与 `TokenValidator`/`ToolFilter` 同构的注入钩子):forward 读完后端响应体,把 `(body, statusCode)` 交给该钩子,返回 `(text, ok)`——`ok=true` 回传正常文本结果,`ok=false` 回传 `IsError` 结果(让 LLM 自我纠正,而非 protocol error);HTTP 层面出错(构造/发送请求、读响应体)才返回 Go error。`ResponseHandler == nil` 时用 `DefaultResponseHandler`(沿用 `backendResponse` 的 `{success,code,message,data}` 默认结构,向后兼容)。钩子随 Config → `newServerWithTools` → `registerGeneratedTools` → `handler` 闭包 → `callBackend` 一路透传。

### 自定义工具的注册分流(`tools_register.go`)

除 swagger 生成的工具外,消费方可经 `Config.CustomTools []CustomTool` 注册行为完全自定的 tool。`CustomTool`(`config.go`)直接持有 go-sdk 原生 `*mcpsdk.Tool` + `mcpsdk.ToolHandler`——handler **不走 forward/callBackend**,不经后端透传,适用于本地计算、调外部服务等。两类工具在 `tools_register.go` 里**分两个注册函数**:

- `registerGeneratedTools`(`ToolSpec` → `ts.handler(...)` 透传闭包,见上一节)。
- `registerCustomTools`(`CustomTool` → 原样 `s.AddTool(ct.Tool, ct.Handler)`,无包装)。
- `registerCustomPrompts`(`CustomPrompt` → 原样 `s.AddPrompt(cp.Prompt, cp.Handler)`,独立于 `prompts_register.go`)。

三者都在 `newServerWithTools`(`server.go`)里被调用:`newServerWithTools(config, specs, customTools, customPrompts)` 同时接收生成工具、自定义工具与自定义 Prompt 的(可能已过滤的)子集,逐类注册。`HTTPHandler` 的 `getServer` 回调按 token 分别用 `visibleTools` / `visibleCustomTools` / `visibleCustomPrompts`(三个同构纯函数,均「nil→全量,空切片→全空」)裁剪各类资源后再传入。

类型对齐约束:`ToolSpec` 的字段是生成器与运行时共享的契约(改它须同步 `gen` 的 `toolDef`、模板、根包类型);`CustomTool` 与 `CustomPrompt` **不参与代码生成**,消费方手写,与 `gen` 子包解耦,不受该约束影响。

## Testing conventions

- 可测逻辑一律抽成**纯函数**再单测:`visibleTools`、`forward`、`gen.Run` 等。
- 集成测用 go-sdk 原生手段:`NewInMemoryTransports`(`server_test.go`)或 `httptest.NewServer(HTTPHandler)` + `StreamableClientTransport`,后者配 `bearerRoundTripper` 给每个请求注入 Bearer token 以过 `requireToken` 一刀切鉴权。
- `fixtureTools()` 提供最小 ToolSpec 集合,跨测试复用。新增工具相关测试优先用它。

## Design docs

`docs/plans/` 收录重大设计(可见性过滤的设计与实现计划),含 go-sdk 能力核查与决策依据。改动触及可见性/session 模型前应先读。
