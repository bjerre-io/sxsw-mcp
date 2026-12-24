package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type LineupAct struct {
	Name    string  `json:"name" jsonschema:"the act as the listing writes it"`
	SetTime *string `json:"set_time,omitempty" jsonschema:"HH:MM, when known"`
}

type SetLineupArgs struct {
	Year      int         `json:"year"`
	SourceKey string      `json:"source_key" jsonschema:"the party's source_key (parties)"`
	Acts      []LineupAct `json:"acts" jsonschema:"the whole bill in the order they play"`
	Source    *string     `json:"source,omitempty" jsonschema:"where the bill is from, a URL"`
	Clear     bool        `json:"clear,omitempty" jsonschema:"true with no acts: take the lineup away"`
}

// SetLineup replaces the whole bill of a party. The names are tied to the year's acts by
// triggers (00012); those that aren't come back in the answer.
func (t *Tools) SetLineup(ctx context.Context, req *mcp.CallToolRequest, a SetLineupArgs) (*mcp.CallToolResult, any, error) {
	if !canWrite(req) {
		return toolError(errReadOnly)
	}
	if (len(a.Acts) == 0) != a.Clear {
		return toolError(errors.New("acts: want the whole bill, or none and clear"))
	}
	seen := map[string]bool{}
	for i, x := range a.Acts {
		name := strings.Join(strings.Fields(x.Name), " ")
		switch key := strings.ToLower(name); {
		case name == "":
			return toolError(fmt.Errorf("act %d has no name", i+1))
		case seen[key]:
			return toolError(fmt.Errorf("%s is on the bill twice", name))
		default:
			seen[key] = true
		}
		a.Acts[i].Name = name
	}
	unmatched := []string{}
	err := t.writeTx(ctx, func(tx pgx.Tx) error {
		var party int64
		if err := tx.QueryRow(ctx, `SELECT id FROM parties WHERE year = $1 AND source_key = $2 FOR UPDATE`, a.Year, a.SourceKey).Scan(&party); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errors.New("no such party: add it with upsert_party first")
			}
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM lineup WHERE party_id = $1`, party); err != nil {
			return err
		}
		for i, x := range a.Acts {
			var act *int64
			if err := tx.QueryRow(ctx, `INSERT INTO lineup (party_id, artist_name, set_order, set_time, source)
				VALUES ($1, $2, $3, $4::text::time, $5) RETURNING artist_id`, party, x.Name, i+1, x.SetTime, a.Source).Scan(&act); err != nil {
				return err
			}
			if act == nil {
				unmatched = append(unmatched, x.Name)
			}
		}
		return nil
	})
	if err != nil {
		return toolError(err)
	}
	return result(map[string]any{"acts": len(a.Acts), "matched": len(a.Acts) - len(unmatched), "unmatched": unmatched})
}

func (t *Tools) registerLineup(s *mcp.Server) {
	yes := true
	mcp.AddTool(s, &mcp.Tool{Name: "set_lineup",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &yes, IdempotentHint: true, Title: "Set who plays a showcase"},
		Description: "Set the whole bill of a party or showcase (key: year, source_key; add it with upsert_party first), in the order the acts play. " +
			"Replaces the bill that was there. Names are tied to the year's artists when they are the same (case and spacing ignored), never guessed; " +
			"the others come back as unmatched and are kept as written (also in the unmatched_lineup_names view). Needs the sxsw-write group."}, t.SetLineup)
}
