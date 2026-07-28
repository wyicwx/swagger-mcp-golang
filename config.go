package mcp

import (
	gomcp "github.com/zhangpanda/gomcp"
)

type Config struct {
	Name           string
	Version        string
	BackendURL     string
	TokenValidator gomcp.TokenValidator
	ToolsSpec []ToolSpec
}
