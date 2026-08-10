// Package gen 是 MCP tool 的代码生成器:解析 swagger.json(Swagger 2.0),产出声明式
// toolSpec 表到 mcp 包。生成器独立于 mcp 包(不 import 它),避免把 gomcp/app 运行时
// 依赖拉入 build-time 工具;产物通过 text/template 渲染成 mcp.toolSpec/paramSpec 字面量。
package gen

import (
	"bytes"
	"encoding/json"
	"go/format"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"github.com/cockroachdb/errors"
	"github.com/go-openapi/spec"
)

// toolDef 是生成器内部的 tool 描述,渲染成 mcp 包的 toolSpec 字面量。
type toolDef struct {
	Name   string
	Method string
	Path   string
	Desc   string
	Params []paramDef
}

// paramDef 描述单个参数,渲染成 mcp.paramSpec 字面量。
type paramDef struct {
	Name     string
	In       string // path | query | body
	Type     string // JSON Schema 类型
	Desc     string
	Required bool
	// Properties 描述 object 的字段,仅当 Type 为 object 时非空(对齐 JSON Schema properties)。
	Properties []paramDef
	// Items 描述 array 的单个元素结构,仅当 Type 为 array 时非空(对齐 JSON Schema items)。
	Items *paramDef
	// JSONString 标记该 body 参数为 JSON 字符串入参(由 --raw-json-body 全局降级产生),
	// 渲染为 mcp.ParamSpec.JSONString。详见根包 ParamSpec.JSONString 注释。
	JSONString bool
}

// maxBodySchemaDepth 是 body 嵌套结构体的最大展开深度。ExpandSpec 已把 $ref 内联,
// 生成期无法再靠 ref 路径去重,故用固定深度上限兜底自引用(树形/链表)导致的无限递归。
const maxBodySchemaDepth = 3

// Run 解析 swaggerPath 的 Swagger 2.0 文档,生成 MCP tool 声明到 outPath。
// 路径前缀 /web/* 映射到 /api/v1/*(MCP 透传走 API 路由),tool 名据 path+method 启发式推导。
// rawJSONBody 为 true 时,所有 body 参数降级为 JSON 字符串入参(对 LLM 暴露 type:string,
// handler 再 json.Unmarshal 还原),用于后端校验极严、结构化 schema 反而限制 LLM 发挥的场景。
func Run(swaggerPath, outPath, prefix, replacePrefix string, rawJSONBody bool) error {
	data, err := os.ReadFile(swaggerPath) //nolint:gosec // 路径来自命令行 flag,非外部可控输入
	if err != nil {
		return errors.Wrap(err, "读取 swagger 文档失败")
	}

	var doc spec.Swagger
	if err = json.Unmarshal(data, &doc); err != nil {
		return errors.Wrap(err, "解析 swagger JSON 失败")
	}
	if err = spec.ExpandSpec(&doc, nil); err != nil {
		return errors.Wrap(err, "展开 $ref 失败")
	}

	defs, err := buildToolDefs(&doc, prefix, replacePrefix, rawJSONBody)
	if err != nil {
		return err
	}

	var buf bytes.Buffer
	if err = toolsTemplate.Execute(&buf, defs); err != nil {
		return errors.Wrap(err, "渲染模板失败")
	}
	formatted, err := format.Source(buf.Bytes())
	if err != nil {
		return errors.Wrap(err, "格式化产物失败(产物可能非法,请检查模板)")
	}
	// 输出目录可能尚不存在(如 internal/modules/mcp/),WriteFile 不会自动创建,需先 MkdirAll。
	if err = os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return errors.Wrap(err, "创建输出目录失败")
	}
	if err = os.WriteFile(outPath, formatted, 0o600); err != nil {
		return errors.Wrap(err, "写入产物失败")
	}
	log.Printf("[gen-mcp-tools] 已生成 %d 个 tool → %s", len(defs), outPath)
	return nil
}

