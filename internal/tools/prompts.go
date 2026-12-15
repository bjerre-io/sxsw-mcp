package tools

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// SyncPrompts serves the prompts table as MCP prompts ("<name>" for the newest year
// that has it), reloading every interval until ctx ends.
func (t *Tools) SyncPrompts(ctx context.Context, s *mcp.Server, interval time.Duration) {
	served := map[string]bool{}
	for {
		if err := t.loadPrompts(ctx, s, served); err != nil {
			t.Log.Warn("prompts", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func (t *Tools) loadPrompts(ctx context.Context, s *mcp.Server, served map[string]bool) error {
	type row struct {
		Name, Purpose, Target, Prompt string
		Year                          int
	}
	rows, err := t.DB.Query(ctx, `
		SELECT DISTINCT ON (name) name, coalesce(purpose, ''), coalesce(target, ''), prompt, year
		FROM prompts ORDER BY name, year DESC`)
	if err != nil {
		return err
	}
	ps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		err := r.Scan(&x.Name, &x.Purpose, &x.Target, &x.Prompt, &x.Year)
		return x, err
	})
	if err != nil {
		return err
	}
	now := map[string]bool{}
	for _, p := range ps {
		now[p.Name] = true
		text := p.Prompt
		desc := p.Purpose
		if p.Target != "" {
			desc += " (for " + p.Target + ")"
		}
		s.AddPrompt(&mcp.Prompt{Name: p.Name, Description: desc},
			func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
				return &mcp.GetPromptResult{Description: desc, Messages: []*mcp.PromptMessage{
					{Role: "user", Content: &mcp.TextContent{Text: text}},
				}}, nil
			})
	}
	var gone []string
	for n := range served {
		if !now[n] {
			gone = append(gone, n)
		}
	}
	if len(gone) > 0 {
		s.RemovePrompts(gone...)
	}
	clear(served)
	for n := range now {
		served[n] = true
	}
	return nil
}
