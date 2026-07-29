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
	// ResponseHandler 处理后端 HTTP 响应:据响应体与状态码判定成功/失败,并给出回传给 LLM 的文本。
	// nil 时用 DefaultResponseHandler(假设后端返回 {success,code,message,data} 统一响应)。
	// 调用方可据此适配自有后端的响应结构。
	ResponseHandler ResponseHandler
}

// TokenValidator 校验 Bearer token(API Key)是否有效,返回 nil 表示通过。
// 这是 MCP 层唯一的鉴权动作;具体业务权限交由后端处理。
type TokenValidator func(ctx context.Context, token string) error

// ToolFilter 由调用方实现:给定 token 与全量工具表,返回该 token 可见的子集。
// 返回 nil  = 全部可见(向后兼容,默认行为)。
// 返回空切片 = 全部不可见。
// 仅裁剪 tools/list 的可见性;真正的调用鉴权仍由后端 casbin 承担(MCP 层不做业务鉴权)。
type ToolFilter func(ctx context.Context, token string, all []ToolSpec) []ToolSpec

// ResponseHandler 由调用方实现:给定后端响应体(已读完)与 HTTP 状态码,判定本次调用成功与否,
// 并返回回传给 LLM 的文本。ok=true 时库构造正常结果(textResult),ok=false 时构造 isError
// 结果(errorResult),让 LLM 据文本自我纠正而非收到 protocol error。
// 仅在 HTTP 层面出错(构造请求/发送失败、读响应体失败)时才返回 error;业务层成败一律走 ok。
type ResponseHandler func(ctx context.Context, body []byte, statusCode int) (text string, ok bool)