// buildToolDefs 遍历 paths × methods,产出按 (path, method 固定顺序) 排序的 tool 列表,
// 并对重名 panic 保证全局唯一。
func buildToolDefs(doc *spec.Swagger, urlPrefix, replaceUrlPrefix string, rawJSONBody bool) ([]toolDef, error) {
	if doc.Paths == nil {
		return nil, errors.New("swagger 文档缺少 paths")
	}
	paths := make([]string, 0, len(doc.Paths.Paths))
	for p := range doc.Paths.Paths {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	seen := make(map[string]bool)
	var defs []toolDef
	for _, origPath := range paths {
		item := doc.Paths.Paths[origPath]
		apiPath := mapPath(origPath, urlPrefix, replaceUrlPrefix)
		for _, op := range orderedOperations(item) {
			if op.operation == nil {
				continue
			}
			if hasFormDataParam(op.operation) {
				log.Printf("[gen-mcp-tools] 跳过 multipart/formData 接口 path=%q method=%q: 当前生成器不支持 formData 文件上传参数", apiPath, op.method)
				continue
			}
			td := buildToolDef(doc, apiPath, op.method, op.operation, replaceUrlPrefix, rawJSONBody)
			if seen[td.Name] {
				return nil, errors.Newf("重复的 tool 名 %q(path=%s method=%s),命名规则需调整", td.Name, origPath, op.method)
			}
			seen[td.Name] = true
			defs = append(defs, td)
		}
	}
	return defs, nil
}

type opPair struct {
	method    string
	operation *spec.Operation
}

// orderedOperations 按 GET/POST/PUT/PATCH/DELETE 固定顺序返回 PathItem 的非空方法槽。
func orderedOperations(item spec.PathItem) []opPair {
	return []opPair{
		{"GET", item.Get},
		{"POST", item.Post},
		{"PUT", item.Put},
		{"PATCH", item.Patch},
		{"DELETE", item.Delete},
	}
}

// hasFormDataParam 判断 operation 是否包含 Swagger 2.0 的 formData 参数。
// 当前运行期只支持 JSON 透传,含 formData 的接口整条跳过,避免生成缺少文件入参的空壳 tool。
func hasFormDataParam(op *spec.Operation) bool {
	for _, p := range op.Parameters {
		if p.In == "formData" {
			return true
		}
	}
	return false
}

// buildToolDef 由单个 operation 构建 toolDef,展开 path/query/body 参数。
// root 为已 ExpandSpec 的 swagger 文档,供解析深层未内联的自引用 $ref(环检测截断处)。
// replaceUrlPrefix 为 mapPath 映射后的目标前缀(由 CLI --replace-prefix 注入,默认 /api/v1),
// 透传给 toolName 用于剥离前缀推导 tool 名。
func buildToolDef(root *spec.Swagger, apiPath, method string, op *spec.Operation, replaceUrlPrefix string, rawJSONBody bool) toolDef {
	td := toolDef{
		Name:   toolName(apiPath, method, replaceUrlPrefix),
		Method: method,
		Path:   apiPath,
		Desc:   opDesc(op),
	}
	for _, p := range op.Parameters {
		if p.In == "body" {
			td.Params = append(td.Params, expandBody(root, p, rawJSONBody)...)
			continue
		}
		pd, ok := buildParamDef(p)
		if !ok {
			continue
		}
		td.Params = append(td.Params, pd)
	}
	return td
}

// buildParamDef 处理 path/query 参数;未知位置告警并跳过。
func buildParamDef(p spec.Parameter) (paramDef, bool) {
	switch p.In {
	case "path":
		return paramDef{Name: p.Name, In: "path", Type: mapType(p.Type, ""), Desc: p.Description, Required: true}, true
	case "query":
		return paramDef{Name: p.Name, In: "query", Type: mapType(p.Type, ""), Desc: p.Description, Required: p.Required}, true
	default:
		log.Printf("[gen-mcp-tools] 跳过未支持的参数位置 in=%q name=%q", p.In, p.Name)
		return paramDef{}, false
	}
}

// expandBody 把 body 参数(经 ExpandSpec 已内联的)顶层 properties 展开为多个 in=body 参数;
// 嵌套 object/array 经 expandSchema 递归展开其关联结构体的字段。properties 为空时告警(罕见)。
//
// rawJSONBody 为 true 时,降级判定下沉到 expandSchema 的每个字段入口(含任意嵌套深度):array
// 无 items / object 无 properties(含无显式类型的 free-form)的字段降级为 JSON 字符串入参
// (type:string + JSONString=true),保留其外层有结构的父节点。降级字段对 LLM 暴露为单一 JSON 字符串,
// 由运行期 toInputProp 据标记统一追加「传入完整 JSON 字符串」提示、handler 按参数树递归还原后透传;
// 生成期只保留原始 desc,不再重复提示。
//
// 整段 body 无法逐字段展开(如 schema 无 properties 或为 array 根)时,降级为单个名为 body 的
// JSON 字符串入参兜底,确保 LLM 仍有通道把完整请求体传进来。
func expandBody(root *spec.Swagger, p spec.Parameter, rawJSONBody bool) []paramDef {
	if p.Schema == nil || len(p.Schema.Properties) == 0 {
		if rawJSONBody {
			log.Printf("[gen-mcp-tools] body 参数 %q 无可展开 properties,降级为单个 JSON 字符串入参", p.Name)
			return []paramDef{{Name: "body", In: "body", Type: "string", Desc: opDescRawBody(p), Required: true, JSONString: true}}
		}
		log.Printf("[gen-mcp-tools] body 参数 %q 无可展开 properties,跳过", p.Name)
		return nil
	}
	required := make(map[string]bool, len(p.Schema.Required))
	for _, r := range p.Schema.Required {
		required[r] = true
	}
	out := make([]paramDef, 0, len(p.Schema.Properties))
	for _, pp := range orderedProps(p.Schema.Properties) {
		// 顶层字段统一走 expandSchema:rawJSONBody 时它会在入口判降级,决定降级或递归展开。
		out = append(out, expandSchema(root, pp.name, pp.schema, required[pp.name], 0, rawJSONBody))
	}
	return out
}

// rawJSONDegradeKind 判断已解析的 schema 是否应被 rawJSONBody 降级:命中返回 true。
//   - array 且无 items → 降级(元素结构未知)
//   - object 且无 properties(含无显式 type 的 free-form)→ 降级(字段集合未知)
//   - 其余(基础类型、有结构的 object/array)→ 不降级
func rawJSONDegradeKind(s spec.Schema) bool {
	switch schemaType(s) {
	case "array":
		if _, ok := arrayItemSchema(s); !ok {
			return true
		}
	case "object", "":
		// schemaType 无显式 type 返回 "",Swagger 规约默认按 object 处理;无 properties 即 free-form。
		if len(s.Properties) == 0 {
			return true
		}
	}
	return false
}

// opDescRawBody 为无可展开 properties 的 body 参数构造描述,用于 rawJSONBody 兜底入参。
func opDescRawBody(p spec.Parameter) string {
	if d := strings.TrimSpace(p.Description); d != "" {
		return d
	}
	return "完整请求体"
}

// expandSchema 把单个 schema 字段递归展开为 paramDef,深度受 maxBodySchemaDepth 限制:
//   - 越界:降级为不透明 object,desc 追加"(嵌套过深,已省略)",Properties 置空。
//   - object:Type=object,递归展开自身 properties 为 Properties。
//   - array:解 Items 取元素 schema;元素为 object → Type=array 且 Properties 描述元素结构,
//     元素为标量 → Type=array 且 Properties 置空;无 Items → 标量回退。
//   - 标量:沿用 mapType,Properties 置空。
//
// rawJSONBody 为 true 时,在解析 $ref 后、深度判定前先查 rawJSONDegradeKind:命中(array 无
// items / object 无 properties,任意嵌套深度都查)则把该字段降级为 JSON 字符串入参(type:string
// + JSONString=true),不再递归——既覆盖顶层字段,也覆盖 object properties 的子字段与 array items
// 的元素。其余字段保持原递归逻辑。
//
// ExpandSpec 对自引用结构(如 contracts.ProductAttribute 引用自身)在深层位置会保留 $ref 不内联
// (环检测截断),入口先 resolveSchemaRef 解析为目标 schema 再展开;递归靠 maxBodySchemaDepth 截断。
// name 为字段名,in 固定为 body;depth 为当前嵌套深度(顶层字段从 0 起)。
func expandSchema(root *spec.Swagger, name string, s spec.Schema, required bool, depth int, rawJSONBody bool) paramDef {
	// 解析未内联的 $ref(深层自引用环检测截断处),拿到真实 schema 再继续。
	s = resolveSchemaRef(root, s)
	desc := strings.TrimSpace(s.Description)

	// rawJSONBody 降级(在深度判定前,优先于越界兜底):命中即降级为 JSON 字符串入参,不递归。
	// 运行期 toInputProp 据 JSONString 标记统一追加「传入完整 JSON 字符串」提示。
	if rawJSONBody && rawJSONDegradeKind(s) {
		return paramDef{
			Name:       name,
			In:         "body",
			Type:       "string",
			Desc:       desc,
			Required:   required,
			JSONString: true,
		}
	}

	t := schemaType(s)

	// 深度上限兜底:越界的 object/array 降级为不透明类型,不再递归。
	if depth >= maxBodySchemaDepth && (t == "object" || t == "array") {
		return paramDef{
			Name:       name,
			In:         "body",
			Type:       "object",
			Desc:       deepFieldDesc(desc),
			Required:   required,
			Properties: nil,
		}
	}

	switch t {
	case "object":
		return paramDef{
			Name:       name,
			In:         "body",
			Type:       "object",
			Desc:       desc,
			Required:   required,
			Properties: expandObjectProps(root, s, depth, rawJSONBody),
		}
	case "array":
		item, ok := arrayItemSchema(s)
		if !ok {
			// 无可解的 items:沿用 array 类型,不展开。
			return paramDef{Name: name, In: "body", Type: "array", Desc: desc, Required: required}
		}
		// 元素 schema(可能带未内联的自引用 $ref,先解析)。展开为元素的 paramDef,挂在 Items 上,
		// 对齐 JSON Schema:array 的元素结构用 items 描述,而非 properties。
		itemDef := expandSchema(root, "", resolveSchemaRef(root, item), false, depth, rawJSONBody)
		return paramDef{
			Name:     name,
			In:       "body",
			Type:     "array",
			Desc:     desc,
			Required: required,
			Items:    &itemDef,
		}
	default:
		// 标量(含无 type 兜底):mapType 会把未知归一为 object。
		return paramDef{Name: name, In: "body", Type: mapType(t, ""), Desc: desc, Required: required}
	}
}

// resolveSchemaRef 若 s 携带未内联的 $ref(ExpandSpec 对自引用环截断时保留),则解析为目标 schema 返回;
// 否则原样返回 s。解析失败(罕见,如外部 ref)告警并回退到原 s。
func resolveSchemaRef(root *spec.Swagger, s spec.Schema) spec.Schema {
	if s.Ref.GetURL() == nil {
		return s
	}
	resolved, err := spec.ResolveRef(root, &s.Ref)
	if err != nil || resolved == nil {
		log.Printf("[gen-mcp-tools] 解析 $ref %q 失败: %v", s.Ref.String(), err)
		return s
	}
	return *resolved
}

// expandObjectProps 展开 schema 的顶层 properties 为 paramDef 列表,带 Required 标记。
// schema 无 properties(空 object 定义)时返回 nil。
func expandObjectProps(root *spec.Swagger, s spec.Schema, depth int, rawJSONBody bool) []paramDef {
	if len(s.Properties) == 0 {
		return nil
	}
	required := make(map[string]bool, len(s.Required))
	for _, r := range s.Required {
		required[r] = true
	}
	out := make([]paramDef, 0, len(s.Properties))
	for _, pp := range orderedProps(s.Properties) {
		out = append(out, expandSchema(root, pp.name, pp.schema, required[pp.name], depth+1, rawJSONBody))
	}
	return out
}

// arrayItemSchema 取数组 schema 的元素 schema(Items 是 *SchemaOrArray,可能单元素或并列多元素)。
// 单元素存于 Schema 指针;tuple(并列多 schema)存于 Schemas 切片,取首个作代表。
// 无 Items 返回 (零值, false)。
func arrayItemSchema(s spec.Schema) (spec.Schema, bool) {
	if s.Items == nil {
		return spec.Schema{}, false
	}
	if s.Items.Schema != nil {
		return *s.Items.Schema, true
	}
	if len(s.Items.Schemas) > 0 {
		return s.Items.Schemas[0], true
	}
	return spec.Schema{}, false
}

// deepFieldDesc 构造深度越界字段的描述。
func deepFieldDesc(desc string) string {
	if desc == "" {
		return "嵌套过深,已省略"
	}
	return desc + "(嵌套过深,已省略)"
}

type propPair struct {
	name   string
	schema spec.Schema
}

// orderedProps 按 name 排序返回 schema properties,保证产物稳定。
func orderedProps(props spec.SchemaProperties) []propPair {
	names := make([]string, 0, len(props))
	for n := range props {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]propPair, 0, len(names))
	for _, n := range names {
		out = append(out, propPair{n, props[n]})
	}
	return out
}

