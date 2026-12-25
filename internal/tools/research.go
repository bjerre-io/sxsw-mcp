package tools

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/bjerre-io/sxsw-mcp/internal/research"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Bios, press and a cited summary per artist (docver set sxsw-artist-insights,
// changes/artist-research.md), for a Claude routine that reads the web.

type ResearchTodoArgs struct {
	Year  int  `json:"year"`
	Limit *int `json:"limit,omitempty" jsonschema:"at most this many artists (default 5, max 25)"`
}

type RecordResearchArgs struct {
	Year int            `json:"year"`
	Name string         `json:"name" jsonschema:"the artist's name in the tracker"`
	Docs []research.Doc `json:"docs" jsonschema:"every page read, also the wrong ones; none when nothing was found"`
}

type RecordSummaryArgs struct {
	Year       int     `json:"year"`
	Name       string  `json:"name" jsonschema:"the artist's name in the tracker"`
	Summary    string  `json:"summary" jsonschema:"60-100 words, every sentence ending in citations like [2] or [1][3], n as in sources"`
	InputsHash string  `json:"inputs_hash" jsonschema:"as it came with the sources"`
	Model      *string `json:"model,omitempty" jsonschema:"the model that wrote it"`
	Retry      bool    `json:"retry,omitempty" jsonschema:"true for the second try after a refusal; if it fails too it is kept for a person to review"`
	Replace    bool    `json:"replace,omitempty" jsonschema:"true to replace a good summary of the same sources"`
}

type OutletsArgs struct {
	Hometown *string `json:"hometown,omitempty" jsonschema:"as the tracker writes it, e.g. Eau Claire, WI; all outlets without it"`
}

type UpsertOutletArgs struct {
	Domain    string   `json:"domain" jsonschema:"e.g. volumeone.org, without www"`
	Name      string   `json:"name"`
	Scope     string   `json:"scope" jsonschema:"national, local, international, label or reference"`
	Kind      *string  `json:"kind,omitempty" jsonschema:"magazine, paper, alt-weekly, blog, radio, label or database"`
	Hometowns []string `json:"hometowns,omitempty" jsonschema:"for local: the hometowns it covers, exactly as the tracker writes them; added to those it has"`
	Country   *string  `json:"country,omitempty"`
	Lang      *string  `json:"lang,omitempty"`
	RSSURL    *string  `json:"rss_url,omitempty"`
	Note      *string  `json:"note,omitempty"`
}

