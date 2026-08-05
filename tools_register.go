// 本文件是 MCP tool 的声明式消费层(手写,非生成):定义 ToolSpec/ParamSpec 类型与
// generatedTools 的注册逻辑,handler 复用 callBackend 透传到 /api/v1/*。生成器(gen 子包)
// 只产出 generatedTools 的数据,注册与透传逻辑集中于此,便于审计与维护。
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolSpec 描述单个对外 MCP tool 的声明:HTTP 方法/路径/参数,由生成器据 swagger 产出。
type ToolSpec struct {
	Name   string
	Method string
	Path   string // 已映射到 /api/v1/*,path 参数以 {name} 占位
	Desc   string
	Params []ParamSpec
}

// ParamSpec 描述 tool 的单个参数。
type ParamSpec struct {
	Name     string
	In       string // path | query | body
	Type     string // JSON Schema 类型
	Desc     string
	Required bool
	// Properties 描述 object 的字段,仅当 Type 为 object 时非空(对齐 JSON Schema properties)。
	Properties []ParamSpec
	// Items 描述 array 的单个元素结构,仅当 Type 为 array 时非空(对齐 JSON Schema items)。
	// 元素为 object 时,该 ParamSpec 的 Type=object 且带 Properties;元素为标量时为标量 ParamSpec。
	Items *ParamSpec
	// JSONString 标记该 body 参数为「JSON 字符串入参」:对 LLM 暴露 type:string 的 schema,
	// 让 LLM 直接传一段 JSON 文本(而非按结构化 schema 拼参),handler 再 json.Unmarshal 还原后透传。
	// 用于后端校验极严、结构化 schema 反而限制 LLM 发挥的场景。仅对 body 参数有意义。
	JSONString bool
}

// visibleTools 应用 ToolFilter,返回最终要注册到 server 的工具集。
// f 为 nil 或返回 nil 时原样返回 all(全量,向后兼容);返回空切片则全部不可见。
// 抽成纯函数(不依赖 mcpsdk.Server)便于独立测试。
func visibleTools(ctx context.Context, f ToolFilter, user any, token string, all []ToolSpec) []ToolSpec {
	if f == nil {
		return all
	}

	if got := f(ctx, user, token, all); got != nil {
		return got
	}

	return all
}

// visibleCustomTools 应用 CustomToolFilter,返回最终注册到 server 的自定义工具集。
// f 为 nil 或返回 nil 时原样返回 all(全量,向后兼容);返回空切片则全部不可见。
// 与 visibleTools 同构,抽成纯函数(不依赖 mcpsdk.Server)便于独立测试。
func visibleCustomTools(ctx context.Context, f CustomToolFilter, user any, token string, all []CustomTool) []CustomTool {
	if f == nil {
		return all
	}

	if got := f(ctx, user, token, all); got != nil {
		return got
	}

	return all
}

// registerGeneratedTools 遍历 generatedTools(由 gen-mcp-tools 生成),注册到 server;
// handler 统一透传到 /api/v1/*,鉴权由后端 APIKeyAuth + casbin 承担。
// handle 决定后端响应如何转成回传 LLM 的文本(nil 时用 DefaultResponseHandler)。
func registerGeneratedTools(s *mcpsdk.Server, baseURL string, generatedTools []ToolSpec, handle ResponseHandler) {
	for _, ts := range generatedTools {
		s.AddTool(&mcpsdk.Tool{
			Name:        ts.Name,
			Description: ts.Desc,
			InputSchema: ts.inputSchema(),
		}, ts.handler(baseURL, handle))
	}
}

// registerCustomTools 遍历 customTools,逐个 AddTool 到 server。handler 由调用方完全掌控,
// 不经 forward/callBackend 透传到后端。与生成工具的注册逻辑隔离,便于审计与维护。
func registerCustomTools(s *mcpsdk.Server, customTools []CustomTool) {
	for _, ct := range customTools {
		s.AddTool(ct.Tool, ct.Handler)
	}
}

// toolInputSchema 是 tool 输入的 JSON Schema。用本地类型而非 google/jsonschema-go 的
// *Schema:go-sdk 的 AddTool 仅要求 InputSchema(any)序列化后顶层 type=="object",本地类型足够。
type toolInputSchema struct {
	Type       string                   `json:"type"`
	Properties map[string]toolInputProp `json:"properties,omitempty"`
	Required   []string                 `json:"required,omitempty"`
}

type toolInputProp struct {
	Type        string                   `json:"type"`
	Description string                   `json:"description,omitempty"`
	// Properties 描述 object 的字段(对齐 JSON Schema properties);array 不用此字段。
	Properties map[string]toolInputProp `json:"properties,omitempty"`
	// Items 描述 array 的单个元素(对齐 JSON Schema items);object 不用此字段。
	Items *toolInputProp `json:"items,omitempty"`
	// AdditionalProperties 表示该 object 是否接受任意未声明的键(对齐 JSON Schema
	// additionalProperties)。仅当 object 且无 properties/items 时由 toInputProp 兜底置 true,
	// 用于 map[string]any 这类自由结构字段。指针 + omitempty:仅置 true 时才渲染。
	AdditionalProperties *bool `json:"additionalProperties,omitempty"`
}

