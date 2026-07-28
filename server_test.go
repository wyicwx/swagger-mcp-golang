package mcp

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/zhangpanda/gomcp"
)

// TestRegisterGeneratedTools 验证生成器产出的 tool 被正确注册到 server(通过 tools/list 反射)。
// 使用裸 gomcp.New(不挂 BearerAuth),使 tools/list 免认证直达,无需 mcptest 依赖。
func TestRegisterGeneratedTools(t *testing.T) {
	s := gomcp.New("test", "1.0")
	registerGeneratedTools(s)

	resp := s.HandleRaw(context.Background(), json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))

	var env struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp, &env); err != nil {
		t.Fatalf("unmarshal tools/list response: %v\nraw: %s", err, resp)
	}

	names := make(map[string]bool, len(env.Result.Tools))
	for _, tool := range env.Result.Tools {
		names[tool.Name] = true
		if tool.Description == "" {
			t.Errorf("tool %q missing description", tool.Name)
		}
	}

	if len(names) == 0 {
		t.Fatal("no tools registered; generatedTools 表为空?")
	}
	for _, want := range []string{"erp_products_list", "erp_products_get", "erp_products_categories_list"} {
		if !names[want] {
			t.Errorf("tool %q not registered; registered: %v", want, names)
		}
	}
}

// TestServerBuilds 验证生产用 Server() 单例能成功构建(newServer 不 panic)。
func TestServerBuilds(t *testing.T) {
	s := Server()
	if s == nil {
		t.Fatal("Server() returned nil")
	}
	// 再次调用应返回同一实例(sync.Once 单例)。
	if Server() != s {
		t.Error("Server() returned different instance on second call")
	}
}
