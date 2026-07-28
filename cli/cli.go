// Package cli 提供 mcp 模块的命令行子命令(代码生成等 build-time 工具),
// 与 HTTP/网关运行时逻辑分离,命令定义自包含于本包。
package cli

import (
	"log/slog"
	"os"

	"git.nas.hexwoo.com/hexwoo/swagger-mcp-golang/gen"

	"github.com/spf13/cobra"
)

// RegisterCLI 把 mcp 相关子命令(stock gen-mcp-tools)挂到 rootCmd。
// gen-mcp-tools 是 build-time 工具,以 PersistentPreRunE 覆盖 rootCmd 的 app.Setup,
// 不依赖运行时配置与基础设施;命令定义、flag 全部留在本自包含子包内。
func RegisterCLI(rootCmd *cobra.Command) {
	var swaggerPath, outPath, urlPrefix, replaceUrlPrefix string

	cmd := &cobra.Command{
		Use:   "gen-mcp-tools",
		Short: "由 swagger 文档生成 MCP tool 声明",
		Long:  `解析 swagger.json(Swagger 2.0),把接口生成为 MCP tool 声明式表`,
		// 覆盖 rootCmd.PersistentPreRunE:跳过 app.Setup(本命令不依赖配置/基础设施)。
		PersistentPreRunE: func(_ *cobra.Command, _ []string) error { return nil },
		Run: func(_ *cobra.Command, _ []string) {
			if err := gen.Run(swaggerPath, outPath, urlPrefix, replaceUrlPrefix); err != nil {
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
		"internal/modules/mcp/tools_generated.go", "产物输出路径")

	rootCmd.AddCommand(cmd)
}
