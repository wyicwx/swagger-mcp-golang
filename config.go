package mcp

import "context"

// Config 描述 MCP 网关的构建配置。
type Config struct {
	Name    string
	Version string
	// BackendURL 是回环后端的基地址(如 http://127.0.0.1:8080),tool 透传会拼上 /api/v1/* path。
	BackendURL string
	// TokenValidator 校验 MCP 客户端传入的 Bearer token(API Key)。校验通过后,
	// token 由鉴权 middleware 注入 context,供 tool handler 原样透传给后端。
	// MCP 层不做业务鉴权,RBAC 仍由后端 /api/v1/* 的 APIKeyAuth + casbin 承担。
	TokenValidator TokenValidator
	// ToolsSpec 是对外暴露的 tool 声明表(通常由 gen-mcp-tools 生成)。
	ToolsSpec []ToolSpec
}

// TokenValidator 校验 Bearer token(API Key)是否有效,返回 nil 表示通过。
// 这是 MCP 层唯一的鉴权动作;具体业务权限交由后端处理。
type TokenValidator func(ctx context.Context, token string) error
