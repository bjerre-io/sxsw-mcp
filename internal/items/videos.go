package items

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// HideVideo drops a wrong YouTube link of an artist for good. A hidden row keeps only
// the id: it is a "never this one" marker, not YouTube data.
func HideVideo(ctx context.Context, tx pgx.Tx, artistID int64, videoID string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO artist_videos (artist_id, video_id, kind, how, hidden) VALUES ($1, $2, 'popular', 'person', true)
		ON CONFLICT (artist_id, video_id) DO UPDATE SET hidden = true, title = NULL, channel_id = NULL,
		  channel_title = NULL, published = NULL, duration_s = NULL, views = NULL`, artistID, videoID)
	return err
}
