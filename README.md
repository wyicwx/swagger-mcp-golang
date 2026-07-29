# swagger-mcp-golang

把 Swagger 2.0 文档一键转成 [MCP](https://modelcontextprotocol.io/) 工具,并以**透明网关**形式把 MCP 客户端(如 Claude)的调用透传到后端已有的 HTTP API。

核心理念:**不重写任何业务逻辑**。MCP 客户端携带的 API Key 经 `Authorization: Bearer <key>` 原样转发到后端 `/api/v1/*`,认证与 RBAC 完全由后端现有逻辑(`APIKeyAuth` + casbin)承担,MCP 层只做 token 透传与工具可见性裁剪,不做业务鉴权。

## 它解决什么问题

后端已经有一套带认证/RBAC 的 REST API(有 swagger 文档)。现在希望让 LLM 通过 MCP 协议调用这些接口,但又不想:

- 手写一堆 MCP tool handler;
- 在 MCP 层重新实现一遍鉴权与权限;
- 维护「接口定义」与「swagger 文档」两份事实来源。

本库用 swagger 文档作为唯一事实来源,生成工具声明,并把真实调用委托回后端——LLM 看到的是 MCP 工具,后端看到的是它一直在处理的 HTTP 请求。

## 工作原理

### 1. 生成时(build-time)

```
swagger.json (Swagger 2.0) ──gen-mcp-tools──▶ generated.go
                                              var GeneratedTools = []ToolSpec{...}
```

`gen-mcp-tools` 解析 swagger.json,按启发式规则为每个 `path × method` 生成一个 `ToolSpec`,产出带 `DO NOT EDIT` 头的 Go 字面量表。路径前缀默认 `/web/* → /api/v1/*`(可配置),使生成产物直接对齐后端 API 路由。

### 2. 运行时(runtime)

```
MCP 客户端 (Claude 等)
   │  POST /mcp   Authorization: Bearer <apikey>
   ▼
┌──────────────────────────────────────────────────┐
│  gin  /mcp   (http.Mount)                        │
│    injectClientIP  ──▶  X-Real-IP                │
│    requireToken    ──▶  校验 API Key,注入 ctx    │
│    StreamableHTTPHandler                         │
│      └ 按 token 裁剪可见工具                      │
│        · 生成工具:ToolFilter                     │
│        · 自定义工具:CustomToolFilter             │
│      └ tool handler 二选一                       │
│        · 生成工具 ──▶ forward(透传后端)         │
│        · 自定义工具 ──▶ 调用方 Handler(本地)   │
└──────────────────────────────────────────────────┘
   │  <Method>  BackendURL + /api/v1/...
   │  Authorization: Bearer <apikey>     (原样透传)
   │  X-Real-IP: <client ip>
   ▼
后端现有 API (/api/v1/*)  ──  APIKeyAuth + Casbin RBAC
```

后端返回统一响应 `{success, code, message, data}`:成功时把 `data` 作为文本回传给 LLM;失败时把 `message` 包成 `isError` 结果返回,让 LLM 自我纠正。

## 核心特性

- **声明式生成** —— swagger 是唯一事实来源,产物稳定可复现(排序后渲染,两次生成字节级一致)。
- **透明网关** —— tool handler 统一透传,鉴权/RBAC 全在后端,MCP 层零业务耦合。
- **按 token 裁剪可见性** —— 每个 session 据当前 token 构建「只注册可见子集」的独立 server(裁剪 `tools/list`,真权限仍由后端 casbin 把关)。
- **自定义工具** —— 除 swagger 生成的工具外,可注册行为完全自定的 tool(本地计算、调外部服务等),不经后端透传,handler 直接由调用方掌控。
- **客户端 IP 透传** —— gin 解析的真实客户端 IP 经 `X-Real-IP` 透传到后端,供审计/风控。
- **一刀切鉴权** —— 所有 HTTP 方法(含 initialize 握手、SSE、会话终止)都强制 Bearer token。

## 目录结构

```
.
├── gen/                # 代码生成器(独立子包,不 import 运行时依赖)
│   └── generator.go
├── cli/                # gen-mcp-tools 子命令(挂到主项目 rootCmd)
│   └── cli.go
├── http/               # gin 挂载入口
│   └── mount.go
├── config.go           # Config / TokenValidator / ToolFilter / CustomTool / CustomToolFilter
├── tools_register.go   # ToolSpec/ParamSpec 类型 + 注册与透传逻辑
├── forward.go          # 回环透传到后端 /api/v1/*
├── auth.go             # requireToken 一刀切鉴权 middleware
├── clientip.go         # 客户端 IP 的 context 注入/读取
├── server.go           # NewServer / HTTPHandler
└── docs/plans/         # 设计与实现文档
```

## 快速开始

本库被主项目 import 使用。集成分四步(后两步可选)。

### 1. 生成工具声明

把 `gen-mcp-tools` 子命令挂到主项目的根命令(示例中根命令名为 `app`):

```go
import (
    mcpcli "git.nas.hexwoo.com/hexwoo/swagger-mcp-golang/cli"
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

    mcp    "git.nas.hexwoo.com/hexwoo/swagger-mcp-golang"
    mcphttp "git.nas.hexwoo.com/hexwoo/swagger-mcp-golang/http"
    "github.com/gin-gonic/gin"
)

func main() {
    config := &mcp.Config{
        Name:       "myapp-mcp",
        Version:    "1.0.0",
        BackendURL: "http://127.0.0.1:8080", // 回环后端基地址
        ToolsSpec:  mcp.GeneratedTools,      // 由 gen-mcp-tools 生成
        TokenValidator: func(ctx context.Context, token string) error {
            return myauth.VerifyAPIKey(token) // 校验 API Key,复用现有逻辑
        },
    }

    r := gin.Default()
    mcphttp.Mount(r, config) // 挂到 /mcp(POST/GET/DELETE)
    r.Run(":8080")
}
```

### 3.(可选)按权限裁剪可见工具

`ToolFilter` 让你按当前 token 决定该 session 能看到哪些工具。仅影响 `tools/list` 的可见性,**真正的调用鉴权仍由后端 casbin 承担**。

```go
config.ToolFilter = func(ctx context.Context, token string, all []mcp.ToolSpec) []mcp.ToolSpec {
    allowed := allowedToolNames(token) // 据业务权限返回允许的工具名集合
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

### 4.(可选)自定义后端响应处理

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

### 5.(可选)注册自定义工具

除了由 swagger 生成的工具,你还可以注册行为完全自定的 tool——它们**不经后端透传**,handler 直接由你掌控。适用于本地计算、调用外部服务、多源聚合等不依赖后端 `/api/v1/*` 的场景。

`CustomTool` 持有 go-sdk 的原生 `*mcp.Tool` 与 `ToolHandler`,你可以完整控制工具声明(含 `InputSchema`/`OutputSchema`/`Title` 等)与返回结果:

```go
import (
    mcp    "git.nas.hexwoo.com/hexwoo/swagger-mcp-golang"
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
config.CustomToolFilter = func(ctx context.Context, token string, all []mcp.CustomTool) []mcp.CustomTool {
    allowed := allowedCustomToolNames(token)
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

## CLI 参考

`gen-mcp-tools` 子命令 flags:

| Flag | 默认值 | 说明 |
| --- | --- | --- |
| `--swagger` | `internal/http/docs/swagger.json` | swagger 文档路径(Swagger 2.0) |
| `--prefix` | `/web` | 待替换的 API 前缀 |
| `--replace-prefix` | `/api/v1` | 替换后的 API 前缀(透传目标) |
| `--output` | `internal/http/mcp/generated.go` | 产物输出路径 |

## 配置参考

`mcp.Config`:

| 字段 | 说明 |
| --- | --- |
| `Name` / `Version` | MCP server 的实现名与版本(握手返回) |
| `BackendURL` | 回环后端基地址(如 `http://127.0.0.1:8080`),透传会拼上 `/api/v1/*` path |
| `TokenValidator` | 校验客户端 Bearer token 的函数;返回 nil 表示通过。MCP 层**唯一**的鉴权动作 |
| `ToolsSpec` | 对外暴露的 tool 声明表(通常即 `GeneratedTools`) |
| `ToolFilter` | 可选,按 token 过滤可见工具。`nil` 时全量暴露 |
| `CustomTools` | 可选,行为自定的 tool 集合(不经后端透传)。与 `ToolsSpec` 独立注册,可并存 |
| `CustomToolFilter` | 可选,按 token 过滤自定义工具的可见性。`nil` 时全量暴露,与 `ToolFilter` 互不影响 |
| `ResponseHandler` | 可选,把后端响应转成回传 LLM 的文本并判定成败。`nil` 时用 `DefaultResponseHandler` |

`ToolSpec` 字段:

| 字段 | 说明 |
| --- | --- |
| `Name` | 工具名(生成器按 path+method 启发式推导) |
| `Method` / `Path` | HTTP 方法与已映射路径(`/api/v1/*`,path 参数以 `{name}` 占位) |
| `Desc` | 描述(合并 swagger summary + description) |
| `Params` | 参数表,`In` 为 `path` / `query` / `body` |

`CustomTool` 字段:

| 字段 | 说明 |
| --- | --- |
| `Tool` | go-sdk 原生 `*mcpsdk.Tool`(含 `Name`/`Description`/`InputSchema`/`OutputSchema` 等) |
| `Handler` | go-sdk 原生 `mcpsdk.ToolHandler`,行为完全由调用方掌控,不经后端透传 |

## 工具命名规则

生成器据(已映射的)path + method 推导全局唯一的工具名 `<resource...>_<action>`:

| Swagger 路径 | Method | 生成名 | 说明 |
| --- | --- | --- | --- |
| `/web/products` | GET | `products_list` | 集合 → list |
| `/web/products` | POST | `products_create` | |
| `/web/products/{id}` | GET | `products_get` | 单资源(path 末段为 `{param}`) → get |
| `/web/products/{id}` | DELETE | `products_delete` | |
| `/web/products/import` | POST | `products_import` | 动作词末段(import/retry/download/send 等) |
| `/web/users/{id}/keys` | GET | `users_keys_list` | 嵌套集合 → list |

- HTTP method → CRUD 动作:`GET→get/list`、`POST→create`、`PUT/PATCH→update`、`DELETE→delete`。
- GET 时按末段是否为 `{param}` 区分单资源(get)与集合(list)。
- 重名会在生成时报错,保证全局唯一。
- 连字符 `-` 转下划线,不归一化单复数(保唯一、保可读)。

## 设计决策

- **MCP 层不做业务鉴权** —— token 原样透传,后端 `APIKeyAuth` + casbin 是唯一权限事实来源。`ToolFilter` 只优化可见性(避免给 LLM 灌一堆无权调用的工具),不等于授权。
- **生成器与运行时解耦** —— `gen` 子包不 import 运行时依赖,避免把 MCP SDK 拉进 build-time 工具链。产物是纯 Go 字面量,经 `gofmt` 格式化。
- **每个 session 独立 server** —— `HTTPHandler` 的 `getServer` 回调据 token 裁剪可见子集后构建独立 server,隔离不同客户端的工具视图。
- **稳定产物** —— paths、methods、properties 全部排序后渲染,二次生成字节级一致,便于 code review 与 diff。

## 测试

```bash
go test ./...
```

覆盖代码生成(命名规则、路径映射、body 展开、稳定性、重名检测)、透传逻辑、鉴权、工具可见性过滤与挂载入口。

## License

内部项目,版权归 hexwoo 所有。