// schemaType 取 Schema.Type(切片)首个元素。
func schemaType(s spec.Schema) string {
	if len(s.Type) > 0 {
		return s.Type[0]
	}
	return ""
}

// mapType 把 swagger 类型(含 format)映射为 JSON Schema 类型。
func mapType(t, _ string) string {
	switch t {
	case "integer":
		return "integer"
	case "number":
		return "number"
	case "string":
		return "string"
	case "boolean":
		return "boolean"
	case "array":
		return "array"
	default: // object / file / 未知
		return "object"
	}
}

// mapPath 把 swagger 的 urlPrefix 前缀映射到 MCP 透传目标的 replaceUrlPrefix。
func mapPath(p, urlPrefix, replaceUrlPrefix string) string {
	// 剔除 urlPreFix replaceUrlPrefix 后的/
	urlPrefix = strings.TrimSuffix(urlPrefix, "/")
	replaceUrlPrefix = strings.TrimSuffix(replaceUrlPrefix, "/")

	if p == urlPrefix {
		return replaceUrlPrefix
	}

	return strings.Replace(p, urlPrefix+"/", replaceUrlPrefix+"/", 1)
}

// opDesc 合并 operation 的 summary 与 description。
func opDesc(op *spec.Operation) string {
	var parts []string
	if s := strings.TrimSpace(op.Summary); s != "" {
		parts = append(parts, s)
	}
	if d := strings.TrimSpace(op.Description); d != "" {
		parts = append(parts, d)
	}
	return strings.Join(parts, " - ")
}

