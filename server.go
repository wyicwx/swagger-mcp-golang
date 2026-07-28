// Package mcp 嵌入 gomcp server 作为透明网关：将 MCP 客户端的 API Key 以
// Authorization: Bearer <key> 形式转发到本进程的 /api/v1/* HTTP 接口，认证与 RBAC
// 完全由后端现有逻辑（middlewares.APIKeyAuth + casbin）承担，MCP 层不做业务鉴权。
package mcp

import (
	"sync"

	"github.com/zhangpanda/gomcp"
)

var (
	serverOnce sync.Once
	serverInst *gomcp.Server
)

// Server 返回全局 MCP server 单例（首次调用时构建并注册全部 tool）。
func Server(config *Config) *gomcp.Server {
	serverOnce.Do(func() {
		serverInst = newServer(config)
	})
	return serverInst
}

// newServer 构建 MCP server：挂 SSE 鉴权、Bearer 鉴权（跳过握手），注册各领域 tool。
func newServer(config *Config) *gomcp.Server {
	// WithSSEAuth 必须设置：Streamable HTTP 的 GET /mcp (SSE) 不走 POST 中间件链，
	// 否则任何未认证客户端都能订阅广播流。复用与 POST 一致的 tokenValidator。
	s := gomcp.New(config.Name, config.Version,
		gomcp.WithSSEAuth(gomcp.SSEBearerAuth(config.TokenValidator)))

	s.Use(gomcp.Recovery())
	// BearerAuthSkipHandshake：initialize/ping 免认证（HTTP 客户端握手前不带 token），
	// 其余方法（tools/call 等）要求有效 API Key。
	s.Use(gomcp.BearerAuthSkipHandshake(config.TokenValidator))

	registerGeneratedTools(s, config.ToolsSpec)

	return s
}
