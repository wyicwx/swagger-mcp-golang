package mcp

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// withBackend 启动一个返回给定 utils.response JSON 的 httptest 后端,
// 返回其引用以便断言收到的请求(baseURL 由测试透传给 forward)。
func withBackend(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

// TestForward_ForwardsTokenAndPath 验证 forward 将 token 作为 Authorization: Bearer 透传,
// 访问正确的 /api/v1/* 路径,并在后端成功时回传 data。
func TestForward_ForwardsTokenAndPath(t *testing.T) {
	var gotAuth, gotPath string
	srv := withBackend(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"code":    "",
			"message": "OK",
			"data":    []map[string]any{{"id": 1, "name": "Widget"}},
		})
	})

	res, err := forward(context.Background(), "sk_live_test", nil, nil, nil, srv.URL, http.MethodGet, "/api/v1/products", "page=1&page_size=20", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success result, got error: %s", textOf(res))
	}
	if gotAuth != "Bearer sk_live_test" {
		t.Errorf("Authorization header = %q, want %q", gotAuth, "Bearer sk_live_test")
	}
	if gotPath != "/api/v1/products" {
		t.Errorf("path = %q, want %q", gotPath, "/api/v1/products")
	}
}

// TestForward_BackendError 验证后端 success==false 时返回 isError 结果。
func TestForward_BackendError(t *testing.T) {
	srv := withBackend(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": false,
			"code":    "FORBIDDEN",
			"message": "no permission",
		})
	})

	res, err := forward(context.Background(), "sk_live_test", nil, nil, nil, srv.URL, http.MethodGet, "/api/v1/products", "", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected isError result for backend failure, got success: %s", textOf(res))
	}
	if body := textOf(res); body == "" {
		t.Errorf("expected non-empty error message")
	}
}

// TestForward_PostBody 验证 POST 请求体被正确序列化并带 Content-Type。
func TestForward_PostBody(t *testing.T) {
	var gotCT string
	var gotBody map[string]any
	srv := withBackend(t, func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"id": 9}})
	})

	res, err := forward(context.Background(), "sk_live_test", nil, nil, nil, srv.URL, http.MethodPost, "/api/v1/products", "",
		map[string]any{"name": "Gadget", "price": 12.5})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success, got error: %s", textOf(res))
	}
	if gotCT != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", gotCT)
	}
	if gotBody["name"] != "Gadget" {
		t.Errorf("body name = %v, want Gadget", gotBody["name"])
	}
}

// TestForward_ForwardsClientIP 验证 context 中的客户端 IP 作为 X-Real-IP 透传给后端。
func TestForward_ForwardsClientIP(t *testing.T) {
	var gotIP string
	srv := withBackend(t, func(w http.ResponseWriter, r *http.Request) {
		gotIP = r.Header.Get("X-Real-IP")
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"ok": true}})
	})

	ctx := WithClientIP(context.Background(), "203.0.113.9")
	res, err := forward(ctx, "sk_live_test", nil, nil, nil, srv.URL, http.MethodGet, "/api/v1/products", "", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success, got error: %s", textOf(res))
	}
	if gotIP != "203.0.113.9" {
		t.Errorf("X-Real-IP = %q, want %q", gotIP, "203.0.113.9")
	}
}