// inputSchema 把 Params 转为输入 JSON Schema(object + required)。
func (ts ToolSpec) inputSchema() toolInputSchema {
	props := make(map[string]toolInputProp, len(ts.Params))
	var required []string
	for _, p := range ts.Params {
		props[p.Name] = toInputProp(p)
		if p.Required {
			required = append(required, p.Name)
		}
	}
	return toolInputSchema{Type: "object", Properties: props, Required: required}
}

// toInputProp 把单个 ParamSpec 转为 toolInputProp,递归渲染嵌套 JSON Schema:
// object → properties;array → items;标量 → 仅 type/desc。严格对齐 JSON Schema 规范。
func toInputProp(p ParamSpec) toolInputProp {
	// JSONString:把参数对 LLM 暴露为单一 JSON 字符串入参,绕过结构化 schema 的束缚。
	// 不渲染 properties/items/additionalProperties——它就是一段文本,由 handler 还原结构。
	if p.JSONString {
		return toolInputProp{Type: "string", Description: jsonStringDesc(p.Desc)}
	}
	prop := toolInputProp{Type: p.Type, Description: p.Desc}
	if len(p.Properties) > 0 {
		prop.Properties = make(map[string]toolInputProp, len(p.Properties))
		for _, sub := range p.Properties {
			prop.Properties[sub.Name] = toInputProp(sub)
		}
	} else if p.Type == "object" && p.Items == nil {
		// 无显式字段定义的自由 object(如 map[string]any):允许任意键,否则严格校验的
		// 客户端/LLM 会把 {"type":"object"} 理解为只接受空对象 {},任意键被拒。
		t := true
		prop.AdditionalProperties = &t
	}
	if p.Items != nil {
		item := toInputProp(*p.Items)
		prop.Items = &item
	}
	return prop
}

// jsonStringDesc 构造 JSON 字符串入参的描述:在原 desc 基础上提示 LLM 传入完整 JSON 文本。
func jsonStringDesc(desc string) string {
	const hint = "传入完整 JSON 字符串"
	if desc == "" {
		return hint
	}
	return desc + "(" + hint + ")"
}

// handler 返回通用透传 handler:闭包捕获 baseURL 与响应处理 handle,从 Arguments 取参 → 填 path
// 占位 / 拼 query / 聚 body,委托 callBackend 回环 /api/v1/*。无 body 参数时传 untyped nil,避免
// forward 把持有 map 类型的 nil interface 误判为非 nil 而发送空请求体。
func (ts ToolSpec) handler(baseURL string, handle ResponseHandler) mcpsdk.ToolHandler {
	return func(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
		var args map[string]any
		if req.Params != nil && len(req.Params.Arguments) > 0 {
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return errorResult("参数解析失败: " + err.Error()), nil
			}
		}
		path := ts.Path
		q := url.Values{}
		body := make(map[string]any)
		for _, p := range ts.Params {
			v, ok := args[p.Name]
			if !ok {
				continue
			}
			switch p.In {
			case "path":
				path = strings.ReplaceAll(path, "{"+p.Name+"}", fmt.Sprint(v))
			case "query":
				q.Set(p.Name, fmt.Sprint(v))
			case "body":
				body[p.Name] = decodeJSONString(p, v)
			}
		}

		var bodyArg any
		if len(body) > 0 {
			bodyArg = body
		}

		return callBackend(ctx, handle, baseURL, ts.Method, path, q.Encode(), bodyArg)
	}
}

// decodeJSONString 处理 JSONString 标记的 body 参数:LLM 按字符串 schema 传入了一段 JSON 文本,
// 这里 json.Unmarshal 还原成真实结构(map/slice/标量)后透传给后端,使后端收到的是正常 JSON 请求体。
// 非 JSONString 参数原样返回;JSONString 但传入的不是合法 JSON(或非字符串)时宽松回退为原值,
// 交由后端校验或 ResponseHandler 反馈——不在本层硬报错,避免协议级失败阻断 LLM 自我纠正。
func decodeJSONString(p ParamSpec, v any) any {
	if !p.JSONString {
		return v
	}
	s, ok := v.(string)
	if !ok {
		return v // LLM 传了非字符串(如直接传了对象),原样透传
	}
	var decoded any
	if err := json.Unmarshal([]byte(s), &decoded); err != nil {
		return v // 非合法 JSON:原样透传,让后端/ResponseHandler 反馈
	}
	return decoded
}
