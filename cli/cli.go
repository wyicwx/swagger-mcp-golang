// Package cli 提供 mcp 模块的命令行子命令(代码生成等 build-time 工具),
// 与 HTTP/网关运行时逻辑分离,命令定义自包含于本包。
package cli

import (
	"log/slog"
	"os"

	"git.nas.hexwoo.com/hexwoo/swagger-mcp-golang/gen"

	"github.com/spf13/cobra"
)

// Option 配置 gen-mcp-tools 子命令。目前仅支持注入声明式权限表;后续扩展按需追加。
type Option func(*config)

// config 承载子命令的可配置项,由 Option 填充。
type config struct {
	permProvider func() []gen.PermSpec
}

// WithPermProvider 注入声明式权限表来源(由主项目侧提供,闭包捕获业务 perm 包,
// 库不 import 业务代码)。生成器据此把每个 tool 的 Resource/Action 填入 ToolSpec,
// 并强制穷举(未声明路由报错)。不传则不填充权限(向后兼容)。
func WithPermProvider(fn func() []gen.PermSpec) Option {
	return func(c *config) { c.permProvider = fn }
}

// RegisterCLI 把 mcp 相关子命令(stock gen-mcp-tools)挂到 rootCmd。
// gen-mcp-tools 是 build-time 工具,以 PersistentPreRunE 覆盖 rootCmd 的 app.Setup,
// 不依赖运行时配置与基础设施;命令定义、flag 全部留在本自包含子包内。
// opts 用于注入声明式权限表(WithPermProvider),使生成产物带 ToolFilter 所需的权限字段。
func RegisterCLI(rootCmd *cobra.Command, opts ...Option) {
	cfg := &config{}
	for _, o := range opts {
		o(cfg)
	}

	var swaggerPath, outPath, urlPrefix, replaceUrlPrefix string

	cmd := &cobra.Command{
		Use:   "gen-mcp-tools",
		Short: "由 swagger 文档生成 MCP tool 声明",
		Long:  `解析 swagger.json(Swagger 2.0),把接口生成为 MCP tool 声明式表`,
		// 覆盖 rootCmd.PersistentPreRunE:跳过 app.Setup(本命令不依赖配置/基础设施)。
		PersistentPreRunE: func(_ *cobra.Command, _ []string) error { return nil },
		Run: func(_ *cobra.Command, _ []string) {
			var lookup gen.PermLookup
			if cfg.permProvider != nil {
				perms := cfg.permProvider()
				lookup = func(method, path string) (gen.PermSpec, bool) {
					for _, p := range perms {
						if p.Method == method && p.Path == path {
							return p, true
						}
					}
					return gen.PermSpec{}, false
				}
			}
			if err := gen.Run(swaggerPath, outPath, urlPrefix, replaceUrlPrefix, lookup); err != nil {
				slog.Error("gen-mcp-tools 失败", "error", err)
				os.Exit(1)
			}
		},
	}

	// 指定 swagger 文档路径
	cmd.Flags().StringVar(&swaggerPath, "swagger",
		"internal/http/docs/swagger.json", "swagger 文档路径")

	// 指定替换的 api 前缀
	cmd.Flags().StringVar(&urlPrefix, "prefix",
		"/web", "替换的 api 前缀")

	// 指定替换后的 api 前缀
	cmd.Flags().StringVar(&replaceUrlPrefix, "replace-prefix",
		"/api/v1", "替换后的 api 前缀")

	// 指定产物输出路径
	cmd.Flags().StringVar(&outPath, "output",
		"internal/http/mcp/generated.go", "产物输出路径")

	rootCmd.AddCommand(cmd)
}
