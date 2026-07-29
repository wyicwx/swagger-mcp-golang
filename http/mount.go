// Package http 提供 MCP server 到 gin 引擎的挂载入口。
package http

import (
	mcp "git.nas.hexwoo.com/hexwoo/swagger-mcp-golang"

	"github.com/gin-gonic/gin"
)

// Mount 将 MCP server 注册到 gin 的 /mcp 路径。使用 Any 同时覆盖:
// POST(工具调用,走 requireToken 鉴权)、GET(SSE 广播流)、DELETE(会话终止)。
// injectClientIP 把 gin 解析的客户端 IP 注入请求 context,供 forward 透传给后端。
func Mount(r *gin.Engine, config *mcp.Config) {
	r.Any("/mcp", injectClientIP, gin.WrapH(mcp.HTTPHandler(config)))
}

// injectClientIP 把 c.ClientIP()(已处理 trusted proxy / X-Forwarded-For / X-Real-IP /
// RemoteAddr)注入请求 context,经 go-sdk 的 session context 绑定流到 forward,后者以
// X-Real-IP 发给后端。
func injectClientIP(c *gin.Context) {
	ctx := mcp.WithClientIP(c.Request.Context(), c.ClientIP())

	c.Request = c.Request.WithContext(ctx)
	c.Next()
}
