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
}

// Run 解析 swaggerPath 的 Swagger 2.0 文档,生成 MCP tool 声明到 outPath。
// 路径前缀 /web/* 映射到 /api/v1/*(MCP 透传走 API 路由),tool 名据 path+method 启发式推导。
func Run(swaggerPath, outPath, prefix, replacePrefix string) error {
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

	defs, err := buildToolDefs(&doc, prefix, replacePrefix)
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
func buildToolDefs(doc *spec.Swagger, urlPrefix, replaceUrlPrefix string) ([]toolDef, error) {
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
			td := buildToolDef(apiPath, op.method, op.operation)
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

// buildToolDef 由单个 operation 构建 toolDef,展开 path/query/body 参数。
func buildToolDef(apiPath, method string, op *spec.Operation) toolDef {
	td := toolDef{
		Name:   toolName(apiPath, method),
		Method: method,
		Path:   apiPath,
		Desc:   opDesc(op),
	}
	for _, p := range op.Parameters {
		if p.In == "body" {
			td.Params = append(td.Params, expandBody(p)...)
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
// 嵌套 object/array 降级为不透明类型,desc 标注。properties 为空时告警(罕见)。
func expandBody(p spec.Parameter) []paramDef {
	if p.Schema == nil || len(p.Schema.Properties) == 0 {
		log.Printf("[gen-mcp-tools] body 参数 %q 无可展开 properties,跳过", p.Name)
		return nil
	}
	required := make(map[string]bool, len(p.Schema.Required))
	for _, r := range p.Schema.Required {
		required[r] = true
	}
	out := make([]paramDef, 0, len(p.Schema.Properties))
	for _, pp := range orderedProps(p.Schema.Properties) {
		out = append(out, paramDef{
			Name:     pp.name,
			In:       "body",
			Type:     mapType(schemaType(pp.schema), ""),
			Desc:     bodyFieldDesc(pp.schema),
			Required: required[pp.name],
		})
	}
	return out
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

// bodyFieldDesc 构造 body 字段描述,嵌套类型标注提示。
func bodyFieldDesc(s spec.Schema) string {
	t := schemaType(s)
	d := strings.TrimSpace(s.Description)
	if t == "object" || t == "array" || t == "" {
		if d == "" {
			return "嵌套对象"
		}
		return d + "(嵌套对象)"
	}
	return d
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

// toolName 据(已映射的)apiPath + method 推导全局唯一的 tool 名:erp_<domain>_<...resource>_<action>。
// 单资源 vs 集合的区分依据"原始路径末段是否为 {param}",避免 /users/{id}/keys(GET 列表)误判为 get。
func toolName(apiPath, method string) string {
	rel := strings.TrimPrefix(apiPath, "/api/v1/")
	var segs []string
	lastIsParam := false
	for _, s := range strings.Split(rel, "/") {
		if s == "" {
			continue
		}
		if strings.HasPrefix(s, "{") {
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

const toolsTemplateText = `// Code generated by "stock gen-mcp-tools"; DO NOT EDIT.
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
			{Name: {{.Name | q}}, In: {{.In | q}}, Type: {{.Type | q}}, Desc: {{.Desc | q}}, Required: {{.Required}}},
			{{- end}}
		},
		{{- end}}
	},
{{- end}}
}
`

var toolsTemplate = template.Must(template.New("tools").Funcs(template.FuncMap{
	"q": strconv.Quote,
}).Parse(toolsTemplateText))
