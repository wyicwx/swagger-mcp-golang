package http

import (
	"net/http"
	"net/http/httptest"
	"testing"

	mcp "git.nas.hexwoo.com/hexwoo/swagger-mcp-golang"
	"github.com/gin-gonic/gin"
)

// TestInjectClientIP 验证 injectClientIP 把 gin 解析的客户端 IP 注入到下游请求 context,
// 下游经 mcp.ClientIPFromContext 能取到(用显式 RemoteAddr 保证确定性)。
func TestInjectClientIP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()

	var got string
	r.GET("/x", injectClientIP, func(c *gin.Context) {
		got = mcp.ClientIPFromContext(c.Request.Context())
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.RemoteAddr = "203.0.113.7:54321" // 模拟客户端来源(无 XFF 时 ClientIP 取 RemoteAddr)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if got != "203.0.113.7" {
		t.Errorf("client IP injected = %q, want %q", got, "203.0.113.7")
	}
}
