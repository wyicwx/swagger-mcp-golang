// 本文件是 MCP Prompt 的声明式消费层(手写,非生成):定义 CustomPrompt 的注册
// 与可见性过滤逻辑。Prompt 行为完全由调用方掌控,不经后端透传。与工具体系解耦。
package mcp

import (
	"context"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// visibleCustomPrompts 应用 CustomPromptFilter,返回最终注册到 server 的自定义 Prompt 集。
// f 为 nil 或返回 nil 时原样返回 all(全量,向后兼容);返回空切片则全部不可见。
// 与 visibleTools / visibleCustomTools 同构,抽成纯函数(不依赖 mcpsdk.Server)便于独立测试。
func visibleCustomPrompts(ctx context.Context, f CustomPromptFilter, user any, token string, all []CustomPrompt) []CustomPrompt {
	if f == nil {
		return all
	}

	if got := f(ctx, user, token, all); got != nil {
		return got
	}

	return all
}

// registerCustomPrompts 遍历 customPrompts,逐个 AddPrompt 到 server。handler 由调用方完全掌控,
// 与生成工具、自定义工具的注册逻辑隔离,便于审计与维护。
func registerCustomPrompts(s *mcpsdk.Server, customPrompts []CustomPrompt) {
	for _, cp := range customPrompts {
		if cp.Prompt == nil {
			continue
		}
		s.AddPrompt(cp.Prompt, cp.Handler)
	}
}
