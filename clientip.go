package mcp

import "context"

// clientIPCtxKey 是注入 context 的客户端 IP 键,用空结构体避免被其他包误读。
type clientIPCtxKey struct{}

// WithClientIP 把客户端 IP 注入 context,供 forward 透传给后端(由挂载层调用)。
// 与 token 的注入同模式:HTTP 层注入,forward 层读取。
func WithClientIP(ctx context.Context, ip string) context.Context {
	return context.WithValue(ctx, clientIPCtxKey{}, ip)
}

// ClientIPFromContext 取出挂载层注入的客户端 IP。空串表示未注入。
func ClientIPFromContext(ctx context.Context) string {
	ip, _ := ctx.Value(clientIPCtxKey{}).(string)
	return ip
}
