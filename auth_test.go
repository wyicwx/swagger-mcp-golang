package mcp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestRequireToken 验证一刀切鉴权:无 token / 错 token 返回 401,
// 正确 token 放行并把原样 token 注入 context(供 handler 透传给后端)。
func TestRequireToken(t *testing.T) {
	validator := func(ctx context.Context, token string) (any, context.Context, error) {
		if token != "good" {
			return nil, ctx, errors.New("invalid token")
		}
		return token, ctx, nil // 以 token 本身作为 user,便于断言注入
	}
	var injected string
	var user any
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		injected = tokenFromContext(r.Context())
		user = userFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(requireToken(validator, next))
	defer srv.Close()

	do := func(auth string) int {
		req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	if got := do(""); got != http.StatusUnauthorized {
		t.Errorf("no token: status = %d, want 401", got)
	}
	if got := do("Bearer bad"); got != http.StatusUnauthorized {
		t.Errorf("bad token: status = %d, want 401", got)
	}
	if got := do("Bearer good"); got != http.StatusOK {
		t.Errorf("good token: status = %d, want 200", got)
	}
	if injected != "good" {
		t.Errorf("token injected into context = %q, want %q", injected, "good")
	}
	if user != "good" {
		t.Errorf("user injected into context = %v, want %q", user, "good")
	}
}
