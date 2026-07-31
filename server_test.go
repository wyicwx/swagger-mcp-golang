package mcp

import (
	"context"
	"encoding/json"
	"strings"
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

// TestInputSchema_NestedProperties 验证 ParamSpec.Properties 递归渲染为嵌套 JSON Schema:
// object 字段带 properties,标量数组无 properties,深度截断后子结构省略。
func TestInputSchema_NestedProperties(t *testing.T) {
	ts := ToolSpec{
		Name: "products_create",
		Params: []ParamSpec{
			{Name: "name", In: "body", Type: "string", Required: true},
			{Name: "tags", In: "body", Type: "array", Desc: "标签"}, // 标量数组:无 properties
			{Name: "attrs", In: "body", Type: "object", Desc: "属性", Properties: []ParamSpec{
				{Name: "color", In: "body", Type: "string"},
				{Name: "size", In: "body", Type: "integer", Required: true},
			}},
			{Name: "rows", In: "body", Type: "array", Desc: "行", Properties: []ParamSpec{ // array-of-object
				{Name: "sku", In: "body", Type: "string", Required: true},
			}},
		},
	}

	schema := ts.inputSchema()
	b, err := json.Marshal(schema)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got := string(b)

	// 嵌套 object:attrs.properties.color
	if !strings.Contains(got, `"attrs":{"type":"object"`) {
		t.Errorf("attrs 应为 object 且带 properties,got: %s", got)
	}
	if !strings.Contains(got, `"color":{"type":"string"`) {
		t.Errorf("嵌套字段 color 缺失,got: %s", got)
	}
	// 嵌套 required 透传:size 是 attrs 内的 required
	if !strings.Contains(got, `"size":{"type":"integer"`) {
		t.Errorf("嵌套字段 size 缺失,got: %s", got)
	}
	// array-of-object:rows.properties.sku
	if !strings.Contains(got, `"rows":{"type":"array"`) {
		t.Errorf("rows 应为 array,got: %s", got)
	}
	if !strings.Contains(got, `"sku":{"type":"string"`) {
		t.Errorf("array 元素字段 sku 缺失,got: %s", got)
	}
	// 标量数组 tags 不应带 properties
	if strings.Contains(got, `"tags":{"type":"array","properties"`) {
		t.Errorf("标量数组 tags 不应带 properties,got: %s", got)
	}
}

// TestRegisterGeneratedTools_NestedSchema 端到端验证:带嵌套 Properties 的 ToolSpec 注册到 go-sdk
// 后,客户端 ListTools 能拿回含嵌套结构的 inputSchema。这确认 go-sdk 接受嵌套 JSON Schema(非仅顶层标量)。
func TestRegisterGeneratedTools_NestedSchema(t *testing.T) {
	ctx := context.Background()
	nested := []ToolSpec{{
		Name: "products_create", Method: "POST", Path: "/api/v1/products", Desc: "创建商品",
		Params: []ParamSpec{
			{Name: "attrs", In: "body", Type: "object", Properties: []ParamSpec{
				{Name: "color", In: "body", Type: "string"},
			}},
			{Name: "rows", In: "body", Type: "array", Properties: []ParamSpec{ // array-of-object
				{Name: "sku", In: "body", Type: "string", Required: true},
			}},
		},
	}}

	s := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "test", Version: "1.0"}, nil)
	registerGeneratedTools(s, "http://example.test", nested, nil)

	cTransport, sTransport := mcpsdk.NewInMemoryTransports()
	ss, err := s.Connect(ctx, sTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer ss.Close()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "c"}, nil)
	cs, err := client.Connect(ctx, cTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err) // 若 SDK 拒绝嵌套 schema,会在此报错
	}
	if len(res.Tools) != 1 {
		t.Fatalf("want 1 tool, got %d", len(res.Tools))
	}
	raw, err := json.Marshal(res.Tools[0].InputSchema)
	if err != nil {
		t.Fatalf("marshal inputSchema: %v", err)
	}
	got := string(raw)
	// 嵌套字段经 SDK 往返后仍存在。
	for _, want := range []string{`"color"`, `"sku"`, `"attrs"`, `"rows"`} {
		if !strings.Contains(got, want) {
			t.Errorf("ListTools 返回的 inputSchema 缺少 %q,got: %s", want, got)
		}
	}
}
