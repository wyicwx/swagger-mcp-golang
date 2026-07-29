// Package mcp 嵌入 modelcontextprotocol/go-sdk server 作为透明网关:将 MCP 客户端的
// API Key 以 Authorization: Bearer <key> 形式转发到本进程的 /api/v1/* HTTP 接口,认证与
// RBAC 完全由后端现有逻辑(middlewares.APIKeyAuth + casbin)承担,MCP 层不做业务鉴权。
package mcp

import (
	"net/http"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewServer 构建注册了全部 ToolsSpec 的 MCP server(供「不过滤」路径与测试使用)。
// 鉴权不在 server 层做——由 HTTPHandler 用 requireToken middleware 套在 StreamableHTTPHandler
// 外层实现(一刀切要求 Bearer token)。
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

	registerGeneratedTools(s, config.BackendURL, specs, config.ResponseHandler)

	return s
}

// HTTPHandler 返回套好一刀切鉴权的 MCP HTTP handler(Streamable HTTP),供 http 层挂载到 /mcp。
// handler 同时覆盖 POST(工具调用)、GET(SSE 广播流)、DELETE(会话终止)。
//
// 新 session 建立时(getServer 回调)据 token 调用 ToolFilter 裁剪可见工具集,
// 为该 session 构建只注册可见子集的独立 server;真权限仍由后端 casbin 承担。
func HTTPHandler(config *Config) http.Handler {
	h := mcpsdk.NewStreamableHTTPHandler(func(r *http.Request) *mcpsdk.Server {
		specs := config.ToolsSpec

		if config.ToolFilter != nil {
			token := tokenFromContext(r.Context()) // requireToken 已注入
			specs = visibleTools(r.Context(), config.ToolFilter, token, config.ToolsSpec)
		}

		return newServerWithTools(config, specs)
	}, nil)

	return requireToken(config.TokenValidator, h)
}
