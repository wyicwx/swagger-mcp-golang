package mcp

import (
	"context"
	"encoding/json"
	"reflect"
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
	registerGeneratedTools(s, "http://example.test", fixtureTools(), nil, nil, nil)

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
			{Name: "rows", In: "body", Type: "array", Desc: "行", Items: &ParamSpec{ // array-of-object:元素结构走 items
				Name: "", In: "body", Type: "object", Properties: []ParamSpec{
					{Name: "sku", In: "body", Type: "string", Required: true},
				},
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
	// array-of-object:rows.items.properties.sku(元素结构在 items 下,对齐 JSON Schema)
	if !strings.Contains(got, `"rows":{"type":"array","description":"行","items":{"type":"object","properties":{"sku"`) {
		t.Errorf("rows 元素结构应在 items.properties 下,got: %s", got)
	}
	if !strings.Contains(got, `"sku":{"type":"string"`) {
		t.Errorf("array 元素字段 sku 缺失,got: %s", got)
	}
	// 标量数组 tags 不应带 properties,也不应带 items(无元素结构)
	if strings.Contains(got, `"tags":{"type":"array","properties"`) {
		t.Errorf("标量数组 tags 不应带 properties,got: %s", got)
	}
}

// TestInputSchema_FreeFormObject 验证 object 且无 properties 的参数(如 map[string]any)
// 兜底渲染 additionalProperties:true,使 LLM 能传递任意键值;同时确认带 properties 的
// object 不受影响(不带 additionalProperties)。
func TestInputSchema_FreeFormObject(t *testing.T) {
	ts := ToolSpec{
		Name: "tasks_submit",
		Params: []ParamSpec{
			{Name: "template_key", In: "body", Type: "string", Required: true},
			{Name: "params", In: "body", Type: "object", Desc: "自由结构参数"}, // map[string]any
			{Name: "attrs", In: "body", Type: "object", Properties: []ParamSpec{ // 显式字段,不应带 additionalProperties
				{Name: "color", In: "body", Type: "string"},
			}},
		},
	}

	schema := ts.inputSchema()
	b, err := json.Marshal(schema)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got := string(b)

	// 自由 object 应声明允许任意键。
	if !strings.Contains(got, `"params":{"type":"object","description":"自由结构参数","additionalProperties":true}`) {
		t.Errorf("自由 object 应渲染 additionalProperties:true,got: %s", got)
	}
	// 带 properties 的 object 不应带 additionalProperties(零影响回归)。
	if strings.Contains(got, `"attrs":{"type":"object","properties":{"color":{"type":"string"}},"additionalProperties"`) {
		t.Errorf("带 properties 的 object 不应带 additionalProperties,got: %s", got)
	}
}

// TestInputSchema_JSONString 验证 JSONString 标记的参数对 LLM 暴露为 type:string,并附带
// 「传入完整 JSON 字符串」提示;带 Properties 的字段在 JSONString 下被忽略(不渲染结构)。
func TestInputSchema_JSONString(t *testing.T) {
	ts := ToolSpec{
		Name: "products_create",
		Params: []ParamSpec{
			{Name: "attrs", In: "body", Type: "object", JSONString: true, Desc: "属性",
				Properties: []ParamSpec{{Name: "color", In: "body", Type: "string"}}}, // JSONString 下应忽略
			{Name: "raw", In: "body", Type: "string", JSONString: true}, // 无 desc 也应有提示
		},
	}

	schema := ts.inputSchema()
	b, err := json.Marshal(schema)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got := string(b)

	// JSONString 参数渲染为 string + 提示,不渲染 properties/additionalProperties。
	if !strings.Contains(got, `"attrs":{"type":"string","description":"属性(传入完整 JSON 字符串)"}`) {
		t.Errorf("JSONString 参数应渲染为 string+提示,got: %s", got)
	}
	// 无 desc 时仍带提示。
	if !strings.Contains(got, `"raw":{"type":"string","description":"传入完整 JSON 字符串"}`) {
		t.Errorf("无 desc 的 JSONString 参数应有默认提示,got: %s", got)
	}
	// 不应泄漏内部 Properties 结构。
	if strings.Contains(got, `"color"`) || strings.Contains(got, `"additionalProperties"`) {
		t.Errorf("JSONString 参数不应渲染 properties/additionalProperties,got: %s", got)
	}
}

// TestDecodeBodyParam 验证 decodeBodyParam 按 ParamSpec 结构树递归还原 body 值:
//   - JSONString 字段:json.Unmarshal 还原字符串值。
//   - 非 JSONString 自由 object(无 properties):原样返回。
//   - object 带 properties:逐字段按子 ParamSpec 递归还原(嵌套深处的 JSONString 也被还原)。
//   - array 带 items:对每个元素按 items 递归还原。
// 宽松回退:非合法 JSON、非字符串原样透传,交由后端/ResponseHandler 反馈。
func TestDecodeBodyParam(t *testing.T) {
	// 非 JSONString 的自由 object(无 properties):原样返回。
	got := decodeBodyParam(ParamSpec{In: "body", Type: "object"}, map[string]any{"a": 1})
	if !reflect.DeepEqual(got, map[string]any{"a": 1}) {
		t.Errorf("非 JSONString 自由 object 应原样返回,got: %v", got)
	}

	jsonParam := ParamSpec{In: "body", JSONString: true}

	// 合法 JSON 字符串:还原为结构。
	got = decodeBodyParam(jsonParam, `{"name":"x","qty":2}`)
	want := map[string]any{"name": "x", "qty": float64(2)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("JSONString 合法 JSON 应还原为 map,got: %v want %v", got, want)
	}

	// JSON 数组字符串:还原为 slice。
	got = decodeBodyParam(jsonParam, `[1,2,3]`)
	if !reflect.DeepEqual(got, []any{float64(1), float64(2), float64(3)}) {
		t.Errorf("JSON 数组应还原为 slice,got: %v", got)
	}

	// 非合法 JSON:宽松回退为原字符串。
	got = decodeBodyParam(jsonParam, "not-a-json")
	if got != "not-a-json" {
		t.Errorf("非合法 JSON 应原样透传,got: %v", got)
	}

	// 传入非字符串(LLM 直接传了对象):原样透传。
	obj := map[string]any{"k": "v"}
	got = decodeBodyParam(jsonParam, obj)
	if !reflect.DeepEqual(got, obj) {
		t.Errorf("非字符串值应原样透传,got: %v", got)
	}

	// 嵌套递归:object 带 properties,其中 extras 为 JSONString 字段(埋在树里)需被还原。
	nested := ParamSpec{In: "body", Type: "object", Properties: []ParamSpec{
		{Name: "name", In: "body", Type: "string"},
		{Name: "extras", In: "body", Type: "string", JSONString: true}, // 嵌套降级点
	}}
	got = decodeBodyParam(nested, map[string]any{
		"name":   "x",
		"extras": `{"color":"red","size":42}`, // 字符串,应还原为 map
	})
	wantNested := map[string]any{
		"name":   "x",
		"extras": map[string]any{"color": "red", "size": float64(42)},
	}
	if !reflect.DeepEqual(got, wantNested) {
		t.Errorf("嵌套 JSONString 字段应递归还原,got: %v want %v", got, wantNested)
	}

	// 嵌套递归:array 带 items,元素为 object,其 inner 为 JSONString 字段需被还原。
	arrParam := ParamSpec{In: "body", Type: "array", Items: &ParamSpec{In: "body", Type: "object", Properties: []ParamSpec{
		{Name: "sku", In: "body", Type: "string"},
		{Name: "inner", In: "body", Type: "string", JSONString: true},
	}}}
	got = decodeBodyParam(arrParam, []any{
		map[string]any{"sku": "A", "inner": `{"k":1}`},
		map[string]any{"sku": "B", "inner": "bad"}, // 非合法 JSON:宽松回退原值
	})
	wantArr := []any{
		map[string]any{"sku": "A", "inner": map[string]any{"k": float64(1)}},
		map[string]any{"sku": "B", "inner": "bad"},
	}
	if !reflect.DeepEqual(got, wantArr) {
		t.Errorf("array 元素内嵌套 JSONString 应递归还原,got: %v want %v", got, wantArr)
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
			{Name: "rows", In: "body", Type: "array", Items: &ParamSpec{ // array-of-object:元素结构走 items
				Name: "", In: "body", Type: "object", Properties: []ParamSpec{
					{Name: "sku", In: "body", Type: "string", Required: true},
				},
			}},
		},
	}}

	s := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "test", Version: "1.0"}, nil)
	registerGeneratedTools(s, "http://example.test", nested, nil, nil, nil)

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
	// 规范合规:array 元素结构应在 items 下(而非 properties),经 SDK 往返后仍保留。
	// SDK 可能重排字段顺序,故只断言 rows 含 items 关键字。
	if !strings.Contains(got, `"rows":{"items":`) {
		t.Errorf("array 元素结构应通过 items 表达,got: %s", got)
	}
}
