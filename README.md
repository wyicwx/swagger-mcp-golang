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
│      └ 按 token 裁剪可见工具 (ToolFilter)         │
│      └ tool handler ──▶ forward                 │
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
- **强制权限穷举** —— 传入声明式权限表后,swagger 里任何未声明权限的路由都会让生成报错,防止漏配。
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
├── config.go           # Config / TokenValidator / ToolFilter
├── tools_register.go   # ToolSpec/ParamSpec 类型 + 注册与透传逻辑
├── forward.go          # 回环透传到后端 /api/v1/*
├── auth.go             # requireToken 一刀切鉴权 middleware
├── clientip.go         # 客户端 IP 的 context 注入/读取
├── server.go           # NewServer / HTTPHandler
└── docs/plans/         # 设计与实现文档
```

## 快速开始

本库被主项目 import 使用。集成分四步。

### 1. 生成工具声明

把 `gen-mcp-tools` 子命令挂到主项目的根命令(示例中根命令名为 `stock`):

```go
import (
    mcpcli "git.nas.hexwoo.com/hexwoo/swagger-mcp-golang/cli"
    "git.nas.hexwoo.com/hexwoo/swagger-mcp-golang/gen"
)

func init() {
    mcpcli.RegisterCLI(rootCmd, mcpcli.WithPermProvider(func() []gen.PermSpec {
        return myperms.All() // 你的声明式权限表(可选)
    }))
}
```

运行生成:

```bash
stock gen-mcp-tools \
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
    perms := loadUserPerms(token)
    var visible []mcp.ToolSpec
    for _, t := range all {
        if t.Resource == "" { // 公开 tool,直接放行
            visible = append(visible, t)
            continue
        }
        if perms.Has(t.Resource, t.Action) {
            visible = append(visible, t)
        }
    }
    return visible
}
```

返回 `nil` 表示全部可见(默认,向后兼容);返回空切片表示全部不可见。

## CLI 参考

`gen-mcp-tools` 子命令 flags:

| Flag | 默认值 | 说明 |
| --- | --- | --- |
| `--swagger` | `internal/http/docs/swagger.json` | swagger 文档路径(Swagger 2.0) |
| `--prefix` | `/web` | 待替换的 API 前缀 |
| `--replace-prefix` | `/api/v1` | 替换后的 API 前缀(透传目标) |
| `--output` | `internal/http/mcp/generated.go` | 产物输出路径 |

`WithPermProvider` 注入声明式权限表后,生成器会把每条路由的 casbin `Resource/Action` 填入 `ToolSpec`,并**强制穷举**:swagger 中任何未在权限表声明的路由都会导致生成失败并列出缺失路径。

## 配置参考

`mcp.Config`:

| 字段 | 说明 |
| --- | --- |
| `Name` / `Version` | MCP server 的实现名与版本(握手返回) |
| `BackendURL` | 回环后端基地址(如 `http://127.0.0.1:8080`),透传会拼上 `/api/v1/*` path |
| `TokenValidator` | 校验客户端 Bearer token 的函数;返回 nil 表示通过。MCP 层**唯一**的鉴权动作 |
| `ToolsSpec` | 对外暴露的 tool 声明表(通常即 `GeneratedTools`) |
| `ToolFilter` | 可选,按 token 过滤可见工具。`nil` 时全量暴露 |

`ToolSpec` 字段:

| 字段 | 说明 |
| --- | --- |
| `Name` | 工具名(生成器按 path+method 启发式推导) |
| `Method` / `Path` | HTTP 方法与已映射路径(`/api/v1/*`,path 参数以 `{name}` 占位) |
| `Desc` | 描述(合并 swagger summary + description) |
| `Resource` / `Action` | casbin obj/act;`Resource==""` 表示公开 tool |
| `Params` | 参数表,`In` 为 `path` / `query` / `body` |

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
