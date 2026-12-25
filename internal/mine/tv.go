package mine

import (
	"context"
	"errors"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/jackc/pgx/v5"
)

// TV that is paired by its code (docver sxsw-web, changes/first-version.md). Its screen id
// is enough to play on it, so it isn't part of this.
type TV struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Mine bool   `json:"mine"` // the person paired it; else somebody in their crew
}

const maxTVs = 10 // per person

// the TVs the person may play on: their own and the crew's
const reachable = `(t.sub = $1 OR t.sub IN (SELECT o.sub FROM crew_members me JOIN crew_members o ON o.crew_id = me.crew_id WHERE me.sub = $1))`

// TVs in the order they were added, the person's own first.
func TVs(ctx context.Context, tx pgx.Tx, sub string) ([]TV, error) {
	rows, err := tx.Query(ctx, `SELECT id, name, sub = $1 FROM tvs t WHERE `+reachable+` ORDER BY sub <> $1, id`, sub)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[TV])
}

// CanAddTV: checked before the code is used up.
func CanAddTV(ctx context.Context, tx pgx.Tx, sub, name string) (string, error) {
	name, err := checkText("name", name, 60)
	if err != nil {
		return "", err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM tvs WHERE sub = $1`, sub).Scan(&n); err != nil {
		return "", err
	}
	if n >= maxTVs {
		return "", Conflict("you have ten TVs: remove one first")
	}
	return name, nil
}

// AddTV keeps a paired TV; pairing it again renames it.
func AddTV(ctx context.Context, tx pgx.Tx, sub, name, screen string) (id int64, err error) {
	err = tx.QueryRow(ctx, `INSERT INTO tvs (sub, name, screen_id) VALUES ($1, $2, $3)
		ON CONFLICT (sub, screen_id) DO UPDATE SET name = EXCLUDED.name RETURNING id`, sub, name, screen).Scan(&id)
	return id, err
}

// RemoveTV: only who paired it. unused: nobody else has the same TV.
func RemoveTV(ctx context.Context, tx pgx.Tx, sub string, id int64) (screen string, unused bool, err error) {
	err = tx.QueryRow(ctx, `DELETE FROM tvs WHERE id = $1 AND sub = $2 RETURNING screen_id`, id, sub).Scan(&screen)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, ErrNotFound
	}
	if err != nil {
		return "", false, err
	}
	err = tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM tvs WHERE screen_id = $1)`, screen).Scan(&unused)
	return screen, unused, err
}

// Screen of a TV the person may play on.
func Screen(ctx context.Context, tx pgx.Tx, sub string, id int64) (screen string, err error) {
	err = tx.QueryRow(ctx, `SELECT screen_id FROM tvs t WHERE id = $2 AND `+reachable, sub, id).Scan(&screen)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return screen, err
}

// Clip of an artist that may be played: the one asked for, or the card's first.
func Clip(ctx context.Context, tx pgx.Tx, artist int64, video string) (string, error) {
	err := tx.QueryRow(ctx, `SELECT video_id FROM artist_videos WHERE artist_id = $1 AND NOT hidden AND ($2 = '' OR video_id = $2)
		ORDER BY `+items.VideoOrder+` LIMIT 1`, artist, video).Scan(&video)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return video, err
}

// TVWorked notes that the TV answered.
func TVWorked(ctx context.Context, tx pgx.Tx, id int64) error {
	_, err := tx.Exec(ctx, `UPDATE tvs SET last_ok = now() WHERE id = $1`, id)
	return err
}
