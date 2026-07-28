// Package mcp 嵌入 modelcontextprotocol/go-sdk server 作为透明网关:将 MCP 客户端的
// API Key 以 Authorization: Bearer <key> 形式转发到本进程的 /api/v1/* HTTP 接口,认证与
// RBAC 完全由后端现有逻辑(middlewares.APIKeyAuth + casbin)承担,MCP 层不做业务鉴权。
package mcp

import (
	"net/http"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewServer 构建 MCP server 并注册全部 tool。鉴权不在 server 层做——由 HTTPHandler
// 用 requireToken middleware 套在 StreamableHTTPHandler 外层实现(一刀切要求 Bearer token)。
func NewServer(config *Config) *mcpsdk.Server {
	s := mcpsdk.NewServer(&mcpsdk.Implementation{
		Name:    config.Name,
		Version: config.Version,
	}, nil)

	registerGeneratedTools(s, config.BackendURL, config.ToolsSpec)

	return s
}

// HTTPHandler 返回套好一刀切鉴权的 MCP HTTP handler(Streamable HTTP),供 http 层挂载到 /mcp。
// handler 同时覆盖 POST(工具调用)、GET(SSE 广播流)、DELETE(会话终止)。
func HTTPHandler(config *Config) http.Handler {
	s := NewServer(config)
	h := mcpsdk.NewStreamableHTTPHandler(func(_ *http.Request) *mcpsdk.Server {
		return s
	}, nil)

	return requireToken(config.TokenValidator, h)
}
