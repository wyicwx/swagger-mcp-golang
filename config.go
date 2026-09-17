package mcp

import (
	"context"
	"encoding/json"
	"net/http"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Config 描述 MCP 网关的构建配置。
type Config struct {
	Name    string
	Version string
	// Instructions 是 MCP server 的全局指令/系统提示(System Instructions),
	// 在客户端 initialize 握手时由 ServerOptions.Instructions 返回给客户端。
	// 可选,空字符串表示不配置(向后兼容默认行为)。
	Instructions string
	// BackendURL 是回环后端的基地址(如 http://127.0.0.1:8080),tool 透传会拼上 /api/v1/* path。
	BackendURL string
	// BackendHandler 可选:进程内后端 handler(通常是消费方挂载 MCP 的同一个 gin engine)。
	// 非 nil 时 forward 绕过网络,直接用 httptest.ResponseRecorder 调其 ServeHTTP 完成透传,
	// 省掉同进程的 TCP loopback 往返。nil 时走默认 HTTP client(网络回环,向后兼容)。
	// 鉴权约束不变:进程内路径同样只带 Authorization Bearer token,业务鉴权仍由该 handler
	// 内部的 APIKeyAuth + casbin 承担,MCP 层不做业务鉴权。
	BackendHandler http.Handler
	// TokenValidator 校验 MCP 客户端传入的 Bearer token(API Key)。校验通过后,
	// token 由鉴权 middleware 注入 context,供 tool handler 原样透传给后端。
	// MCP 层不做业务鉴权,RBAC 仍由后端 /api/v1/* 的 APIKeyAuth + casbin 承担。
	TokenValidator TokenValidator
	// ToolsSpec 是对外暴露的 tool 声明表(通常由 gen-mcp-tools 生成)。
	ToolsSpec []ToolSpec
	// ToolFilter 可选:按 token 过滤对外暴露的工具。nil 时全量暴露(默认行为,向后兼容)。
	// 由调用方实现:MCP 层不预设角色/token/黑名单任何规则模型。
	ToolFilter ToolFilter
	// CustomTools 是行为自定的 tool 集合(不经后端透传):Handler 直接由调用方掌控。
	// 与 ToolsSpec(生成工具)独立注册,二者可并存。
	CustomTools []CustomTool
	// CustomToolFilter 可选:按 token 过滤自定义工具的可见性,语义同 ToolFilter。
	// nil 时全量暴露(默认行为,向后兼容);与 ToolFilter 互不影响。
	CustomToolFilter CustomToolFilter
	// CustomPrompts 是行为自定的 Prompt 集合(Prompt 模板及 Handler):直接由调用方掌控。
	// 与 ToolsSpec(生成工具)、CustomTools(自定义工具)独立注册,三者可并存。
	CustomPrompts []CustomPrompt
	// CustomPromptFilter 可选:按 token 过滤自定义 Prompt 的可见性,语义同 ToolFilter / CustomToolFilter。
	// nil 时全量暴露(默认行为,向后兼容);与 ToolFilter / CustomToolFilter 互不影响。
	CustomPromptFilter CustomPromptFilter
	// ResponseHandler 处理后端 HTTP 响应:据响应体与状态码判定成功/失败,并给出回传给 LLM 的文本。
	// nil 时用 DefaultResponseHandler(假设后端返回 {success,code,message,data} 统一响应)。
	// 调用方可据此适配自有后端的响应结构。
	ResponseHandler ResponseHandler
	// ForwardLogger 可选:每次透传请求即将发出前回调,传入完整请求快照(method/URL/headers/body),
	// 供调用方打印或埋点。nil 时静默(默认行为,向后兼容)。仅对生成工具(走 forward 透传)生效;
	// 自定义工具(CustomTool)不经 forward,不触发本回调。
	// 注意:快照的 Headers 含 Authorization(内含 Bearer token),打印到日志请按需脱敏。
	ForwardLogger ForwardLogger
}

// TokenValidator 校验 Bearer token(API Key)是否有效,返回 nil 表示通过。
// 这是 MCP 层唯一的鉴权动作;具体业务权限交由后端处理。
type TokenValidator func(ctx context.Context, token string) (any, context.Context, error)

// ToolFilter 由调用方实现:给定 token 与全量工具表,返回该 token 可见的子集。
// 返回 nil  = 全部可见(向后兼容,默认行为)。
// 返回空切片 = 全部不可见。
// 仅裁剪 tools/list 的可见性;真正的调用鉴权仍由后端 casbin 承担(MCP 层不做业务鉴权)。
type ToolFilter func(ctx context.Context, user any, token string, all []ToolSpec) []ToolSpec

// CustomTool 描述一个行为完全自定的对外 MCP tool:消费方直接提供 go-sdk 的 Tool 声明
// 与 handler,不经 forward/callBackend 透传到后端。适用于本地计算、外部服务调用、
// 多源聚合等不依赖后端 /api/v1/* 的场景。
//
// 自定义工具不引入业务鉴权(保持「MCP 层不做业务鉴权」约束):Handler 若需鉴权,
// 由调用方在 Handler 内自行处理。
type CustomTool struct {
	Tool    *mcpsdk.Tool
	Handler mcpsdk.ToolHandler
}

// CustomToolFilter 由调用方实现:给定 token 与全量自定义工具表,返回该 token 可见的子集。
// 语义与 ToolFilter 一致:返回 nil = 全部可见(向后兼容,默认);返回空切片 = 全部不可见。
// 仅裁剪 tools/list 的可见性,与 ToolFilter 互不影响。
type CustomToolFilter func(ctx context.Context, user any, token string, all []CustomTool) []CustomTool

// CustomPrompt 描述一个行为完全自定的对外 MCP Prompt 模板:消费方直接提供 go-sdk 的 Prompt 声明
// 与 handler。适用于预设系统提示词、业务场景编排、故障排查指引等提示词模板场景。
// Prompt 可声明参数(Arguments),LLM 客户端可在 prompts/get 时按需传参渲染。
//
// 自定义 Prompt 不引入业务鉴权(保持「MCP 层不做业务鉴权」约束):Handler 若需鉴权,
// 由调用方在 Handler 内自行处理。
type CustomPrompt struct {
	Prompt  *mcpsdk.Prompt
	Handler mcpsdk.PromptHandler
}

// CustomPromptFilter 由调用方实现:给定 token 与全量自定义 Prompt 表,返回该 token 可见的子集。
// 语义与 ToolFilter / CustomToolFilter 一致:返回 nil = 全部可见(向后兼容,默认);返回空切片 = 全部不可见。
// 仅裁剪 prompts/list 的可见性,与 ToolFilter / CustomToolFilter 互不影响。
type CustomPromptFilter func(ctx context.Context, user any, token string, all []CustomPrompt) []CustomPrompt

// ResponseHandler 由调用方实现:给定后端响应体(已读完)与 HTTP 状态码,判定本次调用成功与否,
// 并返回回传给 LLM 的文本。ok=true 时库构造正常结果(textResult),ok=false 时构造 isError
// 结果(errorResult),让 LLM 据文本自我纠正而非收到 protocol error。
// 仅在 HTTP 层面出错(构造请求/发送失败、读响应体失败)时才返回 error;业务层成败一律走 ok。
type ResponseHandler func(ctx context.Context, body []byte, statusCode int) (text string, ok bool)

// ForwardRequestInfo 描述一次即将透传给后端的完整请求,供 ForwardLogger 记录/打印。
type ForwardRequestInfo struct {
	Method  string          // HTTP 方法
	URL     string          // 完整 URL(含 query)
	Headers http.Header     // 即将发出的请求头(含 Authorization、X-Real-IP、Content-Type 等)
	Body    json.RawMessage // 序列化后的请求体;无请求体时为 nil
}

// ForwardLogger 由调用方实现:在每次透传请求即将发出前回调,据 ForwardRequestInfo 打印/记录。
// nil 时库不打印任何转发信息(默认行为,向后兼容)。可直接用 DefaultForwardLogger 开箱打印。
type ForwardLogger func(ctx context.Context, info ForwardRequestInfo)
