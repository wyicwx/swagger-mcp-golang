# swagger-mcp-golang

[![License: MITNC](https://img.shields.io/badge/License-MITNC--1.1-blue.svg)](LICENSE)
[![Go Version](https://img.shields.io/github/go-mod/go-version/wyicwx/swagger-mcp-golang)](go.mod)
[![Go Reference](https://pkg.go.dev/badge/github.com/wyicwx/swagger-mcp-golang.svg)](https://pkg.go.dev/github.com/wyicwx/swagger-mcp-golang)

[English](README.md) | **简体中文**

> 把 Swagger 2.0 文档一键转成 [MCP](https://modelcontextprotocol.io/) 工具,并以**透明网关**形式把 LLM 的调用透传到后端已有的 HTTP API。

`swagger-mcp-golang` 是一个 Go **库**(非独立可执行程序),基于 [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) 把 MCP server 嵌进你自己的 gin 进程。它不重写任何业务逻辑:MCP 客户端携带的 API Key 经 `Authorization: Bearer <key>` 原样转发到后端 `/api/v1/*`,认证与 RBAC 完全由后端现有逻辑(`APIKeyAuth` + casbin)承担,MCP 层只做 token 透传与工具可见性裁剪。

## 目录

- [它解决什么问题](#它解决什么问题)
- [工作原理](#工作原理)
- [核心特性](#核心特性)
- [安装](#安装)
- [快速开始](#快速开始)
- [CLI 参考](#cli-参考)
- [配置参考](#配置参考)
- [工具命名规则](#工具命名规则)
- [body 参数与嵌套结构](#body-参数与嵌套结构)
- [转发日志与可观测](#转发日志与可观测)
- [设计决策](#设计决策)
- [目录结构](#目录结构)
- [测试](#测试)
- [License](#license)

## 它解决什么问题

后端已经有一套带认证/RBAC 的 REST API(有 swagger 文档)。现在希望让 LLM 通过 MCP 协议调用这些接口,但又不想:

- 手写一堆 MCP tool handler;
- 在 MCP 层重新实现一遍鉴权与权限;
- 维护「接口定义」与「swagger 文档」两份事实来源。

本库用 swagger 文档作为唯一事实来源生成工具声明,并把真实调用委托回后端——LLM 看到的是 MCP 工具,后端看到的是它一直在处理的 HTTP 请求。

## 工作原理

### 1. 生成时(build-time)

```
swagger.json (Swagger 2.0) ──gen-mcp-tools──▶ generated.go
                                              var GeneratedTools = []ToolSpec{...}
```

`gen-mcp-tools` 解析 swagger.json,按启发式规则为每个 `path × method` 生成一个 `ToolSpec`,产出带 `DO NOT EDIT` 头的 Go 字面量表。路径前缀默认 `/web/* → /api/v1/*`(可配置),使生成产物直接对齐后端 API 路由。

### 2. 运行时(runtime)

```
MCP 客户端 (桌面端、IDE 插件、Agent 等)
   │  POST /mcp   Authorization: Bearer <apikey>
   ▼
┌──────────────────────────────────────────────────┐
│  gin  /mcp   (http.Mount)                        │
│    injectClientIP  ──▶  X-Real-IP                │
│    requireToken    ──▶  校验 API Key,注入 ctx    │
│    StreamableHTTPHandler                         │
│      └ 按 token 裁剪可见资源                     │
│        · 生成工具:ToolFilter                     │
│        · 自定义工具:CustomToolFilter             │
│        · 自定义 Prompt:CustomPromptFilter        │
│      └ tool handler 二选一                       │
│        · 生成工具 ──▶ forward(透传后端)          │
│        · 自定义工具 ──▶ 调用方 Handler(本地)     │
└──────────────────────────────────────────────────┘
   │  <Method>  BackendURL + /api/v1/...
   │  Authorization: Bearer <apikey>     (原样透传)
   │  X-Real-IP: <client ip>
   ▼
   forward 两种执行路径(Config.BackendHandler 决定):
     · nil   ──▶ httpClient.Do 网络回环(默认)
     · 非 nil ──▶ ResponseRecorder + ServeHTTP 进程内直连(省 TCP loopback)
   ▼
后端现有 API (/api/v1/*)  ──  APIKeyAuth + Casbin RBAC
```

后端返回统一响应 `{success, code, message, data}`:成功时把 `data` 作为文本回传给 LLM;失败时把 `message` 包成 `isError` 结果返回,让 LLM 自我纠正。

## 核心特性

- **声明式生成** —— swagger 是唯一事实来源,产物稳定可复现(排序后渲染,两次生成字节级一致)。
- **透明网关** —— tool handler 统一透传,鉴权/RBAC 全在后端,MCP 层零业务耦合。
- **进程内转发可选** —— `BackendHandler` 非 nil 时,透传用 `ResponseRecorder` + `ServeHTTP` 直接调同进程 handler(通常是挂载 MCP 的同一个 gin engine),省掉 TCP loopback 往返;`nil` 时走默认 HTTP 网络回环(向后兼容)。鉴权约束不变。
- **按 token 裁剪可见性** —— 每个 session 据当前 token 构建「只注册可见子集」的独立 server(裁剪 `tools/list` / `prompts/list`,真权限仍由后端 casbin 把关)。
- **自定义工具** —— 除 swagger 生成的工具外,可注册行为完全自定的 tool(本地计算、调外部服务等),不经后端透传,handler 直接由调用方掌控。
- **自定义 Prompt** —— 可注册 MCP Prompt 模板(预设系统提示词、业务场景编排等),支持按 token 裁剪可见性,与工具体系独立。
- **嵌套参数递归展开** —— body 的 object/array 嵌套结构递归生成 JSON Schema,深度上限兜底防自引用无限递归;`--raw-json-body` 可把 body 降级为 JSON 字符串入参,绕过后端严格校验。
- **转发请求可观测** —— `ForwardLogger` 钩子在每次透传前打印完整请求快照(method/URL/headers/body),默认实现自动把 `Authorization` 脱敏。
- **客户端 IP 透传** —— gin 解析的真实客户端 IP 经 `X-Real-IP` 透传到后端,供审计/风控。
- **一刀切鉴权** —— 所有 HTTP 方法(含 initialize 握手、SSE、会话终止)都强制 Bearer token。

## 安装

要求 Go 1.26+,依赖 gin 与 [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) v1.7+。

```bash
go get github.com/wyicwx/swagger-mcp-golang
```

## 快速开始

本库被主项目 import 使用。集成共七步,前两步(生成与挂载)必做,其余可选。

### 1. 生成工具声明

把 `gen-mcp-tools` 子命令挂到主项目的根命令(示例中根命令名为 `app`):

```go
import (
    mcpcli "github.com/wyicwx/swagger-mcp-golang/cli"
)

func init() {
    mcpcli.RegisterCLI(rootCmd)
}
```

运行生成:

```bash
app gen-mcp-tools \
  --swagger path/to/swagger.json \
  --output  internal/mcp/generated.go \
  --prefix  /web \
  --replace-prefix /api/v1
```

产物 `generated.go` 暴露 `var GeneratedTools = []swaggerMcp.ToolSpec{...}`,供运行时引用。

### 2. 挂载 MCP 网关到 gin

```go
import (
    "context"

    mcp    "github.com/wyicwx/swagger-mcp-golang"
    mcphttp "github.com/wyicwx/swagger-mcp-golang/http"
    "github.com/gin-gonic/gin"
)

func main() {
    config := &mcp.Config{
        Name:       "myapp-mcp",
        Version:    "1.0.0",
        BackendURL: "http://127.0.0.1:8080", // 回环后端基地址
        ToolsSpec:  generated.GeneratedTools, // 由 gen-mcp-tools 生成
        TokenValidator: func(ctx context.Context, token string) (any, context.Context, error) {
            user, err := myauth.VerifyAPIKey(token) // 校验 API Key,复用现有逻辑
            return user, ctx, err // 返回的 user 注入 ctx,供 ToolFilter/CustomToolFilter 用作权限维度
        },
    }

    r := gin.Default()
    mcphttp.Mount(r, config) // 挂到 /mcp(POST/GET/DELETE)
    r.Run(":8080")
}
```

### 3.(可选)进程内转发,省掉网络回环

上面的配置走 HTTP 网络回环(进程内也要绕一次 TCP loopback)。若后端就是**同一个 gin 进程**,可把 `r` 直接作为 `BackendHandler` 传入,透传会用 `httptest.ResponseRecorder` + `ServeHTTP` 在进程内直接完成,不再发网络请求:

```go
config := &mcp.Config{
    // ...
    BackendURL:     "http://127.0.0.1:8080", // 进程内路径下仅用于拼 req.URL.Host,不实际连接
    BackendHandler: r,                        // 同一个 gin engine,进程内直连
}

r := gin.Default()
mcphttp.Mount(r, config)
r.Run(":8080")
```

`BackendHandler` 为 `nil` 时走默认网络回环(向后兼容)。两条路径共用同一个构造好的请求(含 `Authorization`/`Content-Type`/`X-Real-IP` 头),鉴权约束不变——进程内路径同样只带 Bearer token,业务鉴权仍由该 handler 内部的 `APIKeyAuth` + casbin 承担。

**客户端 IP 照常可用** —— 进程内调用不经网络监听,转发请求的 `RemoteAddr` 本为空,会导致 gin 的 `ClientIP()` 解析失败而取不到 IP。库已在进程内路径把 `RemoteAddr` 填为回环占位 `127.0.0.1:0`(gin 默认 `trustedProxies` 内的可信来源),使后端 `c.ClientIP()` 能正常信任并读取透传的 `X-Real-IP`,无需消费方额外处理。若你改过 gin 的 `SetTrustedProxies`(例如不再信任 `127.0.0.1`),需自行确保该回环地址仍在可信范围内,否则 `ClientIP()` 会退化为返回占位地址。

> [!NOTE]
> `BackendHandler` 通常是挂载 `/mcp` 的同一个 `r`,但**不要**把它设成会递归回 `/mcp` 的 handler——它应当只处理后端的 `/api/v1/*` 路由。`gin.Engine` 本身满足 `http.Handler` 接口,直接传入即可。

### 4.(可选)按权限裁剪可见工具

`ToolFilter` 让你按当前 token 决定该 session 能看到哪些工具。仅影响 `tools/list` 的可见性,**真正的调用鉴权仍由后端 casbin 承担**。

```go
config.ToolFilter = func(ctx context.Context, user any, token string, all []mcp.ToolSpec) []mcp.ToolSpec {
    allowed := allowedToolNames(user) // 据业务权限(可用 user 或 token)返回允许的工具名集合
    var visible []mcp.ToolSpec
    for _, t := range all {
        if allowed.Has(t.Name) {
            visible = append(visible, t)
        }
    }
    return visible
}
```

返回 `nil` 表示全部可见(默认,向后兼容);返回空切片表示全部不可见。

### 5.(可选)自定义后端响应处理

`ResponseHandler` 决定如何把后端 HTTP 响应转成回传给 LLM 的文本。默认实现 `DefaultResponseHandler` 假设后端返回 `{success, code, message, data}` 统一响应;若你的后端响应结构不同,传入自定义实现即可:

```go
config.ResponseHandler = func(ctx context.Context, body []byte, statusCode int) (string, bool) {
    var r myapp.Response // 你的后端统一响应类型
    if err := json.Unmarshal(body, &r); err != nil {
        return "解析响应失败", false
    }
    if r.Errno != 0 {
        return r.Errmsg, false // 失败文本,isError 结果
    }
    return string(r.Data), true // 成功文本,正常结果
}
```

返回 `ok=true` 库构造正常结果,`ok=false` 构造 `isError` 结果(让 LLM 自我纠正,而非 protocol error)。不设置该字段时用 `DefaultResponseHandler`(向后兼容)。

### 6.(可选)注册自定义工具

除了由 swagger 生成的工具,你还可以注册行为完全自定的 tool——它们**不经后端透传**,handler 直接由你掌控。适用于本地计算、调用外部服务、多源聚合等不依赖后端 `/api/v1/*` 的场景。

`CustomTool` 持有 go-sdk 的原生 `*mcp.Tool` 与 `ToolHandler`,你可以完整控制工具声明(含 `InputSchema`/`OutputSchema`/`Title` 等)与返回结果:

```go
import (
    mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

config.CustomTools = []mcp.CustomTool{
    {
        Tool: &mcpsdk.Tool{
            Name:        "now",
            Description: "返回当前本地时间",
            InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
        },
        Handler: func(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
            return &mcpsdk.CallToolResult{
                Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: time.Now().Format(time.RFC3339)}},
            }, nil
        },
    },
}
```

自定义工具与生成工具(`ToolsSpec`)独立注册,二者可并存。若需按 token 裁剪自定义工具的可见性,用与 `ToolFilter` 同构的 `CustomToolFilter`:

```go
config.CustomToolFilter = func(ctx context.Context, user any, token string, all []mcp.CustomTool) []mcp.CustomTool {
    allowed := allowedCustomToolNames(user)
    var visible []mcp.CustomTool
    for _, ct := range all {
        if allowed.Has(ct.Tool.Name) {
            visible = append(visible, ct)
        }
    }
    return visible
}
```

`CustomToolFilter` 为 `nil` 时全部可见(默认,向后兼容),与 `ToolFilter` 互不影响。自定义工具保持「MCP 层不做业务鉴权」约束——若需鉴权,由 `Handler` 自行处理。

### 7.(可选)注册自定义 Prompt

除了工具,你还可以注册 MCP Prompt 模板——预设系统提示词、业务场景编排、故障排查指引等。`CustomPrompt` 持有 go-sdk 原生 `*mcpsdk.Prompt` 与 `PromptHandler`,可声明参数供客户端在 `prompts/get` 时按需传参渲染:

```go
config.CustomPrompts = []mcp.CustomPrompt{
    {
        Prompt: &mcpsdk.Prompt{
            Name:        "code-review",
            Description: "生成代码审查提示词",
            Arguments: []*mcpsdk.PromptArgument{
                {Name: "language", Description: "编程语言", Required: true},
            },
        },
        Handler: func(ctx context.Context, req *mcpsdk.GetPromptRequest) (*mcpsdk.GetPromptResult, error) {
            lang := ""
            if req.Params != nil { // 参数由客户端在 prompts/get 时传入
                lang = req.Params.Arguments["language"]
            }
            return &mcpsdk.GetPromptResult{
                Description: "代码审查提示词",
                Messages: []*mcpsdk.PromptMessage{
                    {Role: "user", Content: &mcpsdk.TextContent{Text: "请用 " + lang + " 审查以下代码..."}},
                },
            }, nil
        },
    },
}
```

与 `ToolFilter` / `CustomToolFilter` 同构,`CustomPromptFilter` 可按 token 裁剪 Prompt 的可见性:

```go
config.CustomPromptFilter = func(ctx context.Context, user any, token string, all []mcp.CustomPrompt) []mcp.CustomPrompt {
    return visiblePromptsFor(user, all) // nil = 全部可见;空切片 = 全部不可见
}
```

此外 `Config.Instructions` 可设置 MCP Server 的全局系统指令,在 initialize 握手时返回给客户端。

## CLI 参考

`gen-mcp-tools` 子命令 flags:

| Flag | 默认值 | 说明 |
| --- | --- | --- |
| `--swagger` | `internal/http/docs/swagger.json` | swagger 文档路径(Swagger 2.0) |
| `--prefix` | `/web` | 待替换的 API 前缀 |
| `--replace-prefix` | `/api/v1` | 替换后的 API 前缀(透传目标) |
| `--output` | `internal/http/mcp/generated.go` | 产物输出路径 |
| `--raw-json-body` | `false` | 将 body 参数降级为 JSON 字符串入参(对 LLM 隐藏结构,运行期 handler 自动还原)。详见[body 参数与嵌套结构](#body-参数与嵌套结构) |

## 配置参考

### `mcp.Config`

| 字段 | 说明 |
| --- | --- |
| `Name` / `Version` | MCP server 的实现名与版本(握手返回) |
| `Instructions` | 可选,MCP Server 的全局系统指令,initialize 握手时返回给客户端 |
| `BackendURL` | 回环后端基地址(如 `http://127.0.0.1:8080`),透传会拼上 `/api/v1/*` path。进程内转发模式下仅用于拼 `req.URL.Host`,不实际连接 |
| `BackendHandler` | 可选,进程内后端 handler(通常是同进程的 gin engine)。非 `nil` 时透传用 `ResponseRecorder` + `ServeHTTP` 直接调它,省掉 TCP loopback;`nil` 时走默认 HTTP 网络回环(向后兼容)。鉴权约束不变 |
| `TokenValidator` | 校验客户端 Bearer token 的函数;返回 `(user, ctx, error)`,`error==nil` 表示通过。返回的 `user` 注入 ctx,供 `ToolFilter`/`CustomToolFilter`/`CustomPromptFilter` 用作权限维度。MCP 层**唯一**的鉴权动作 |
| `ToolsSpec` | 对外暴露的 tool 声明表(通常即 `gen-mcp-tools` 的产物 `GeneratedTools`) |
| `ToolFilter` | 可选,按 token 过滤可见工具。`nil` 时全量暴露 |
| `CustomTools` | 可选,行为自定的 tool 集合(不经后端透传)。与 `ToolsSpec` 独立注册,可并存 |
| `CustomToolFilter` | 可选,按 token 过滤自定义工具的可见性。`nil` 时全量暴露,与 `ToolFilter` 互不影响 |
| `CustomPrompts` | 可选,行为自定的 Prompt 模板集合。与 `ToolsSpec`/`CustomTools` 独立注册,三者可并存 |
| `CustomPromptFilter` | 可选,按 token 过滤自定义 Prompt 的可见性。`nil` 时全量暴露,与 `ToolFilter`/`CustomToolFilter` 互不影响 |
| `ResponseHandler` | 可选,把后端响应转成回传 LLM 的文本并判定成败。`nil` 时用 `DefaultResponseHandler` |
| `ForwardLogger` | 可选,每次透传请求发出前回调 `ForwardRequestInfo`(method/URL/headers/body)以打印/埋点。`nil` 时静默。仅对生成工具生效(自定义工具不经 forward)。可用 `DefaultForwardLogger`(自动脱敏 token) |

### `ToolSpec`

| 字段 | 说明 |
| --- | --- |
| `Name` | 工具名(生成器按 path+method 启发式推导) |
| `Method` / `Path` | HTTP 方法与已映射路径(`/api/v1/*`,path 参数以 `{name}` 占位) |
| `Desc` | 描述(合并 swagger summary + description) |
| `Params` | 参数表,`In` 为 `path` / `query` / `body` |

### `ParamSpec`

| 字段 | 说明 |
| --- | --- |
| `Name` / `In` / `Type` / `Desc` / `Required` | 参数名、位置(`path`/`query`/`body`)、JSON Schema 类型、描述、是否必填 |
| `Properties` | 描述 object 的字段(`[]ParamSpec`,对齐 JSON Schema properties),仅 `Type=object` 时非空 |
| `Items` | 描述 array 单个元素结构(`*ParamSpec`,对齐 JSON Schema items),仅 `Type=array` 时非空 |
| `JSONString` | 标记该 body 参数为「JSON 字符串入参」:对 LLM 暴露 `type:string`,handler 自动 `json.Unmarshal` 还原结构。由 `--raw-json-body` 产生 |

### `CustomTool`

| 字段 | 说明 |
| --- | --- |
| `Tool` | go-sdk 原生 `*mcpsdk.Tool`(含 `Name`/`Description`/`InputSchema`/`OutputSchema` 等) |
| `Handler` | go-sdk 原生 `mcpsdk.ToolHandler`,行为完全由调用方掌控,不经后端透传 |

### `CustomPrompt`

| 字段 | 说明 |
| --- | --- |
| `Prompt` | go-sdk 原生 `*mcpsdk.Prompt`(含 `Name`/`Description`/`Arguments` 等) |
| `Handler` | go-sdk 原生 `mcpsdk.PromptHandler`,渲染逻辑完全由调用方掌控 |

## 工具命名规则

生成器据(已映射的)path + method 推导全局唯一的工具名 `<resource...>_<action>`:

| Swagger 路径 | Method | 生成名 | 说明 |
| --- | --- | --- | --- |
| `/web/products` | GET | `products_list` | 集合(末段以 s 结尾) → list |
| `/web/products` | POST | `products_create` | |
| `/web/products/{id}` | GET | `products_by_id_get` | 单资源 → get,`{param}` 段保留为 `by_<param>` |
| `/web/products/{id}` | DELETE | `products_by_id_delete` | |
| `/web/products/import` | POST | `products_import` | 动作词末段(import/retry/download/send 等) |
| `/web/users/{id}/keys` | GET | `users_by_id_keys_list` | 嵌套集合 → list |

- HTTP method → CRUD 动作:`GET→get/list`、`POST→create`、`PUT/PATCH→update`、`DELETE→delete`。
- GET 时按末段是否为 `{param}` 区分单资源(get)与集合(list);末段非 `{param}` 时再按是否以 `s` 结尾区分(`products` → list,`profile` → get)。
- `{param}` 段保留为 `by_<param>` 占位段,使 `/a/{id}/b` 与 `/a/b` 可区分(否则会重名),同时保留「按某字段定位子资源」的 REST 语义。
- 重名会在生成时报错,保证全局唯一。
- 连字符 `-` 转下划线,不归一化单复数(保唯一、保可读)。

## body 参数与嵌套结构

生成器据 swagger 把请求体展开为结构化的 JSON Schema,运行期 handler 再把 LLM 传入的参数重新聚合成请求体透传给后端。

**嵌套结构递归展开** —— object 的字段递归展开进 `properties`,array 的元素结构放进 `items`(而非 `properties`——这是 JSON Schema 规范要求,array 元素结构必须走 items)。展开深度受 `maxBodySchemaDepth`(=3)上限兜底,越界降级为不透明 `object` 并在描述里标注「嵌套过深,已省略」;自引用结构(如 `ProductAttribute` 含 `array<ProductAttribute>`)在深层位置保留 `$ref` 由环检测截断,防无限递归。

**`--raw-json-body` 降级** —— 后端校验极严、结构化 schema 反而限制 LLM 发挥时,开启该 flag 把 body 参数降级为「JSON 字符串入参」:对 LLM 只暴露 `type:string`(配 `JSONString` 标记),让 LLM 直接传一段 JSON 文本,运行期 handler 经 `decodeBodyParam` 递归 `json.Unmarshal` 还原成真实结构后透传。

- 降级判定按**字段结构复杂度**选择性触发(仅对非基础类型的 body 字段降级,保留简单字段的结构化入参),命中即降级为单个 `type:string + JSONString` 参数,不再递归展开。
- 降级点可能出现在任意嵌套深度,`decodeBodyParam` 会沿 `properties`/`items` 一路下钻,把树里埋着的 JSONString 字符串值逐个还原;还原失败(非合法 JSON)时宽松回退为原值,交由后端校验,不在本层硬报错。
- 整段 schema 无 properties 时,降级产物是单个名为 `body` 的整体参数,其还原值直接作为整个请求体(不再以参数名为 key 包一层,避免后端收到 `{"body":{...}}`)。

**跳过 formData 接口** —— 当前运行期只支持 JSON 透传,含 `multipart/formData` 参数(文件上传等)的接口会在生成时整条跳过,避免生成缺少文件入参的空壳 tool。

**自由结构 object** —— `map[string]any` 这类无显式字段定义的自由 object,会渲染带 `additionalProperties: true` 的 schema,让 LLM 知道可传任意键(否则严格校验的客户端会把 `{"type":"object"}` 误读为只接受空对象)。

## 转发日志与可观测

`ForwardLogger` 钩子在每次透传请求**发出前**回调,传入完整请求快照,供打印或埋点:

```go
import "log"

config.ForwardLogger = func(ctx context.Context, info mcp.ForwardRequestInfo) {
    log.Printf("[forward] %s %s", info.Method, info.URL)
}
```

`ForwardRequestInfo` 含 `Method`、`URL`(含 query)、`Headers`(含 `Authorization`/`Content-Type`/`X-Real-IP`)、`Body`(序列化后的请求体)。`nil` 时静默(默认,向后兼容)。仅对生成工具(走 `forward` 透传)生效——自定义工具不经 forward,不触发。

也可直接用开箱实现 `mcp.DefaultForwardLogger`,用标准 `log` 包单行打印完整请求,**并自动把 `Authorization` 脱敏为 `Bearer ***`** 防止明文 token 落日志:

```go
config.ForwardLogger = mcp.DefaultForwardLogger
// 样例输出:
// [mcp-forward] POST http://127.0.0.1:8080/api/v1/products?k=v Authorization=*** Content-Type=application/json X-Real-IP=203.0.113.7 body={"name":"Gadget"}
```

## 设计决策

- **MCP 层不做业务鉴权** —— token 原样透传,后端 `APIKeyAuth` + casbin 是唯一权限事实来源。`ToolFilter` 只优化可见性(避免给 LLM 灌一堆无权调用的工具),不等于授权。
- **生成器与运行时解耦** —— `gen` 子包不 import 运行时依赖,避免把 MCP SDK 拉进 build-time 工具链。产物是纯 Go 字面量,经 `gofmt` 格式化。
- **每个 session 独立 server** —— `HTTPHandler` 的 `getServer` 回调据 token 裁剪可见子集后构建独立 server,隔离不同客户端的工具视图。
- **权限维度可扩展** —— `TokenValidator` 返回的 `user` 注入 ctx,`ToolFilter`/`CustomToolFilter`/`CustomPromptFilter` 据此裁剪可见性(不止 token)。调用鉴权仍归后端 casbin,本层只优化可见性。
- **嵌套按 JSON Schema 规范** —— array 元素结构走 `items`、object 字段走 `properties`,深度上限 + 环检测双保险;`--raw-json-body` 在结构化 schema 与后端严格校验间提供降级逃生通道。
- **稳定产物** —— paths、methods、properties 全部排序后渲染,二次生成字节级一致,便于 code review 与 diff。

## 目录结构

```
.
├── gen/                # 代码生成器(独立子包,不 import 运行时依赖)
│   └── generator.go
├── cli/                # gen-mcp-tools 子命令(挂到主项目 rootCmd)
│   └── cli.go
├── http/                # gin 挂载入口
│   └── mount.go
├── config.go           # Config / TokenValidator / ToolFilter / CustomTool / CustomToolFilter / CustomPrompt / CustomPromptFilter / ResponseHandler / ForwardLogger
├── tools_register.go   # ToolSpec/ParamSpec 类型 + 注册与透传逻辑
├── prompts_register.go # CustomPrompt 注册与可见性过滤
├── forward.go          # 回环透传到后端 /api/v1/*
├── auth.go             # requireToken 一刀切鉴权 middleware
├── clientip.go         # 客户端 IP 的 context 注入/读取
├── server.go           # NewServer / HTTPHandler
└── docs/plans/         # 设计与实现文档
```

## 测试

```bash
go test ./...
```

覆盖代码生成(命名规则、路径映射、body 展开、稳定性、重名检测)、透传逻辑、鉴权、工具/Prompt 可见性过滤与挂载入口。

## License

[MIT + No Capture License (MITNC-1.1)](LICENSE) —— SPDX: `LicenseRef-MITNC-1.1`。

MITNC 是一种**源码可用(source-available)**许可证,并非 OSI 认证的开源许可证:条款与 MIT 基本一致,但额外**排除**了对本作品进行「攫取」行为的实体(例如在公开第三方作品上训练通用/基础 AI 模型、却对公众限制同等能力的机构)。被排除方对本仓库不享有任何授权。完整条款见 [LICENSE](LICENSE)。

版权所有 © 2026 wyicwx。
