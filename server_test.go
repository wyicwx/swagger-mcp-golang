package mcp

import (
	"context"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// fixtureTools 是一组最小 ToolSpec,覆盖 query 参数与 path 参数。
func fixtureTools() []ToolSpec {
	return []ToolSpec{
		{Name: "products_list", Method: "GET", Path: "/api/v1/products", Desc: "查询商品列表",
			Params: []ParamSpec{{Name: "page", In: "query", Type: "integer", Desc: "页码"}}},
		{Name: "products_get", Method: "GET", Path: "/api/v1/products/{id}", Desc: "商品详情",
			Params: []ParamSpec{{Name: "id", In: "path", Type: "integer", Required: true}}},
	}
}

// TestRegisterGeneratedTools 验证 tool 被正确注册(通过 in-memory client 的 tools/list 反射)。
func TestRegisterGeneratedTools(t *testing.T) {
	ctx := context.Background()
	s := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "test", Version: "1.0"}, nil)
	registerGeneratedTools(s, "http://example.test", fixtureTools(), nil)

	cTransport, sTransport := mcpsdk.NewInMemoryTransports()
	ss, err := s.Connect(ctx, sTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer ss.Close()

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client"}, nil)
	cs, err := client.Connect(ctx, cTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := make(map[string]bool, len(res.Tools))
	for _, tool := range res.Tools {
		names[tool.Name] = true
		if tool.Description == "" {
			t.Errorf("tool %q missing description", tool.Name)
		}
	}
	for _, want := range []string{"products_list", "products_get"} {
		if !names[want] {
			t.Errorf("tool %q not registered; registered: %v", want, names)
		}
	}
}
