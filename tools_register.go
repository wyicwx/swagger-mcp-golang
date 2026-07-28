// 本文件是 MCP tool 的声明式消费层(手写,非生成):定义 ToolSpec/ParamSpec 类型与
// generatedTools 的注册逻辑,handler 复用 callBackend 透传到 /api/v1/*。生成器(gen 子包)
// 只产出 generatedTools 的数据,注册与透传逻辑集中于此,便于审计与维护。
package mcp

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/zhangpanda/gomcp"
)

// ToolSpec 描述单个对外 MCP tool 的声明:HTTP 方法/路径/参数,由生成器据 swagger 产出。
type ToolSpec struct {
	Name   string
	Method string
	Path   string // 已映射到 /api/v1/*,path 参数以 {name} 占位
	Desc   string
	Params []ParamSpec
}

// ParamSpec 描述 tool 的单个参数。
type ParamSpec struct {
	Name     string
	In       string // path | query | body
	Type     string // JSON Schema 类型
	Desc     string
	Required bool
}

// registerGeneratedTools 遍历 generatedTools(由 gen-mcp-tools 生成),用 RegisterToolRaw
// 注册;handler 统一透传到 /api/v1/*,鉴权由后端 APIKeyAuth + casbin 承担。
func registerGeneratedTools(s *gomcp.Server, generatedTools []ToolSpec) {
	for _, ts := range generatedTools {
		s.RegisterToolRaw(ts.Name, ts.Desc, ts.inputSchema(), ts.handler())
	}
}

// inputSchema 把 Params 转为 gomcp 的输入 JSONSchema(object + required)。
func (ts ToolSpec) inputSchema() gomcp.JSONSchema {
	props := make(map[string]gomcp.JSONSchema, len(ts.Params))
	var required []string
	for _, p := range ts.Params {
		props[p.Name] = gomcp.JSONSchema{
			Type:        p.Type,
			Description: p.Desc,
		}
		if p.Required {
			required = append(required, p.Name)
		}
	}
	return gomcp.JSONSchema{
		Type:       "object",
		Properties: props,
		Required:   required,
	}
}

// handler 返回通用透传 handler:从 ctx.Args() 取参 → 填 path 占位 / 拼 query / 聚 body,
// 委托 [callBackend] 回环 /api/v1/*。无 body 参数时传 untyped nil,避免 [forward] 把持有
// map 类型的 nil interface 误判为非 nil 而发送空请求体。
func (ts ToolSpec) handler() gomcp.HandlerFunc {
	return func(ctx *gomcp.Context) (*gomcp.CallToolResult, error) {
		args := ctx.Args()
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
		return callBackend(ctx, ts.Method, path, q.Encode(), bodyArg)
	}
}
