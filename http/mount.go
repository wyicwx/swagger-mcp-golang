// Package http 提供 MCP server 到 gin 引擎的挂载入口。
package http

import (
	mcp "git.nas.hexwoo.com/hexwoo/swagger-mcp-golang"

	"github.com/gin-gonic/gin"
)

// Mount 将 MCP server 的 Streamable HTTP handler 注册到 gin 的 /mcp 路径。
// 使用 Any 同时覆盖 POST（工具调用，走 BearerAuth 中间件）、GET（SSE，由 WithSSEAuth 保护）
// 与 DELETE（会话终止）。
func Mount(r *gin.Engine, config *mcp.Config) {
	r.Any("/mcp", gin.WrapH(mcp.Server(config).Handler()))
}