func (t *Tools) ResearchTodo(ctx context.Context, _ *mcp.CallToolRequest, a ResearchTodoArgs) (*mcp.CallToolResult, any, error) {
	limit := 5
	if a.Limit != nil {
		limit = min(max(*a.Limit, 1), 25)
	}
	var out map[string]any
	err := t.readTx(ctx, func(tx pgx.Tx) error {
		list, due, err := research.Due(ctx, tx, a.Year, limit)
		out = map[string]any{"artists": list, "due": due,
			"how": "Follow the prompt artist_research (list with table prompts has it too): read the pending pages, search the web and the hometown's outlets, " +
				"record_research once per artist, then record_summary when it says one is due. No outlets for a hometown: find them first and save them with upsert_outlet."}
		return err
	})
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

// toSummarise is what a summary is written from, and whether one is due.
func toSummarise(ctx context.Context, tx pgx.Tx, id int64, out map[string]any) error {
	sources, err := research.Sources(ctx, tx, id)
	if err != nil {
		return err
	}
	hash := research.Hash(sources)
	var due bool
	if err := tx.QueryRow(ctx, `SELECT $2::text IS NOT NULL AND NOT EXISTS (SELECT 1 FROM artist_summary WHERE artist_id = $1 AND inputs_hash = $2)`, id, hash).Scan(&due); err != nil {
		return err
	}
	out["sources"], out["inputs_hash"], out["summary_due"] = sources, hash, due
	return nil
}

func (t *Tools) RecordResearch(ctx context.Context, req *mcp.CallToolRequest, a RecordResearchArgs) (*mcp.CallToolResult, any, error) {
	if !canWrite(req) {
		return toolError(errReadOnly)
	}
	if len(a.Docs) > 40 {
		return toolError(errors.New("at most 40 pages at a time"))
	}
	out := map[string]any{"name": a.Name}
	err := t.writeTx(ctx, func(tx pgx.Tx) error {
		id, err := artistID(ctx, tx, a.Year, a.Name)
		if err != nil {
			return err
		}
		if out["pages"], err = research.Record(ctx, tx, id, a.Docs); err != nil {
			return err
		}
		return toSummarise(ctx, tx, id, out)
	})
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

func (t *Tools) RecordSummary(ctx context.Context, req *mcp.CallToolRequest, a RecordSummaryArgs) (*mcp.CallToolResult, any, error) {
	if !canWrite(req) {
		return toolError(errReadOnly)
	}
	out := map[string]any{"name": a.Name}
	err := t.writeTx(ctx, func(tx pgx.Tx) error {
		id, err := artistID(ctx, tx, a.Year, a.Name)
		if err != nil {
			return err
		}
		status, problems, err := research.Summarise(ctx, tx, id, a.Summary, a.InputsHash, a.Model, a.Retry, a.Replace)
		out["status"] = status
		if len(problems) > 0 {
			out["problems"] = problems
		}
		return err
	})
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

func (t *Tools) ArtistResearch(ctx context.Context, _ *mcp.CallToolRequest, a ArtistSourcesArgs) (*mcp.CallToolResult, any, error) {
	out := map[string]any{"name": a.Name, "year": a.Year}
	err := t.readTx(ctx, func(tx pgx.Tx) error {
		id, err := artistID(ctx, tx, a.Year, a.Name)
		if err != nil {
			return err
		}
		if out["research"], err = research.Read(ctx, tx, id, true); err != nil {
			return err
		}
		if out["not_counted"], err = rowsJSON(ctx, tx, `SELECT url, match, reasons, several_acts, contradicts, http_status, checked::text FROM artist_docs
			WHERE artist_id = $1 AND match IN ('rejected', 'pending') ORDER BY id`, id); err != nil {
			return err
		}
		return toSummarise(ctx, tx, id, out)
	})
	if err != nil {
		return toolError(err)
	}
	return result(out)
}

func (t *Tools) Outlets(ctx context.Context, _ *mcp.CallToolRequest, a OutletsArgs) (*mcp.CallToolResult, any, error) {
	var rows []map[string]any
	err := t.readTx(ctx, func(tx pgx.Tx) (err error) {
		rows, err = rowsJSON(ctx, tx, `SELECT domain, name, scope, kind, hometowns, country, lang, rss_url, note, checked::text
			FROM outlets WHERE $1::text IS NULL OR $1 = ANY(hometowns) ORDER BY scope, name`, a.Hometown)
		return err
	})
	if err != nil {
		return toolError(err)
	}
	return result(map[string]any{"outlets": rows})
}

func (t *Tools) UpsertOutlet(ctx context.Context, req *mcp.CallToolRequest, a UpsertOutletArgs) (*mcp.CallToolResult, any, error) {
	if !canWrite(req) {
		return toolError(errReadOnly)
	}
	domain := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(a.Domain)), "www.")
	if a.Hometowns == nil {
		a.Hometowns = []string{}
	}
	slices.Sort(a.Hometowns)
	var pages int64
	unknown := []string{}
	err := t.writeTx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT array(SELECT h FROM unnest($1::text[]) h WHERE NOT EXISTS (SELECT 1 FROM artists WHERE hometown = h))`, a.Hometowns).Scan(&unknown); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO outlets AS o (domain, name, scope, kind, hometowns, country, lang, rss_url, note)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (domain) DO UPDATE SET name = EXCLUDED.name, scope = EXCLUDED.scope, kind = coalesce(EXCLUDED.kind, o.kind),
			  hometowns = array(SELECT DISTINCT h FROM unnest(o.hometowns || EXCLUDED.hometowns) h ORDER BY h),
			  country = coalesce(EXCLUDED.country, o.country), lang = coalesce(EXCLUDED.lang, o.lang),
			  rss_url = coalesce(EXCLUDED.rss_url, o.rss_url), note = coalesce(EXCLUDED.note, o.note), checked = current_date`,
			domain, a.Name, a.Scope, a.Kind, a.Hometowns, a.Country, a.Lang, a.RSSURL, a.Note); err != nil {
			return err
		}
		// Pages of it that were there before it was; a closer domain keeps its own.
		tag, err := tx.Exec(ctx, `UPDATE artist_docs d SET outlet = $1 FROM (SELECT id, regexp_replace(lower(substring(url from '^https://([^/:?#]+)')), '^www\.', '') AS host FROM artist_docs) h
			WHERE h.id = d.id AND (h.host = $1 OR right(h.host, length($1) + 1) = '.' || $1) AND (d.outlet IS NULL OR length(d.outlet) < length($1))`, domain)
		if err != nil {
			return err
		}
		pages = tag.RowsAffected()
		// Being an outlet of the hometown counts for a page.
		rows, err := tx.Query(ctx, `SELECT DISTINCT artist_id FROM artist_docs WHERE outlet = $1 AND checked IS NOT NULL ORDER BY 1`, domain)
		if err != nil {
			return err
		}
		acts, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return err
		}
		for _, id := range acts {
			if err := research.Rematch(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return toolError(err)
	}
	out := map[string]any{"domain": domain, "pages_linked": pages}
	if len(unknown) > 0 {
		out["hometowns_not_in_the_tracker"] = unknown
	}
	return result(out)
}

