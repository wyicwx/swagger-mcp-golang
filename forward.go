package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// httpClient 是 MCP 透传回环调用的复用 HTTP 客户端。
var httpClient = &http.Client{Timeout: 30 * time.Second}

// backendResponse 镜像后端统一响应 utils.response——internal/utils/response.go,
// 仅提取 LLM 关心的字段。供 DefaultResponseHandler 使用。
type backendResponse struct {
	Success bool            `json:"success"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// DefaultResponseHandler 是 ResponseHandler 的默认实现:假设后端返回 {success,code,message,data}
// 统一响应,success=true 时把 data 原样回传,false 时把 message 作为失败文本。
// 作为 Config.ResponseHandler 为 nil 时的兜底,保持向后兼容。
func DefaultResponseHandler(_ context.Context, body []byte, statusCode int) (string, bool) {
	var br backendResponse
	if err := json.Unmarshal(body, &br); err != nil {
		return fmt.Sprintf("解析后端响应失败 (status=%d)", statusCode), false
	}
	if !br.Success {
		return fmt.Sprintf("后端拒绝 (code=%s): %s", br.Code, br.Message), false
	}
	return string(br.Data), true
}

// DefaultForwardLogger 是 ForwardLogger 的开箱实现:用标准 log 包把完整转发请求打印到标准日志。
// 作为 Config.ForwardLogger 的便捷默认;调用方可据此改为自有日志库。
// 注意:为避免泄露,Authorization 头的 Bearer token 被脱敏为 "Bearer ***"。
func DefaultForwardLogger(_ context.Context, info ForwardRequestInfo) {
	var bodyTail string
	if info.Body != nil {
		bodyTail = " body=" + string(info.Body)
	}
	log.Printf("[mcp-forward] %s %s%s%s",
		info.Method, info.URL, redactedHeaders(info.Headers), bodyTail)
}

// redactedHeaders 把请求头渲染为 " h1=v1 h2=v2" 形式,Authorization 的值脱敏为 "***"。
func redactedHeaders(h http.Header) string {
	if len(h) == 0 {
		return ""
	}
	var b strings.Builder
	for k, vs := range h {
		for _, v := range vs {
			if http.CanonicalHeaderKey(k) == "Authorization" {
				v = "***"
			}
			b.WriteString(" ")
			b.WriteString(k)
			b.WriteString("=")
			b.WriteString(v)
		}
	}
	return b.String()
}

// callBackend 从 context 取出鉴权 middleware 注入的 token,委托 forward 执行透传。
// handle 决定如何把后端响应转成回传 LLM 的文本;nil 时用 DefaultResponseHandler。
// logger 在请求即将发出前回调以打印完整转发信息;nil 时不打印。
// backendHandler 非 nil 时走进程内 ServeHTTP(绕过网络);nil 时走 httpClient.Do 网络回环。
func callBackend(ctx context.Context, handle ResponseHandler, logger ForwardLogger, backendHandler http.Handler, baseURL, method, path, rawQuery string, body any) (*mcpsdk.CallToolResult, error) {
	token := tokenFromContext(ctx)
	if token == "" {
		return nil, errors.New("missing API key in context (auth middleware did not run?)")
	}
	return forward(ctx, token, handle, logger, backendHandler, baseURL, method, path, rawQuery, body)
}

// forward 以 token 作为 Bearer 凭据,回环调用 baseURL+path 的后端接口。
//
// 抽离自 callBackend 以便独立测试(仅需 context.Context + token,不依赖 MCP 框架 API)。
// backendHandler 非 nil 时绕过网络,用 httptest.ResponseRecorder 直接调其 ServeHTTP(进程内透传);
// nil 时走 httpClient.Do 的网络回环。两条路径共用同一个构造好的 *http.Request(含 Authorization、
// Content-Type、X-Real-IP 头),logger 回调在分流前触发,故对两条路径一致生效。
// 响应体读完后交给 handle 判定成败并取回文本:ok=true 构造正常结果,ok=false 构造 isError 结果。
// 仅在网络路径的 HTTP 层面出错(构造/发送请求、读响应体)时返回 Go error;进程内路径的 ServeHTTP
// 是同步调用,不返回网络错误,其后端业务失败一律经 handle → ok=false → errorResult 回传。
func forward(ctx context.Context, token string, handle ResponseHandler, logger ForwardLogger, backendHandler http.Handler, baseURL, method, path, rawQuery string, body any) (*mcpsdk.CallToolResult, error) {
	var bodyReader io.Reader
	var bodyBytes []byte
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, errors.Wrap(err, "序列化请求体失败")
		}
		bodyBytes = buf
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

	// 发出前打印完整转发请求快照(若调用方注入了 ForwardLogger)。
	if logger != nil {
		logger(ctx, ForwardRequestInfo{
			Method:  method,
			URL:     u,
			Headers: req.Header.Clone(),
			Body:    append([]byte(nil), bodyBytes...),
		})
	}

	// 分流:backendHandler 非 nil 时进程内透传(用 ResponseRecorder 调 ServeHTTP,绕过网络),
	// 否则走 httpClient.Do 的网络回环。两条路径共用上面构造好的 req,返回的 *http.Response 的
	// Body/StatusCode 结构一致,后续读取逻辑无需区分。
	var resp *http.Response
	if backendHandler != nil {
		// 进程内调用不经网络监听,req.RemoteAddr 为空。而 gin 的 ClientIP() 会先用
		// net.SplitHostPort 解析 RemoteAddr,解析失败就直接返回空串,根本走不到读
		// X-Real-IP / X-Forwarded-For 的分支——导致后端取不到上面透传的真实客户端 IP。
		// 这里填一个回环占位地址:既满足 SplitHostPort 的 host:port 格式,又是 gin 默认
		// trustedProxies(0.0.0.0/0)内的可信来源,从而让后端 ClientIP() 信任并读取 X-Real-IP。
		// 网络路径下 RemoteAddr 由 server 端真实填入,不受此影响。
		req.RemoteAddr = "127.0.0.1:0"
		rec := httptest.NewRecorder()
		backendHandler.ServeHTTP(rec, req)
		resp = rec.Result()
	} else {
		var err error
		resp, err = httpClient.Do(req)
		if err != nil {
			return errorResult("调用后端失败: " + err.Error()), nil
		}
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // 透传响应体关闭错误不影响主流程

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, errors.Wrap(err, "读取后端响应体失败")
	}

	if handle == nil {
		handle = DefaultResponseHandler
	}
	text, ok := handle(ctx, respBody, resp.StatusCode)
	if ok {
		return textResult(text), nil
	}
	return errorResult(text), nil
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
