package tools

import (
	"context"
	"errors"

	"github.com/bjerre-io/sxsw-mcp/internal/mine"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// caller is the signed-in person, from the verified token.
func caller(req *mcp.CallToolRequest) (string, error) {
	if req == nil || req.Extra == nil || req.Extra.TokenInfo == nil || req.Extra.TokenInfo.UserID == "" {
		return "", errors.New("no signed-in person")
	}
	return req.Extra.TokenInfo.UserID, nil
}

type MyListsArgs struct {
	ListID int64 `json:"list_id,omitempty" jsonschema:"one list, with its items in order; without it all your lists"`
}

func (t *Tools) MyLists(ctx context.Context, req *mcp.CallToolRequest, a MyListsArgs) (*mcp.CallToolResult, any, error) {
	sub, err := caller(req)
	if err != nil {
		return toolError(err)
	}
	var out any
	err = t.readTx(ctx, func(tx pgx.Tx) error {
		if a.ListID != 0 {
			out, err = mine.Get(ctx, tx, sub, a.ListID)
			return err
		}
		ls, err := mine.Lists(ctx, tx, sub)
		out = map[string]any{"lists": ls}
		return err
	})
	if errors.Is(err, mine.ErrNotFound) {
		return toolError(errors.New("you have no such list"))
	}
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

type MyRatingsArgs struct {
	Year   int    `json:"year,omitempty" jsonschema:"festival year, e.g. 2027; all years when omitted"`
	Kind   string `json:"kind,omitempty" jsonschema:"artist, film or speaker; all when omitted"`
	Triage string `json:"triage,omitempty" jsonschema:"must, maybe or skip; all when omitted"`
}

func (t *Tools) MyRatings(ctx context.Context, req *mcp.CallToolRequest, a MyRatingsArgs) (*mcp.CallToolResult, any, error) {
	sub, err := caller(req)
	if err != nil {
		return toolError(err)
	}
	var out []mine.Rated
	if err := t.readTx(ctx, func(tx pgx.Tx) (err error) {
		out, err = mine.Ratings(ctx, tx, sub, a.Year, a.Kind, a.Triage)
		return err
	}); err != nil {
		return toolError(err)
	}
	return result(map[string]any{"ratings": out})
}