func (t *Tools) registerResearch(s *mcp.Server) {
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	f := false
	w := func(title string) *mcp.ToolAnnotations {
		return &mcp.ToolAnnotations{DestructiveHint: &f, IdempotentHint: true, Title: title}
	}
	mcp.AddTool(s, &mcp.Tool{Name: "research_todo", Annotations: ro,
		Description: "The research routine's work list: a year's artists whose bios and press are due (never looked at, a new release, pages to read, over 30 days ago, a summary to write), each with why, what a page can be checked against (places, releases, top tracks, ids), the pages known and the hometown's outlets. The prompt artist_research says how to work through it."}, t.ResearchTodo)
	mcp.AddTool(s, &mcp.Tool{Name: "record_research", Annotations: w("Record the pages read about an artist"),
		Description: "Record the web pages read about one artist: address, kind, whether the page names the act, the anchors that tie it to this act (only what the page itself says), and short claims in your own words, never passages. " +
			"The server decides which pages count: confirmed (two anchors the tracker knows, or linked from the act's MusicBrainz entry), probable (one) or rejected. Labels and members count as anchors once two confirmed pages agree. " +
			"A page sent again replaces what was stored, except when it can't be read for now (an http_status other than 404 and 410): then what it said stays. Answers with each page's match, the numbered sources for a summary, their inputs_hash and whether a summary is due. Needs the sxsw-write group."}, t.RecordResearch)
	mcp.AddTool(s, &mcp.Tool{Name: "record_summary", Annotations: w("Record an artist's summary"),
		Description: "Store an artist's summary, written only from the numbered sources of record_research or artist_research (the prompt artist_summary says how). Refused, with the reasons, unless every sentence ends in citations and has no name, number or quote that the cited claims lack. " +
			"Fix it and send it once more with retry true; failing again it is kept as needs_review and not shown. Needs the sxsw-write group."}, t.RecordSummary)
	mcp.AddTool(s, &mcp.Tool{Name: "artist_research", Annotations: ro,
		Description: "What the web says about one artist: the cited summary, the pages by bio, national, local and label with their claims, the pages not counted and why, and the numbered sources with their inputs_hash for writing a summary."}, t.ArtistResearch)
	mcp.AddTool(s, &mcp.Tool{Name: "outlets", Annotations: ro,
		Description: "Outlets that write about music: those of one hometown, or all."}, t.Outlets)
	mcp.AddTool(s, &mcp.Tool{Name: "upsert_outlet", Annotations: w("Add or update an outlet"),
		Description: "Add or update an outlet (key: domain): a local paper, alt-weekly, radio station or blog of a hometown, a national magazine, a label. Needs the sxsw-write group."}, t.UpsertOutlet)
}
