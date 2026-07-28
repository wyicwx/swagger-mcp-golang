package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// httpClient 是 MCP 透传回环调用的复用 HTTP 客户端。
var httpClient = &http.Client{Timeout: 30 * time.Second}

// backendResponse 镜像后端统一响应 utils.response——internal/utils/response.go,
// 仅提取 LLM 关心的字段。
type backendResponse struct {
	Success bool            `json:"success"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// callBackend 从 context 取出鉴权 middleware 注入的 token,委托 forward 执行透传。
// 认证与 RBAC 全部由后端 /api/v1/* 路由的 APIKeyAuth + Casbin 承担。
func callBackend(ctx context.Context, baseURL, method, path, rawQuery string, body any) (*mcpsdk.CallToolResult, error) {
	token := tokenFromContext(ctx)
	if token == "" {
		return nil, errors.New("missing API key in context (auth middleware did not run?)")
	}
	return forward(ctx, token, baseURL, method, path, rawQuery, body)
}

// forward 以 token 作为 Bearer 凭据,回环调用 baseURL+path 的后端接口。
//
// 抽离自 callBackend 以便独立测试(仅需 context.Context + token,不依赖 MCP 框架 API)。
// 后端返回的统一响应被解析:成功时把 data 原样回传给 LLM,失败时把 message 作为 isError 结果返回。
func forward(ctx context.Context, token, baseURL, method, path, rawQuery string, body any) (*mcpsdk.CallToolResult, error) {
	var bodyReader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, errors.Wrap(err, "序列化请求体失败")
		}
		bodyReader = bytes.NewReader(buf)
	}

	u := strings.TrimSuffix(baseURL, "/") + path
	if rawQuery != "" {
		u += "?" + rawQuery
	}

	req, err := http.NewRequestWithContext(ctx, method, u, bodyReader)
	if err != nil {
		return nil, errors.Wrap(err, "构造后端请求失败")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if ip := ClientIPFromContext(ctx); ip != "" {
		req.Header.Set("X-Real-IP", ip) // 透传挂载层注入的客户端 IP,供后端审计/风控
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return errorResult("调用后端失败: " + err.Error()), nil
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // 透传响应体关闭错误不影响主流程

	var br backendResponse
	if err := json.NewDecoder(resp.Body).Decode(&br); err != nil {
		return errorResult(fmt.Sprintf("解析后端响应失败 (status=%d)", resp.StatusCode)), nil
	}
	if !br.Success {
		return errorResult(fmt.Sprintf("后端拒绝 (code=%s): %s", br.Code, br.Message)), nil
	}
	return textResult(string(br.Data)), nil
}

// textResult 构造成功结果:把后端 data 作为文本回传给 LLM。
func textResult(s string) *mcpsdk.CallToolResult {
	return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: s}}}
}

// errorResult 构造 isError 结果:把错误信息回传给 LLM 供其自我纠正(而非 protocol error)。
func errorResult(s string) *mcpsdk.CallToolResult {
	return &mcpsdk.CallToolResult{
		IsError: true,
		Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: s}},
	}
}
