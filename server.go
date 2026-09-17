// Package mcp 嵌入 modelcontextprotocol/go-sdk server 作为透明网关:将 MCP 客户端的
// API Key 以 Authorization: Bearer <key> 形式转发到本进程的 /api/v1/* HTTP 接口,认证与
// RBAC 完全由后端现有逻辑(middlewares.APIKeyAuth + casbin)承担,MCP 层不做业务鉴权。
package mcp

import (
	"net/http"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewServer 构建注册了全部 ToolsSpec、CustomTools 与 CustomPrompts 的 MCP server(供「不过滤」路径与测试使用)。
// 鉴权不在 server 层做——由 HTTPHandler 用 requireToken middleware 套在 StreamableHTTPHandler
// 外层实现(一刀切要求 Bearer token)。
func NewServer(config *Config) *mcpsdk.Server {
	return newServerWithTools(config, config.ToolsSpec, config.CustomTools, config.CustomPrompts)
}

// newServerWithTools 构建一个注册了指定工具与 Prompt 子集(生成工具 + 自定义工具 + 自定义 Prompt)的 server。
// HTTPHandler 的 getServer 回调按 token 过滤出各类资源的可见子集后调用本函数,
// 为每个新 session 构建独立的 server(注册集由参数决定)。
func newServerWithTools(config *Config, specs []ToolSpec, customTools []CustomTool, customPrompts []CustomPrompt) *mcpsdk.Server {
	var opts *mcpsdk.ServerOptions
	if config.Instructions != "" {
		opts = &mcpsdk.ServerOptions{
			Instructions: config.Instructions,
		}
	}

	s := mcpsdk.NewServer(&mcpsdk.Implementation{
		Name:    config.Name,
		Version: config.Version,
	}, opts)

	registerGeneratedTools(s, config.BackendURL, specs, config.ResponseHandler, config.ForwardLogger, config.BackendHandler)
	registerCustomTools(s, customTools)
	registerCustomPrompts(s, customPrompts)

	return s
}

// HTTPHandler 返回套好一刀切鉴权的 MCP HTTP handler(Streamable HTTP),供 http 层挂载到 /mcp。
// handler 同时覆盖 POST(工具调用)、GET(SSE 广播流)、DELETE(会话终止)。
//
// 新 session 建立时(getServer 回调)据 token 分别调用 ToolFilter / CustomToolFilter / CustomPromptFilter 裁剪
// 对应资源的可见子集,为该 session 构建只注册可见子集的独立 server;真权限仍由后端 casbin 承担。
func HTTPHandler(config *Config) http.Handler {
	h := mcpsdk.NewStreamableHTTPHandler(func(r *http.Request) *mcpsdk.Server {
		specs := config.ToolsSpec
		customs := config.CustomTools
		prompts := config.CustomPrompts

		if config.ToolFilter != nil || config.CustomToolFilter != nil || config.CustomPromptFilter != nil {
			ctx := r.Context() // requireToken 已注入 token 与 user
			token := tokenFromContext(ctx)
			user := userFromContext(ctx)
			if config.ToolFilter != nil {
				specs = visibleTools(ctx, config.ToolFilter, user, token, config.ToolsSpec)
			}
			if config.CustomToolFilter != nil {
				customs = visibleCustomTools(ctx, config.CustomToolFilter, user, token, config.CustomTools)
			}
			if config.CustomPromptFilter != nil {
				prompts = visibleCustomPrompts(ctx, config.CustomPromptFilter, user, token, config.CustomPrompts)
			}
		}

		return newServerWithTools(config, specs, customs, prompts)
	}, &mcpsdk.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})

	return requireToken(config.TokenValidator, h)
}
