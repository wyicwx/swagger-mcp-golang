// 本文件是 MCP tool 的声明式消费层(手写,非生成):定义 ToolSpec/ParamSpec 类型与
// generatedTools 的注册逻辑,handler 复用 callBackend 透传到 /api/v1/*。生成器(gen 子包)
// 只产出 generatedTools 的数据,注册与透传逻辑集中于此,便于审计与维护。
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolSpec 描述单个对外 MCP tool 的声明:HTTP 方法/路径/参数,由生成器据 swagger 产出。
// Resource/Action 是该 tool 透传到后端 /api/v1/* 时所需的 casbin 权限,由声明式权限表填入,
// 供 ToolFilter 按当前用户权限裁剪可见性;"" 表示公开 tool(ToolFilter 直接放行)。
type ToolSpec struct {
	Name     string
	Method   string
	Path     string // 已映射到 /api/v1/*,path 参数以 {name} 占位
	Desc     string
	Resource string // casbin obj;"" 表示公开 tool
	Action   string // casbin act(r/u/d/o);Resource=="" 时忽略
	Params   []ParamSpec
}

// ParamSpec 描述 tool 的单个参数。
type ParamSpec struct {
	Name     string
	In       string // path | query | body
	Type     string // JSON Schema 类型
	Desc     string
	Required bool
}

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

// registerGeneratedTools 遍历 generatedTools(由 gen-mcp-tools 生成),注册到 server;
// handler 统一透传到 /api/v1/*,鉴权由后端 APIKeyAuth + casbin 承担。
func registerGeneratedTools(s *mcpsdk.Server, baseURL string, generatedTools []ToolSpec) {
	for _, ts := range generatedTools {
		s.AddTool(&mcpsdk.Tool{
			Name:        ts.Name,
			Description: ts.Desc,
			InputSchema: ts.inputSchema(),
		}, ts.handler(baseURL))
	}
}

// toolInputSchema 是 tool 输入的 JSON Schema。用本地类型而非 google/jsonschema-go 的
// *Schema:go-sdk 的 AddTool 仅要求 InputSchema(any)序列化后顶层 type=="object",本地类型足够。
type toolInputSchema struct {
	Type       string                   `json:"type"`
	Properties map[string]toolInputProp `json:"properties,omitempty"`
	Required   []string                 `json:"required,omitempty"`
}

type toolInputProp struct {
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
}

// inputSchema 把 Params 转为输入 JSON Schema(object + required)。
func (ts ToolSpec) inputSchema() toolInputSchema {
	props := make(map[string]toolInputProp, len(ts.Params))
	var required []string
	for _, p := range ts.Params {
		props[p.Name] = toolInputProp{Type: p.Type, Description: p.Desc}
		if p.Required {
			required = append(required, p.Name)
		}
	}
	return toolInputSchema{Type: "object", Properties: props, Required: required}
}

// handler 返回通用透传 handler:闭包捕获 baseURL,从 Arguments 取参 → 填 path 占位 / 拼
// query / 聚 body,委托 callBackend 回环 /api/v1/*。无 body 参数时传 untyped nil,避免
// forward 把持有 map 类型的 nil interface 误判为非 nil 而发送空请求体。
func (ts ToolSpec) handler(baseURL string) mcpsdk.ToolHandler {
	return func(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
		var args map[string]any
		if req.Params != nil && len(req.Params.Arguments) > 0 {
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return errorResult("参数解析失败: " + err.Error()), nil
			}
		}
		path := ts.Path
		q := url.Values{}
		body := make(map[string]any)
		for _, p := range ts.Params {
			v, ok := args[p.Name]
			if !ok {
				continue
			}
			switch p.In {
			case "path":
				path = strings.ReplaceAll(path, "{"+p.Name+"}", fmt.Sprint(v))
			case "query":
				q.Set(p.Name, fmt.Sprint(v))
			case "body":
				body[p.Name] = v
			}
		}

		var bodyArg any
		if len(body) > 0 {
			bodyArg = body
		}
		return callBackend(ctx, baseURL, ts.Method, path, q.Encode(), bodyArg)
	}
}
