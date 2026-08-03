package mcp

import (
	"context"
	"net/http"
	"strings"
)

// tokenCtxKey 是注入 context 的 token 键,用空结构体避免被其他包误读。
type tokenCtxKey struct{}
type userCtxKey struct{}

// tokenFromContext 取出鉴权 middleware 注入的 token。空串表示未鉴权。
func tokenFromContext(ctx context.Context) string {
	token, _ := ctx.Value(tokenCtxKey{}).(string)
	return token
}

// userFromContext 取出鉴权 middleware 注入的 user(TokenValidator 的返回值)。nil 表示未鉴权。
func userFromContext(ctx context.Context) any {
	return ctx.Value(userCtxKey{})
}

// requireToken 是一刀切鉴权 middleware:对所有 HTTP 方法(含 initialize 握手、SSE GET、
// DELETE 会话终止)都要求有效 Bearer token。校验通过后把原样 token 注入 request context,
// 供 tool handler 透传给后端。
//
// 约束:所有 MCP 客户端必须对每个请求携带 Authorization: Bearer <apikey>
// (标准客户端默认握手不带 token,需通过 header 注入/环境变量全程携带)。
func requireToken(v TokenValidator, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r)
		if token == "" || v == nil {
			unauthorized(w)
			return
		}

		user, err := v(r.Context(), token)
		if err != nil {
			unauthorized(w)
			return
		}

		ctx := context.WithValue(r.Context(), tokenCtxKey{}, token)
		ctx = context.WithValue(ctx, userCtxKey{}, user)

		req := r.WithContext(ctx)

		next.ServeHTTP(w, req)
	})
}

// bearerToken 从 Authorization 头提取 Bearer token(大小写不敏感)。
func bearerToken(r *http.Request) string {
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if len(h) <= len(prefix) {
		return ""
	}
	if !strings.EqualFold(h[:len(prefix)], prefix) {
		return ""
	}
	return h[len(prefix):]
}

// unauthorized 写 401 + RFC 9728 的 WWW-Authenticate 头。
func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}
