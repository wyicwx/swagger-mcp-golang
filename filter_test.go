package mcp

import (
	"context"
	"testing"
)

// TestVisibleTools 验证 ToolFilter 的 nil/空/子集 语义。
func TestVisibleTools(t *testing.T) {
	all := fixtureTools() // products_list, products_get

	t.Run("nil filter returns all", func(t *testing.T) {
		got := visibleTools(context.Background(), nil, nil, "tok", all)
		if len(got) != len(all) {
			t.Fatalf("nil filter: got %d tools, want %d", len(got), len(all))
		}
	})

	t.Run("filter returning nil returns all", func(t *testing.T) {
		f := ToolFilter(func(_ context.Context, _ any, _ string, _ []ToolSpec) []ToolSpec { return nil })
		got := visibleTools(context.Background(), f, nil, "tok", all)
		if len(got) != len(all) {
			t.Fatalf("nil-returning filter: got %d tools, want %d", len(got), len(all))
		}
	})

	t.Run("filter returning empty hides all", func(t *testing.T) {
		f := ToolFilter(func(_ context.Context, _ any, _ string, _ []ToolSpec) []ToolSpec { return []ToolSpec{} })
		got := visibleTools(context.Background(), f, nil, "tok", all)
		if len(got) != 0 {
			t.Fatalf("empty-returning filter: got %d tools, want 0", len(got))
		}
	})

	t.Run("filter returns subset with params intact", func(t *testing.T) {
		f := ToolFilter(func(_ context.Context, _ any, _ string, a []ToolSpec) []ToolSpec { return []ToolSpec{a[0]} })
		got := visibleTools(context.Background(), f, nil, "tok", all)
		if len(got) != 1 || got[0].Name != all[0].Name {
			t.Fatalf("subset filter: got %+v, want [%s]", got, all[0].Name)
		}
		if len(got[0].Params) != len(all[0].Params) {
			t.Errorf("subset tool params lost: got %d, want %d", len(got[0].Params), len(all[0].Params))
		}
	})
}