// TestForward_NoClientIPHeaderWhenAbsent 验证 context 无客户端 IP 时不设 X-Real-IP(避免空值)。
func TestForward_NoClientIPHeaderWhenAbsent(t *testing.T) {
	var gotIP string
	srv := withBackend(t, func(w http.ResponseWriter, r *http.Request) {
		gotIP = r.Header.Get("X-Real-IP")
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": nil})
	})

	if _, err := forward(context.Background(), "sk_live_test", nil, nil, nil, srv.URL, http.MethodGet, "/api/v1/products", "", nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotIP != "" {
		t.Errorf("X-Real-IP = %q, want empty when no IP in context", gotIP)
	}
}

// TestForward_CustomResponseHandler 验证 Config 注入的 ResponseHandler 真正接管响应判定:
// 即便后端返回 success==false,自定义 handler 仍可据自有规则把它判成成功并改写文本。
func TestForward_CustomResponseHandler(t *testing.T) {
	srv := withBackend(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "code": "X", "message": "raw"})
	})

	called := false
	handle := func(_ context.Context, body []byte, status int) (string, bool) {
		called = true
		if status != 200 {
			t.Errorf("status = %d, want 200", status)
		}
		if !strings.Contains(string(body), `"success":false`) {
			t.Errorf("body = %s, want raw bytes passed through", body)
		}
		return "custom-text", true // 故意把失败判成成功
	}

	res, err := forward(context.Background(), "sk_live_test", handle, nil, nil, srv.URL, http.MethodGet, "/api/v1/products", "", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !called {
		t.Fatal("自定义 ResponseHandler 未被调用")
	}
	if res.IsError {
		t.Fatalf("自定义 handler 判定成功,应返回正常结果,got error: %s", textOf(res))
	}
	if textOf(res) != "custom-text" {
		t.Errorf("文本 = %q, want %q", textOf(res), "custom-text")
	}
}

// textOf 提取 CallToolResult 第一个文本内容块,便于断言。
func textOf(res *mcpsdk.CallToolResult) string {
	if res == nil || len(res.Content) == 0 {
		return ""
	}
	if tc, ok := res.Content[0].(*mcpsdk.TextContent); ok {
		return tc.Text
	}
	return ""
}

// TestForward_LoggerCallback 验证注入 ForwardLogger 后,forward 在请求发出前以完整快照回调:
// 含 method/完整 URL(带 query)/headers(含 Authorization、Content-Type、X-Real-IP)/body;
// nil logger 时静默不报错(向后兼容)。
func TestForward_LoggerCallback(t *testing.T) {
	var got ForwardRequestInfo
	var called bool
	logger := func(_ context.Context, info ForwardRequestInfo) {
		called = true
		got = info
	}
	srv := withBackend(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": nil})
	})

	ctx := WithClientIP(context.Background(), "203.0.113.7")
	_, err := forward(ctx, "sk_secret", nil, logger, nil, srv.URL, http.MethodPost, "/api/v1/products", "k=v",
		map[string]any{"name": "Gadget"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !called {
		t.Fatal("ForwardLogger 未被回调")
	}
	if got.Method != http.MethodPost {
		t.Errorf("Method = %q, want POST", got.Method)
	}
	wantURL := strings.TrimSuffix(srv.URL, "/") + "/api/v1/products?k=v"
	if got.URL != wantURL {
		t.Errorf("URL = %q, want %q", got.URL, wantURL)
	}
	if got.Headers.Get("Authorization") != "Bearer sk_secret" {
		t.Errorf("Authorization = %q, want Bearer sk_secret", got.Headers.Get("Authorization"))
	}
	if got.Headers.Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got.Headers.Get("Content-Type"))
	}
	if got.Headers.Get("X-Real-IP") != "203.0.113.7" {
		t.Errorf("X-Real-IP = %q, want 203.0.113.7", got.Headers.Get("X-Real-IP"))
	}
	if !strings.Contains(string(got.Body), `"name":"Gadget"`) {
		t.Errorf("Body = %s, want contain name=Gadget", got.Body)
	}

	// nil logger 静默:不报错、不回调。
	if _, err := forward(ctx, "sk_secret", nil, nil, nil, srv.URL, http.MethodGet, "/api/v1/products", "", nil); err != nil {
		t.Fatalf("nil logger 不应报错: %v", err)
	}
}

// TestForward_DefaultLoggerRedactsToken 验证 DefaultForwardLogger 把 Authorization 脱敏为 "Bearer ***",
// 避免明文 token 落入日志。
func TestForward_DefaultLoggerRedactsToken(t *testing.T) {
	var out strings.Builder
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	srv := withBackend(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": nil})
	})

	_, err := forward(context.Background(), "sk_super_secret", nil, DefaultForwardLogger, nil, srv.URL,
		http.MethodGet, "/api/v1/products", "", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	logged := out.String()
	if strings.Contains(logged, "sk_super_secret") {
		t.Errorf("日志泄露了明文 token: %s", logged)
	}
	if !strings.Contains(logged, "/api/v1/products") {
		t.Errorf("日志应含 URL,got: %s", logged)
	}
}

