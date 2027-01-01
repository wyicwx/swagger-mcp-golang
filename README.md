# swagger-mcp-golang

[![License: MITNC](https://img.shields.io/badge/License-MITNC--1.1-blue.svg)](LICENSE)
[![Go Version](https://img.shields.io/github/go-mod/go-version/wyicwx/swagger-mcp-golang)](go.mod)
[![Go Reference](https://pkg.go.dev/badge/github.com/wyicwx/swagger-mcp-golang.svg)](https://pkg.go.dev/github.com/wyicwx/swagger-mcp-golang)

**English** | [简体中文](README.zh-CN.md)

> Turn a Swagger 2.0 document into [MCP](https://modelcontextprotocol.io/) tools with one command, and expose your existing HTTP API to LLMs as a **transparent gateway**.

`swagger-mcp-golang` is a Go **library** (not a standalone binary) based on [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) that embeds an MCP server into your own gin process. It rewrites zero business logic: the API Key carried by the MCP client is forwarded verbatim as `Authorization: Bearer <key>` to the backend `/api/v1/*`, and authentication/RBAC is handled entirely by the backend's existing logic (`APIKeyAuth` + casbin). The MCP layer only passes the token through and trims tool visibility.

## Table of Contents

- [Problem it Solves](#problem-it-solves)
- [How it Works](#how-it-works)
- [Features](#features)
- [Installation](#installation)
- [Quick Start](#quick-start)
- [CLI Reference](#cli-reference)
- [Configuration Reference](#configuration-reference)
- [Tool Naming Rules](#tool-naming-rules)
- [Body Params & Nested Structures](#body-params--nested-structures)
- [Forward Logging & Observability](#forward-logging--observability)
- [Design Decisions](#design-decisions)
- [Project Layout](#project-layout)
- [Testing](#testing)
- [License](#license)

## Problem it Solves

You already have a REST API with authentication and RBAC (and a swagger document). Now you want LLMs to call those endpoints over MCP, but you'd rather not:

- Hand-write a pile of MCP tool handlers;
- Re-implement authentication and permissions in the MCP layer;
- Maintain two sources of truth — "endpoint definitions" and "the swagger document".

This library uses the swagger document as the single source of truth to generate tool declarations, and delegates the actual calls back to the backend — the LLM sees MCP tools, the backend sees the HTTP requests it has always handled.

## How it Works

### 1. Build time

```
swagger.json (Swagger 2.0) ──gen-mcp-tools──▶ generated.go
                                              var GeneratedTools = []ToolSpec{...}
```

`gen-mcp-tools` parses swagger.json and generates one `ToolSpec` per `path × method` using heuristic rules, producing a Go literal table with a `DO NOT EDIT` header. The path prefix defaults to `/web/* → /api/v1/*` (configurable) so the generated output lines up directly with the backend API routes.

### 2. Runtime

```
MCP client (desktop app, IDE plugin, agent, etc.)
   │  POST /mcp   Authorization: Bearer <apikey>
   ▼
┌──────────────────────────────────────────────────┐
│  gin  /mcp   (http.Mount)                        │
│    injectClientIP  ──▶  X-Real-IP                │
│    requireToken    ──▶  validate API key, inject │
│    StreamableHTTPHandler                         │
│      └ trim visible resources by token           │
│        · generated tools: ToolFilter             │
│        · custom tools:    CustomToolFilter       │
│        · custom prompts: CustomPromptFilter      │
│      └ tool handler, one of two                  │
│        · generated tool ──▶ forward (to backend) │
│        · custom tool    ──▶ caller's Handler     │
└──────────────────────────────────────────────────┘
   │  <Method>  BackendURL + /api/v1/...
   │  Authorization: Bearer <apikey>     (verbatim)
   │  X-Real-IP: <client ip>
   ▼
   forward, two execution paths (decided by Config.BackendHandler):
     · nil      ──▶ httpClient.Do network loopback (default)
     · non-nil  ──▶ ResponseRecorder + ServeHTTP in-process (no TCP loopback)
   ▼
Existing backend API (/api/v1/*)  ──  APIKeyAuth + Casbin RBAC
```

The backend returns a unified response `{success, code, message, data}`: on success, `data` is returned to the LLM as text; on failure, `message` is wrapped in an `isError` result so the LLM can self-correct.

## Features

- **Declarative generation** — swagger is the single source of truth; output is stable and reproducible (sorted before rendering, byte-identical across runs).
- **Transparent gateway** — tool handlers forward uniformly; auth/RBAC stays in the backend with zero business coupling in the MCP layer.
- **Optional in-process forwarding** — when `BackendHandler` is non-nil, forwarding uses `ResponseRecorder` + `ServeHTTP` to call a same-process handler directly (usually the very gin engine mounting MCP), skipping the TCP loopback round trip; `nil` uses the default HTTP network loopback (backward compatible). The auth constraint is unchanged.
- **Per-token visibility trimming** — each session builds an independent server that registers only the visible subset (trimming `tools/list` / `prompts/list`; real permissions are still enforced by backend casbin).
- **Custom tools** — in addition to swagger-generated tools, you can register fully custom tools (local computation, external services, etc.) that bypass backend forwarding with handlers you control.
- **Custom prompts** — register MCP prompt templates (preset system prompts, business workflow orchestration, etc.) with per-token visibility trimming, independent of the tool system.
- **Recursive expansion of nested params** — nested object/array body structures are expanded into JSON Schema with a depth cap to guard against self-referential infinite recursion; `--raw-json-body` downgrades the body to a JSON string argument to get around strict backend validation.
- **Observable forwarding** — the `ForwardLogger` hook prints a full request snapshot (method/URL/headers/body) before each forward; the default implementation automatically masks `Authorization`.
- **Client IP passthrough** — the real client IP resolved by gin is passed to the backend via `X-Real-IP` for auditing and risk control.
- **Blanket authentication** — every HTTP method (including the initialize handshake, SSE, and session termination) requires a Bearer token.

## Installation

Requires Go 1.26+, gin, and [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) v1.7+.

```bash
go get github.com/wyicwx/swagger-mcp-golang
```

## Quick Start

This library is imported by your main project. Integration has seven steps; the first two (generate and mount) are required, the rest are optional.

### 1. Generate tool declarations

Attach the `gen-mcp-tools` subcommand to your project's root command (named `app` in the example):

```go
import (
    mcpcli "github.com/wyicwx/swagger-mcp-golang/cli"
)

func init() {
    mcpcli.RegisterCLI(rootCmd)
}
```

Run the generator:

```bash
app gen-mcp-tools \
  --swagger path/to/swagger.json \
  --output  internal/mcp/generated.go \
  --prefix  /web \
  --replace-prefix /api/v1
```

The output `generated.go` exposes `var GeneratedTools = []swaggerMcp.ToolSpec{...}` for the runtime to reference.

### 2. Mount the MCP gateway on gin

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
        BackendURL: "http://127.0.0.1:8080", // loopback backend base URL
        ToolsSpec:  generated.GeneratedTools, // produced by gen-mcp-tools
        TokenValidator: func(ctx context.Context, token string) (any, context.Context, error) {
            user, err := myauth.VerifyAPIKey(token) // validate the API key, reusing existing logic
            return user, ctx, err // the returned user is injected into ctx as a permission dimension for ToolFilter/CustomToolFilter
        },
    }

    r := gin.Default()
    mcphttp.Mount(r, config) // mounted at /mcp (POST/GET/DELETE)
    r.Run(":8080")
}
```

### 3. (Optional) In-process forwarding, skip the network loopback

The configuration above uses the HTTP network loopback (even in-process, it takes a TCP detour). If the backend is the **same gin process**, pass `r` directly as `BackendHandler`; forwarding then completes in-process via `httptest.ResponseRecorder` + `ServeHTTP` without a network request:

```go
config := &mcp.Config{
    // ...
    BackendURL:     "http://127.0.0.1:8080", // in in-process mode only used to build req.URL.Host, never connected to
    BackendHandler: r,                        // the same gin engine, called in-process
}

r := gin.Default()
mcphttp.Mount(r, config)
r.Run(":8080")
```

When `BackendHandler` is `nil` the default network loopback is used (backward compatible). Both paths share the same constructed request (including the `Authorization`/`Content-Type`/`X-Real-IP` headers), and the auth constraint is unchanged — the in-process path also carries only the Bearer token, and business auth is still handled by that handler's internal `APIKeyAuth` + casbin.

**Client IP still works** — in-process calls bypass the network listener, so the forwarded request's `RemoteAddr` would be empty and gin's `ClientIP()` would fail to resolve an IP. The library already fills `RemoteAddr` with the loopback placeholder `127.0.0.1:0` (a trusted source under gin's default `trustedProxies`) on the in-process path, so the backend's `c.ClientIP()` can trust and read the forwarded `X-Real-IP` with no extra work on your side. If you have changed gin's `SetTrustedProxies` (e.g. no longer trusting `127.0.0.1`), make sure that loopback address is still trusted; otherwise `ClientIP()` degrades to returning the placeholder.

> [!NOTE]
> `BackendHandler` is usually the same `r` that mounts `/mcp`, but **do not** set it to a handler that recurses back into `/mcp` — it should only handle the backend's `/api/v1/*` routes. `gin.Engine` satisfies `http.Handler` and can be passed directly.

### 4. (Optional) Trim visible tools by permission

`ToolFilter` lets you decide which tools the session can see based on the current token. It only affects `tools/list` visibility — **real call authorization is still enforced by backend casbin**.

```go
config.ToolFilter = func(ctx context.Context, user any, token string, all []mcp.ToolSpec) []mcp.ToolSpec {
    allowed := allowedToolNames(user) // return the set of allowed tool names based on business permissions (user or token)
    var visible []mcp.ToolSpec
    for _, t := range all {
        if allowed.Has(t.Name) {
            visible = append(visible, t)
        }
    }
    return visible
}
```

Returning `nil` means everything is visible (default, backward compatible); returning an empty slice means nothing is visible.

### 5. (Optional) Custom backend response handling

`ResponseHandler` decides how to turn the backend HTTP response into text for the LLM. The default `DefaultResponseHandler` assumes the backend returns the unified `{success, code, message, data}` response; if your backend uses a different shape, provide your own:

```go
config.ResponseHandler = func(ctx context.Context, body []byte, statusCode int) (string, bool) {
    var r myapp.Response // your backend's unified response type
    if err := json.Unmarshal(body, &r); err != nil {
        return "failed to parse response", false
    }
    if r.Errno != 0 {
        return r.Errmsg, false // failure text, isError result
    }
    return string(r.Data), true // success text, normal result
}
```

`ok=true` produces a normal result; `ok=false` produces an `isError` result (letting the LLM self-correct instead of hitting a protocol error). When unset, `DefaultResponseHandler` is used (backward compatible).

### 6. (Optional) Register custom tools

Besides swagger-generated tools, you can register fully custom tools — they **bypass backend forwarding** and the handler is entirely under your control. Use them for local computation, external service calls, multi-source aggregation, and anything else that doesn't depend on the backend `/api/v1/*`.

`CustomTool` holds go-sdk's native `*mcp.Tool` and `ToolHandler`, giving you full control over the tool declaration (`InputSchema`/`OutputSchema`/`Title`, etc.) and the result:

```go
import (
    mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

config.CustomTools = []mcp.CustomTool{
    {
        Tool: &mcpsdk.Tool{
            Name:        "now",
            Description: "Return the current local time",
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

Custom tools and generated tools (`ToolsSpec`) are registered independently and can coexist. To trim custom tool visibility by token, use `CustomToolFilter`, which is isomorphic to `ToolFilter`:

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

When `CustomToolFilter` is `nil` everything is visible (default, backward compatible); it does not affect `ToolFilter`. Custom tools keep the "no business auth in the MCP layer" constraint — if you need auth, handle it inside `Handler` yourself.

### 7. (Optional) Register custom prompts

Besides tools, you can register MCP prompt templates — preset system prompts, business workflow orchestration, troubleshooting guides, and so on. `CustomPrompt` holds go-sdk's native `*mcpsdk.Prompt` and `PromptHandler`, and can declare arguments that clients supply on `prompts/get`:

```go
config.CustomPrompts = []mcp.CustomPrompt{
    {
        Prompt: &mcpsdk.Prompt{
            Name:        "code-review",
            Description: "Generate a code review prompt",
            Arguments: []*mcpsdk.PromptArgument{
                {Name: "language", Description: "Programming language", Required: true},
            },
        },
        Handler: func(ctx context.Context, req *mcpsdk.GetPromptRequest) (*mcpsdk.GetPromptResult, error) {
            lang := ""
            if req.Params != nil { // arguments are supplied by the client on prompts/get
                lang = req.Params.Arguments["language"]
            }
            return &mcpsdk.GetPromptResult{
                Description: "Code review prompt",
                Messages: []*mcpsdk.PromptMessage{
                    {Role: "user", Content: &mcpsdk.TextContent{Text: "Please review the following code in " + lang + "..."}},
                },
            }, nil
        },
    },
}
```

Isomorphic to `ToolFilter` / `CustomToolFilter`, `CustomPromptFilter` trims prompt visibility by token:

```go
config.CustomPromptFilter = func(ctx context.Context, user any, token string, all []mcp.CustomPrompt) []mcp.CustomPrompt {
    return visiblePromptsFor(user, all) // nil = all visible; empty slice = none visible
}
```

Additionally, `Config.Instructions` sets the MCP server's global system instructions, returned to the client during the initialize handshake.

## CLI Reference

`gen-mcp-tools` flags:

| Flag | Default | Description |
| --- | --- | --- |
| `--swagger` | `internal/http/docs/swagger.json` | Path to the swagger document (Swagger 2.0) |
| `--prefix` | `/web` | API prefix to be replaced |
| `--replace-prefix` | `/api/v1` | Replacement API prefix (forwarding target) |
| `--output` | `internal/http/mcp/generated.go` | Output path for the generated file |
| `--raw-json-body` | `false` | Downgrade body params to a JSON string argument (hides the structure from the LLM; the runtime handler restores it automatically). See [Body Params & Nested Structures](#body-params--nested-structures) |

## Configuration Reference

### `mcp.Config`

| Field | Description |
| --- | --- |
| `Name` / `Version` | MCP server implementation name and version (returned in the handshake) |
| `Instructions` | Optional global system instructions for the MCP server, returned to the client during the initialize handshake |
| `BackendURL` | Loopback backend base URL (e.g. `http://127.0.0.1:8080`); forwarding appends the `/api/v1/*` path. In in-process mode only used to build `req.URL.Host`, never connected to |
| `BackendHandler` | Optional in-process backend handler (usually the same-process gin engine). When non-`nil`, forwarding calls it directly via `ResponseRecorder` + `ServeHTTP`, skipping the TCP loopback; `nil` uses the default HTTP network loopback (backward compatible). The auth constraint is unchanged |
| `TokenValidator` | Validates the client's Bearer token; returns `(user, ctx, error)`, `error==nil` means pass. The returned `user` is injected into ctx as a permission dimension for `ToolFilter`/`CustomToolFilter`/`CustomPromptFilter`. The **only** auth action in the MCP layer |
| `ToolsSpec` | The exposed tool declaration table (usually `GeneratedTools` from `gen-mcp-tools`) |
| `ToolFilter` | Optional, filters visible tools by token. `nil` exposes everything |
| `CustomTools` | Optional, fully custom tools that bypass backend forwarding. Registered independently of `ToolsSpec`; they can coexist |
| `CustomToolFilter` | Optional, filters custom tool visibility by token. `nil` exposes everything; does not affect `ToolFilter` |
| `CustomPrompts` | Optional, fully custom prompt templates. Registered independently of `ToolsSpec`/`CustomTools`; all three can coexist |
| `CustomPromptFilter` | Optional, filters custom prompt visibility by token. `nil` exposes everything; does not affect `ToolFilter`/`CustomToolFilter` |
| `ResponseHandler` | Optional, converts the backend response into text for the LLM and decides success/failure. `nil` uses `DefaultResponseHandler` |
| `ForwardLogger` | Optional, called with a `ForwardRequestInfo` (method/URL/headers/body) before each forwarded request, for logging/metrics. `nil` is silent. Only applies to generated tools (custom tools are not forwarded). `DefaultForwardLogger` masks the token automatically |

### `ToolSpec`

| Field | Description |
| --- | --- |
| `Name` | Tool name (derived heuristically by the generator from path + method) |
| `Method` / `Path` | HTTP method and mapped path (`/api/v1/*`, path params as `{name}` placeholders) |
| `Desc` | Description (swagger summary + description merged) |
| `Params` | Parameter table, `In` is one of `path` / `query` / `body` |

### `ParamSpec`

| Field | Description |
| --- | --- |
| `Name` / `In` / `Type` / `Desc` / `Required` | Parameter name, location (`path`/`query`/`body`), JSON Schema type, description, required flag |
| `Properties` | Describes an object's fields (`[]ParamSpec`, aligned with JSON Schema `properties`); non-empty only when `Type=object` |
| `Items` | Describes a single array element (`*ParamSpec`, aligned with JSON Schema `items`); non-empty only when `Type=array` |
| `JSONString` | Marks this body param as a "JSON string argument": exposed to the LLM as `type:string`, the handler restores the structure via `json.Unmarshal`. Produced by `--raw-json-body` |

### `CustomTool`

| Field | Description |
| --- | --- |
| `Tool` | go-sdk native `*mcpsdk.Tool` (`Name`/`Description`/`InputSchema`/`OutputSchema`, etc.) |
| `Handler` | go-sdk native `mcpsdk.ToolHandler`, fully controlled by the caller, not forwarded to the backend |

### `CustomPrompt`

| Field | Description |
| --- | --- |
| `Prompt` | go-sdk native `*mcpsdk.Prompt` (`Name`/`Description`/`Arguments`, etc.) |
| `Handler` | go-sdk native `mcpsdk.PromptHandler`, rendering logic fully controlled by the caller |

## Tool Naming Rules

The generator derives a globally unique tool name `<resource...>_<action>` from the (mapped) path + method:

| Swagger path | Method | Generated name | Notes |
| --- | --- | --- | --- |
| `/web/products` | GET | `products_list` | Collection (last segment ends with `s`) → list |
| `/web/products` | POST | `products_create` | |
| `/web/products/{id}` | GET | `products_by_id_get` | Single resource → get; the `{param}` segment is kept as `by_<param>` |
| `/web/products/{id}` | DELETE | `products_by_id_delete` | |
| `/web/products/import` | POST | `products_import` | Action verb as last segment (import/retry/download/send, etc.) |
| `/web/users/{id}/keys` | GET | `users_by_id_keys_list` | Nested collection → list |

- HTTP method → CRUD action: `GET→get/list`, `POST→create`, `PUT/PATCH→update`, `DELETE→delete`.
- For GET, a trailing `{param}` means a single resource (get), otherwise a collection (list); when the last segment is not a `{param}`, a trailing `s` decides (`products` → list, `profile` → get).
- `{param}` segments are kept as `by_<param>` placeholders so `/a/{id}/b` and `/a/b` stay distinguishable (they would otherwise collide) while preserving the REST semantics of "locate a sub-resource by a field".
- Duplicate names fail at generation time, guaranteeing global uniqueness.
- Hyphens `-` become underscores; singular/plural forms are not normalized (for uniqueness and readability).

## Body Params & Nested Structures

The generator expands the request body from swagger into a structured JSON Schema, and the runtime handler reassembles the LLM-supplied arguments into a request body to forward to the backend.

**Recursive expansion of nested structures** — an object's fields are expanded into `properties`, and an array's element structure goes into `items` (not `properties` — this is required by the JSON Schema spec; array element structures must use `items`). Expansion depth is capped by `maxBodySchemaDepth` (=3); beyond the cap the structure degrades to an opaque `object` annotated "nesting too deep, omitted" in the description. Self-referential structures (e.g. `ProductAttribute` containing `array<ProductAttribute>`) keep a `$ref` at deeper positions, truncated by cycle detection to prevent infinite recursion.

**`--raw-json-body` downgrade** — when the backend validates extremely strictly and a structured schema constrains the LLM more than it helps, this flag downgrades body params to a "JSON string argument": the LLM sees only `type:string` (with the `JSONString` marker) and passes a raw JSON text, which the runtime handler restores to the real structure via recursive `json.Unmarshal` in `decodeBodyParam` before forwarding.

- The downgrade triggers selectively based on **field structural complexity** (only non-primitive body fields are downgraded, keeping simple fields as structured input); once triggered, the field becomes a single `type:string + JSONString` param and is not expanded further.
- A downgrade point can appear at any nesting depth; `decodeBodyParam` drills down along `properties`/`items` and restores each embedded JSONString value. If restoration fails (invalid JSON), the original value is passed through leniently for the backend to validate — no hard error at this layer.
- When the schema has no properties at all, the downgrade produces a single `body` param whose restored value becomes the entire request body (not wrapped under a `body` key, so the backend doesn't receive `{"body":{...}}`).

**formData endpoints are skipped** — the runtime only supports JSON forwarding, so endpoints with `multipart/formData` params (file uploads, etc.) are skipped entirely at generation time, avoiding empty shell tools with no file input.

**Free-form objects** — objects without explicit field definitions such as `map[string]any` render a schema with `additionalProperties: true` so the LLM knows arbitrary keys are allowed (otherwise strict clients misread `{"type":"object"}` as accepting only the empty object).

## Forward Logging & Observability

The `ForwardLogger` hook is called **before** each forwarded request with a full request snapshot, for logging or metrics:

```go
import "log"

config.ForwardLogger = func(ctx context.Context, info mcp.ForwardRequestInfo) {
    log.Printf("[forward] %s %s", info.Method, info.URL)
}
```

`ForwardRequestInfo` contains `Method`, `URL` (with query), `Headers` (including `Authorization`/`Content-Type`/`X-Real-IP`), and `Body` (the serialized request body). `nil` is silent (default, backward compatible). Only applies to generated tools (forwarded via `forward`) — custom tools are not forwarded and do not trigger it.

You can also use the built-in `mcp.DefaultForwardLogger`, which prints the full request on one line via the standard `log` package and **automatically masks `Authorization` as `Bearer ***`** to keep plaintext tokens out of your logs:

```go
config.ForwardLogger = mcp.DefaultForwardLogger
// Sample output:
// [mcp-forward] POST http://127.0.0.1:8080/api/v1/products?k=v Authorization=*** Content-Type=application/json X-Real-IP=203.0.113.7 body={"name":"Gadget"}
```

## Design Decisions

- **No business auth in the MCP layer** — the token is passed through verbatim; backend `APIKeyAuth` + casbin is the single source of truth for permissions. `ToolFilter` only optimizes visibility (avoiding flooding the LLM with tools it can't call) and is not authorization.
- **Generator decoupled from runtime** — the `gen` subpackage does not import runtime dependencies, keeping the MCP SDK out of the build-time toolchain. The output is a pure Go literal, formatted with `gofmt`.
- **Independent server per session** — `HTTPHandler`'s `getServer` callback builds an independent server per session after trimming the visible subset, isolating tool views between clients.
- **Extensible permission dimension** — the `user` returned by `TokenValidator` is injected into ctx, and `ToolFilter`/`CustomToolFilter`/`CustomPromptFilter` trim visibility based on it (not just the token). Call authorization stays with backend casbin; this layer only optimizes visibility.
- **Nesting follows the JSON Schema spec** — array element structures use `items`, object fields use `properties`, with a depth cap and cycle detection as dual safeguards; `--raw-json-body` provides an escape hatch between structured schemas and strict backend validation.
- **Stable output** — paths, methods, and properties are all sorted before rendering; regenerating yields byte-identical output, which keeps code review and diffs clean.

## Project Layout

```
.
├── gen/                # Code generator (standalone subpackage, imports no runtime deps)
│   └── generator.go
├── cli/                # gen-mcp-tools subcommand (attached to the host project's rootCmd)
│   └── cli.go
├── http/                # gin mount entry point
│   └── mount.go
├── config.go           # Config / TokenValidator / ToolFilter / CustomTool / CustomToolFilter / CustomPrompt / CustomPromptFilter / ResponseHandler / ForwardLogger
├── tools_register.go   # ToolSpec/ParamSpec types + registration and forwarding logic
├── prompts_register.go # CustomPrompt registration and visibility filtering
├── forward.go          # Loopback forwarding to the backend /api/v1/*
├── auth.go             # requireToken blanket-auth middleware
├── clientip.go         # Client IP context injection/read
├── server.go           # NewServer / HTTPHandler
└── docs/plans/         # Design and implementation documents
```

## Testing

```bash
go test ./...
```

Covers code generation (naming rules, path mapping, body expansion, stability, duplicate detection), forwarding logic, auth, tool/prompt visibility filtering, and the mount entry point.

## License

[MIT + No Capture License (MITNC-1.1)](LICENSE) — SPDX: `LicenseRef-MITNC-1.1`.

MITNC is a **source-available** license, not an OSI-approved open-source license: its terms are essentially MIT, but it additionally **excludes** entities that "capture" the work (e.g. organizations that train general-purpose/foundation AI models on publicly available third-party works while withholding equivalent capabilities from the public). Excluded parties receive no license to this repository. See [LICENSE](LICENSE) for the full terms.

Copyright © 2026 wyicwx.
