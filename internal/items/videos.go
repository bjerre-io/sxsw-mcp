package items

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// VideoOrder is the order an artist's YouTube links are shown in: SXSW's own pick, then
// popular songs, then live.
const VideoOrder = `array_position(array['sxsw','popular','live'], kind), rank`

// HideVideo drops a wrong YouTube link of an artist for good. The row stays,
// hidden and without YouTube's data: it says "never this one" to the later runs. An id the
// artist doesn't have yet gets such a row too.
func HideVideo(ctx context.Context, tx pgx.Tx, artistID int64, videoID string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO artist_videos (artist_id, video_id, kind, how, hidden) VALUES ($1, $2, 'popular', 'person', true)
		ON CONFLICT (artist_id, video_id) DO UPDATE SET hidden = true, title = NULL, channel_id = NULL,
		  channel_title = NULL, published = NULL, duration_s = NULL, views = NULL`, artistID, videoID)
	return err
}