// actionVerbs 是末段表示"动作"而非资源的词,直接作为 action,其前各段为资源。
var actionVerbs = map[string]string{
	"retry":       "retry",
	"download":    "download",
	"import":      "import",
	"send":        "send",
	"toggle":      "toggle",
	"preview":     "preview",
	"stats":       "stats",
	"tree":        "tree",
	"set_default": "set_default",
}

// toolName 据(已映射的)apiPath + method 推导全局唯一的 tool 名:<domain>_<...resource>_<action>。
// 单资源 vs 集合的区分依据"原始路径末段是否为 {param}",避免 /users/{id}/keys(GET 列表)误判为 get。
// {param} 段保留为 by_<param> 占位段(如 {id} → by_id)而非丢弃,使 /a/{id}/b 与 /a/b 可区分,
// 避免二者归一同名(如 recommendations/{id}/histories 与 recommendations/histories)。
// replaceUrlPrefix 为 mapPath 映射后的目标前缀(CLI --replace-prefix,默认 /api/v1),据此剥离前缀
// 再按 / 切分资源段;不硬编码 /api/v1/,以适配消费方自定义的 replace-prefix。
func toolName(apiPath, method, replaceUrlPrefix string) string {
	// 剥离前缀:容忍末尾 / 的有无(mapPath 已规范掉,这里再补一刀,避免前缀恰好无尾斜杠时残留)。
	rel := strings.TrimPrefix(strings.TrimPrefix(apiPath, replaceUrlPrefix+"/"), replaceUrlPrefix)
	var segs []string
	lastIsParam := false
	for _, s := range strings.Split(rel, "/") {
		if s == "" {
			continue
		}
		// {param} 段保留为 by_<param> 占位段,而非直接丢弃:否则 /a/{id}/b 与 /a/b 在剥离
		// param 后 segs 完全相同,会产生重名 tool(如 recommendations/{id}/histories 与
		// recommendations/histories 都归一为 recommendations_histories_list)。by_id 既区分
		// 路径,也保留「按某字段定位子资源」的 REST 语义。
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			paramName := strings.NewReplacer("{", "", "}", "", "-", "_").Replace(s)
			if paramName == "" {
				paramName = "id"
			}
			segs = append(segs, "by_"+paramName)
			lastIsParam = true
			continue
		}
		segs = append(segs, strings.ReplaceAll(s, "-", "_"))
		lastIsParam = false
	}

	last := ""
	if len(segs) > 0 {
		last = segs[len(segs)-1]
	}

	var action string
	resourceSegs := segs
	if verb, ok := actionVerbs[last]; ok {
		action = verb
		resourceSegs = segs[:len(segs)-1]
	} else {
		action = methodAction(method, last, lastIsParam)
	}

	parts := make([]string, 0, 1+len(resourceSegs))
	parts = append(parts, resourceSegs...) // 保留原始段(仅连字符→下划线),不归一化单复数,保证唯一
	parts = append(parts, action)
	return strings.Join(parts, "_")
}