// TestHandler_WholeBodyParam 验证「整体 body 参数」(expandBody 兜底:整段 schema 无 properties
// 生成的单个名为 body、JSONString 的参数)的还原值直接作为整个请求体,不再以参数名为 key 包一层;
// 且 LLM 传的 JSON 文本被 json.Unmarshal 还原成结构后透传。
func TestHandler_WholeBodyParam(t *testing.T) {
	var gotBody map[string]any
	srv := withBackend(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"ok": true}})
	})

	// 整体 body:唯一 body 参数,名为 body,JSONString=true。
	ts := ToolSpec{
		Name:   "raw_create",
		Method: http.MethodPost,
		Path:   "/api/v1/raw",
		Params: []ParamSpec{{Name: "body", In: "body", Type: "string", JSONString: true, Required: true}},
	}
	h := ts.handler(srv.URL, nil, nil, nil)

	res, err := h(context.WithValue(context.Background(), TokenCtxKey{}, "sk_test"), &mcpsdk.CallToolRequest{
		Params: &mcpsdk.CallToolParamsRaw{
			Arguments: json.RawMessage(`{"body":"{\"name\":\"x\",\"qty\":2}"}`),
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success, got error: %s", textOf(res))
	}
	// 后端应收到 {name,qty} —— 不应有 "body" 这一层包裹。
	if _, wrapped := gotBody["body"]; wrapped {
		t.Errorf("整体 body 不应以参数名 key 包裹,got: %v", gotBody)
	}
	if gotBody["name"] != "x" || gotBody["qty"] != float64(2) {
		t.Errorf("请求体应含还原后的 name/qty,got: %v", gotBody)
	}
}

// TestHandler_NestedJSONStringFields 验证逐字段 body 下,嵌套在 ParamSpec 结构树任意深度的
// JSONString 子字段被递归还原:object 里的 extras、array 元素里的 inner 均从字符串还原为结构。
func TestHandler_NestedJSONStringFields(t *testing.T) {
	var gotBody map[string]any
	srv := withBackend(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"ok": true}})
	})

	ts := ToolSpec{
		Name:   "order_create",
		Method: http.MethodPost,
		Path:   "/api/v1/orders",
		Params: []ParamSpec{
			{Name: "name", In: "body", Type: "string"},
			{Name: "extras", In: "body", Type: "string", JSONString: true, Desc: "扩展属性"}, // 顶层降级
			{Name: "rows", In: "body", Type: "array", Items: &ParamSpec{ // array 元素内嵌套降级
				Name: "", In: "body", Type: "object", Properties: []ParamSpec{
					{Name: "sku", In: "body", Type: "string"},
					{Name: "inner", In: "body", Type: "string", JSONString: true},
				},
			}},
		},
	}
	h := ts.handler(srv.URL, nil, nil, nil)

	res, err := h(context.WithValue(context.Background(), TokenCtxKey{}, "sk_test"), &mcpsdk.CallToolRequest{
		Params: &mcpsdk.CallToolParamsRaw{
			Arguments: json.RawMessage(`{
				"name": "o1",
				"extras": "{\"color\":\"red\"}",
				"rows": [{"sku":"A","inner":"{\"k\":1}"}, {"sku":"B","inner":"bad"}]
			}`),
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success, got error: %s", textOf(res))
	}
	// extras 字符串应还原为 map。
	if ex, _ := gotBody["extras"].(map[string]any); ex["color"] != "red" {
		t.Errorf("嵌套 extras 应还原为 map,got: %v", gotBody["extras"])
	}
	// rows[0].inner 还原为 map;rows[1].inner 非合法 JSON,宽松回退原字符串。
	rows, _ := gotBody["rows"].([]any)
	if len(rows) != 2 {
		t.Fatalf("rows 长度应为 2,got: %d", len(rows))
	}
	r0, _ := rows[0].(map[string]any)
	if inner, _ := r0["inner"].(map[string]any); inner["k"] != float64(1) {
		t.Errorf("rows[0].inner 应还原为 map,got: %v", r0["inner"])
	}
	r1, _ := rows[1].(map[string]any)
	if r1["inner"] != "bad" {
		t.Errorf("rows[1].inner 非合法 JSON 应原样透传,got: %v", r1["inner"])
	}
}

// TestForward_BackendHandler 验证进程内透传路径:把 http.HandlerFunc 直接作为 backendHandler
// 传入,forward 用 ResponseRecorder + ServeHTTP 完成调用,绕过网络。断言其行为与网络路径等价——
// token→Authorization、path 匹配、成功回传 data 均成立。baseURL 仅用于拼 req.URL.Host,不实际发网络。
func TestForward_BackendHandler(t *testing.T) {
	var gotAuth, gotPath string
	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"code":    "",
			"message": "OK",
			"data":    []map[string]any{{"id": 1, "name": "Widget"}},
		})
	})

	// baseURL 占位:进程内路径下不实际连接,只为构造合法 *http.Request。
	res, err := forward(context.Background(), "sk_live_test", nil, nil, backend,
		"http://127.0.0.1:8080", http.MethodGet, "/api/v1/products", "page=1&page_size=20", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success result, got error: %s", textOf(res))
	}
	if gotAuth != "Bearer sk_live_test" {
		t.Errorf("Authorization header = %q, want %q", gotAuth, "Bearer sk_live_test")
	}
	if gotPath != "/api/v1/products" {
		t.Errorf("path = %q, want %q", gotPath, "/api/v1/products")
	}
}

