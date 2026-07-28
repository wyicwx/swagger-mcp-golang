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
	// ToolFilter 可选:按 token 过滤对外暴露的工具。nil 时全量暴露(默认行为,向后兼容)。
	// 由调用方实现:MCP 层不预设角色/token/黑名单任何规则模型。
	ToolFilter ToolFilter
}

// TokenValidator 校验 Bearer token(API Key)是否有效,返回 nil 表示通过。
// 这是 MCP 层唯一的鉴权动作;具体业务权限交由后端处理。
type TokenValidator func(ctx context.Context, token string) error

// ToolFilter 由调用方实现:给定 token 与全量工具表,返回该 token 可见的子集。
// 返回 nil  = 全部可见(向后兼容,默认行为)。
// 返回空切片 = 全部不可见。
// 仅裁剪 tools/list 的可见性;真正的调用鉴权仍由后端 casbin 承担(MCP 层不做业务鉴权)。
type ToolFilter func(ctx context.Context, token string, all []ToolSpec) []ToolSpec
