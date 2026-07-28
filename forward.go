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
	"github.com/zhangpanda/gomcp"
)

// httpClient 是 MCP 透传回环调用的复用 HTTP 客户端。
var httpClient = &http.Client{Timeout: 30 * time.Second}

// backendResponse 镜像后端统一响应 utils.response（internal/utils/response.go），
// 仅提取 LLM 关心的字段。
type backendResponse struct {
	Success bool            `json:"success"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// callBackend 从 MCP 请求 claims 中取出 token，委托 [forward] 执行透传。
// 认证与 RBAC 全部由后端 /api/v1/* 路由的 APIKeyAuth + Casbin 承担。
func callBackend(ctx *gomcp.Context, baseUrl, method, path, rawQuery string, body any) (*gomcp.CallToolResult, error) {
	claimsVal, _ := ctx.Get("_auth_claims")
	claims, ok := claimsVal.(map[string]any)
	if !ok {
		return nil, errors.New("missing auth claims in context")
	}
	token, ok := claims["token"].(string)
	if !ok || token == "" {
		return nil, errors.New("missing API key in claims")
	}
	return forward(ctx.Context(), token, baseUrl, method, path, rawQuery, body)
}

// forward 以 token 作为 Bearer 凭据，回环调用本进程 /api/v1/* 接口。
//
// 抽离自 [callBackend] 以便独立测试（仅需 context.Context + token，不依赖 gomcp 私有 API）。
// 后端返回的统一响应被解析：成功时把 data 原样回传给 LLM，失败时把 message 作为 isError 结果返回。
func forward(ctx context.Context, token, baseUrl, method, path, rawQuery string, body any) (*gomcp.CallToolResult, error) {
	var bodyReader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, errors.Wrap(err, "序列化请求体失败")
		}
		bodyReader = bytes.NewReader(buf)
	}

	// 回环目标地址
	url := strings.TrimSuffix(baseUrl, "/") + path
	if rawQuery != "" {
		url += "?" + rawQuery
	}

	req, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
	if err != nil {
		return nil, errors.Wrap(err, "构造后端请求失败")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return gomcp.ErrorResult("调用后端失败: " + err.Error()), nil
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // 透传响应体关闭错误不影响主流程

	var br backendResponse
	if err := json.NewDecoder(resp.Body).Decode(&br); err != nil {
		return gomcp.ErrorResult(fmt.Sprintf("解析后端响应失败 (status=%d)", resp.StatusCode)), nil
	}
	if !br.Success {
		return gomcp.ErrorResult(fmt.Sprintf("后端拒绝 (code=%s): %s", br.Code, br.Message)), nil
	}
	return gomcp.TextResult(string(br.Data)), nil
}