// TestForward_BackendHandlerClientIP 验证进程内透传路径同样透传 context 中的客户端 IP(X-Real-IP),
// 与网络路径行为一致。
func TestForward_BackendHandlerClientIP(t *testing.T) {
	var gotIP string
	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotIP = r.Header.Get("X-Real-IP")
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"ok": true}})
	})

	ctx := WithClientIP(context.Background(), "203.0.113.9")
	res, err := forward(ctx, "sk_live_test", nil, nil, backend,
		"http://127.0.0.1:8080", http.MethodGet, "/api/v1/products", "", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success, got error: %s", textOf(res))
	}
	if gotIP != "203.0.113.9" {
		t.Errorf("X-Real-IP = %q, want %q", gotIP, "203.0.113.9")
	}
}

// TestForward_BackendHandlerGinClientIP 验证进程内透传时,后端 gin engine 经 c.ClientIP()
// 仍能取到真实客户端 IP。这是 TestForward_BackendHandlerClientIP 的强化版:后者只验证了
// X-Real-IP 头被设上(裸 handler 直接读 header),而本测试走真实 forward 进程内路径,后端用
// gin 的 ClientIP() 取值——它会先 net.SplitHostPort 解析 RemoteAddr。
//
// forward 用 http.NewRequestWithContext 构造的请求 RemoteAddr 为空,gin 遇到空 RemoteAddr
// 会在 ClientIP() 里直接返回空串、根本不读 X-Real-IP。forward.go 在进程内分支把
// req.RemoteAddr 填为 "127.0.0.1:0"(gin 默认 trustedProxies 内的可信回环),使后端
// ClientIP() 能信任并读取 X-Real-IP。删掉那行赋值本测试即失败,回归保护此修复。
func TestForward_BackendHandlerGinClientIP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()

	var gotClientIP string
	r.GET("/api/v1/who", func(c *gin.Context) {
		gotClientIP = c.ClientIP() // 后端用 gin 的 ClientIP() 取真实客户端 IP
		_ = json.NewEncoder(c.Writer).Encode(map[string]any{"success": true, "data": nil})
	})

	ctx := WithClientIP(context.Background(), "203.0.113.9")
	_, err := forward(ctx, "sk_live_test", nil, nil, r,
		"http://127.0.0.1:8080", http.MethodGet, "/api/v1/who", "", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotClientIP != "203.0.113.9" {
		t.Fatalf("进程内转发后后端 gin ClientIP() = %q, want %q "+
			"(forward 进程内分支需填 RemoteAddr 占位,否则 gin 解析空 RemoteAddr 失败、不读 X-Real-IP)",
			gotClientIP, "203.0.113.9")
	}
}
