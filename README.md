# sxsw-mcp

The SXSW tracker (artists, speakers, parties, films, venues) on PostgreSQL, served
as an MCP server over Streamable HTTP. Runs on a NixOS fleet behind a Cloudflare
Worker and tunnel; people sign in with an OAuth server (Rauthy) and the tokens are
checked again here.

- `cmd/sxsw`: the server. Configuration from the environment (see the top of
  `cmd/sxsw/main.go`); applies the schema (`internal/store/migrations`) at start.
- `cmd/sxsw-import`: one-time copy of the old SQLite/D1 database into an empty schema.
  Stops on any value that doesn't convert; prints counts and key hashes from both sides.

## Tools
Read: `schema`, `search` (full text + fuzzy names), `list`, `list_parties` (day plan
with overlaps), `query` (one read-only SELECT, 5 s, 500 rows, under a SELECT-only role).
Write (group `sxsw-write`): `upsert_artist`, `upsert_speaker`, `upsert_party`,
`upsert_film`, `upsert_venue`, `upsert_ai_resource`, `log_refresh`. No deletes.

Artist insights (design: docver set `sxsw-artist-insights`):
- `lastfm_todo` (read): the Last.fm routine's work list. Last.fm needs a paid key for its
  API, so a Claude routine looks artists up with the Last.fm connector and writes them
  with `record_lastfm` (write): identity and how sure, a dated listening snapshot, tags,
  similar artists, top tracks. Figures, tags, edges and tracks are stored only for a `match`.
- `start_enrichment` (write) and `enrichment_status` (read): MusicBrainz and Deezer
  (identity, MusicBrainz tags, Deezer fan snapshots and top tracks), run in the
  background by the server, also every `ENRICH_EVERY` (default a week), no keys needed;
  and YouTube (below), every `YOUTUBE_EVERY` (default a day). `what` picks one or both.
- `artist_videos` (read), `hide_video` and `add_video` (write): YouTube links per
  artist: SXSW's showcase-playlist pick (`YOUTUBE_SXSW_PLAYLISTS`), up to three popular
  songs from the artist's channel, up to two live performances (session channels in
  `live_channels` first). Needs `YOUTUBE_API_KEY`; the run stops for the day at
  `YOUTUBE_DAILY_UNITS` and carries on in the next. Every run refreshes the stored
  videos, and rows not refreshed for 30 days are dropped (YouTube's storage rule). A
  hidden video is never picked again; an added one is kept.
- `artist_sources` (read): one artist's identities, snapshots, tags, similar artists,
  YouTube links and links to other showcase acts (view `showcase_links`).
- `identity_review` (read) and `set_artist_id` (write): uncertain and shared names to
  settle; a person's answer (`how = person`) is kept by later runs.

The `prompts` table is served as MCP prompts.

Venues have `lat`/`lng` (set both or neither). A party links to the venue of the same
year whose name matches its `venue` text, ignoring case and spacing (`parties.venue_id`,
kept up to date by triggers). Names with no match are in the `unmatched_party_venues`
view.

Artists have Last.fm fields: `lastfm_name` (the page checked), `lastfm_listeners`,
`lastfm_plays`, `lastfm_checked`, and `lastfm_match`: `match`, `shared_name` (the page
mixes several acts, so the counts aren't theirs alone), `uncertain` or `not_found`.

## JSON API
For the web app (sxsw-web). It's off unless `API_PREFIX` is set (the fleet uses
`/sxsw/api`), and read-only:
- `GET /v1/years`: the years with data.
- `GET /v1/venues?year=`: a GeoJSON FeatureCollection of the venues that have
  coordinates, plus `unplaced` (no coordinates) and `unmatched` (party venue names with
  no venue row).
- `GET /v1/parties?year=&date=&venue_id=&free=1&no_badge=1&include_cancelled=1`: in
  start-time order, each with the same day's overlapping parties (an end time before
  the start time counts as past midnight).
- `GET /v1/artists/{id}/videos`: the artist's YouTube links in the order to show them.

Routes name their columns: no notes, sources or source keys. Responses are
`Cache-Control: private, max-age=60`.

## Auth
A request needs a bearer access token from the configured issuer, signed with a key
from its JWKS, with this server's URL in `aud` (RFC 8707), `typ` = `Bearer`, a user
(`sub`), and a group from `READ_GROUPS`. Unauthenticated requests get 401 with
`resource_metadata` (RFC 9728), served at
`/.well-known/oauth-protected-resource/<path>`.

The JSON API applies the same checks, except that `aud` must be `API_AUDIENCE`, the
web client's id (`sxsw-web`). MCP tokens don't work there, and web tokens don't work on
MCP. Without a valid token it returns a plain 401 (no MCP discovery); outside the
groups, 403.

## Database
Role `sxsw` owns database `sxsw` and must be a member of `sxsw_read` (NOLOGIN), which
the `query` tool switches to. Both are created by whoever runs PostgreSQL.

## Tests
`go test ./...` with `initdb` and `postgres` (PostgreSQL 15+) in `PATH`: each test
starts a throwaway cluster on a Unix socket. The data in tests is made up.