// methodAction 据 method 推导 CRUD 动作词;GET 时按末段单复数区分 get/list。
func methodAction(method, last string, lastIsParam bool) string {
	switch method {
	case "GET":
		if lastIsParam {
			return "get"
		}
		if !strings.HasSuffix(last, "s") || strings.HasSuffix(last, "ss") {
			return "get"
		}
		return "list"
	case "POST":
		return "create"
	case "PUT", "PATCH":
		return "update"
	case "DELETE":
		return "delete"
	default:
		return strings.ToLower(method)
	}
}

const toolsTemplateText = `// Code generated by "app gen-mcp-tools"; DO NOT EDIT.
package mcp

import (
	swaggerMcp "git.nas.hexwoo.com/hexwoo/swagger-mcp-golang"
)

var GeneratedTools = []swaggerMcp.ToolSpec{
{{- range .}}
	{
		Name:   {{.Name | q}},
		Method: {{.Method | q}},
		Path:   {{.Path | q}},
		Desc:   {{.Desc | q}},
		{{- if .Params}}
		Params: []swaggerMcp.ParamSpec{
			{{- range .Params}}
			{{template "param" .}},
			{{- end}}
		},
		{{- end}}
	},
{{- end}}
}
`

// paramFields 渲染 ParamSpec 的字段列表(无外层花括号),供 param(值字面量)与 Items(指针字面量)
// 共用。Properties 子元素是值字面量(用 param),Items 是单元素指针字面量(用 paramFields 套 &ParamSpec{})。
// 元素间逗号由调用处的 range 追加;缩进交由 go/format 归一。
const paramFieldsText = `Name: {{.Name | q}}, In: {{.In | q}}, Type: {{.Type | q}}, Desc: {{.Desc | q}}, Required: {{.Required}}{{if .JSONString}}, JSONString: true{{end}}{{if .Properties}}, Properties: []swaggerMcp.ParamSpec{
{{- range .Properties}}
{{template "param" .}},
{{- end}}
}{{end}}{{if .Items}}, Items: &swaggerMcp.ParamSpec{ {{- template "paramFields" .Items}} }{{end}}`

// paramTplText 渲染单个 ParamSpec 值字面量(带外层花括号),用于 Params 顶层与 Properties 子元素。
// 注意:{ 必须与首字段(Name:)同行——Go parser 不接受省略类型名的字面量在 { 后立即换行,
// 故 { 紧贴 paramFields 的首字段,不插入换行;内部 Properties/Items 的换行由 paramFields 自行控制。
// 字面量花括号用 {{"{"}} 渲染,避免与模板界定符 {{ }} 冲突。
const paramTplText = `{{"{"}}{{template "paramFields" .}}{{"}"}}`

var toolsTemplate = template.Must(template.New("tools").Funcs(template.FuncMap{
	"q": strconv.Quote,
}).Parse(toolsTemplateText))

var _ = template.Must(toolsTemplate.New("param").Parse(paramTplText))
var _ = template.Must(toolsTemplate.New("paramFields").Parse(paramFieldsText))
