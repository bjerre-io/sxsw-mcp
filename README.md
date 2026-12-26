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
`my_lists` and `my_ratings`: the caller's own lists and ratings from the web app (the
token's `sub`); `query` can't read those tables, so nobody sees another person's.
Write (group `sxsw-write`): `upsert_artist`, `upsert_speaker`, `upsert_party`,
`upsert_film`, `upsert_venue`, `upsert_ai_resource`, `log_refresh`. No deletes.

Artist insights (design: docver set `sxsw-artist-insights`):
- `lastfm_todo` (read): the Last.fm routine's work list. Last.fm needs a paid key for its
  API, so a Claude routine looks artists up with the Last.fm connector and writes them
  with `record_lastfm` (write): identity and how sure, a dated listening snapshot, tags,
  similar artists, top tracks. Figures, tags, edges and tracks are stored only for a `match`.
- `spotify_todo` (read) and `record_spotify` (write): the same for the "This Is" playlist
  Spotify makes of an artist, looked up with Spotify's connector, again after 30 days. The
  routine reports the playlists of an act's name with who their songs are by; the server
  decides whose they are (`internal/enrich/spotify.go`): by the act's Spotify artist if that is known
  (from MusicBrainz's link or a person), else by the name and a song the tracker has. Only a
  sure one is linked. Kept are the addresses (`artist_playlists`, `artist_ids`), not the songs.
- `start_enrichment` (write) and `enrichment_status` (read): MusicBrainz and Deezer
  (identity, MusicBrainz tags, Deezer fan snapshots and top tracks; acts a source was too
  busy for are tried once more at the end), run in the
  background by the server, also every `ENRICH_EVERY` (default a week), no keys needed;
  and YouTube (below), every `YOUTUBE_EVERY` (default a day). `what` picks one or both.
- `set_lineup` (write): who plays a party or showcase, the whole bill at once, in the order
  they play (`lineup`). Names are tied to the year's artists by triggers, case and spacing
  ignored and nothing guessed; the rest are in the `unmatched_lineup_names` view.
- Bios, press and a cited summary per artist. A Claude routine (Claude Duet) finds and reads
  the pages, following the prompt `artist_research`; the server judges and stores links and
  extracted claims, never the text of a page (`internal/research`). `research_todo` (read):
  the artists due, with what a page can be checked against and their hometown's outlets.
  `record_research` (write): the pages read for one artist. A page counts with the act's name
  and an anchor the tracker knows too (place, track, release, ...; places are compared by city,
  region and country with `place_regions` and the hand-kept `place_aliases`); two anchors or a link from
  the act's MusicBrainz entry make it `confirmed`, one `probable`, none `rejected`. Labels and
  members are anchors once two confirmed pages agree on them. `record_summary` (write): refused
  unless every sentence cites a stored page and has no name, number or quote those pages'
  claims lack; refused twice, it is kept as `needs_review` and not shown. `artist_research`
  and `outlets` (read), `upsert_outlet` (write).
- `artist_videos` (read), `hide_video` and `add_video` (write): YouTube links per
  artist: SXSW's showcase-playlist pick (`YOUTUBE_SXSW_PLAYLISTS`), up to eight popular
  songs from the artist's channel, up to five live performances, best first (session channels in
  `live_channels` first). Needs `YOUTUBE_API_KEY`; the run stops for the day at
  `YOUTUBE_DAILY_UNITS` and carries on in the next. Every run refreshes the stored
  videos, and rows not refreshed for 30 days are dropped (YouTube's storage rule). A
  hidden video is never picked again; an added one is kept.
- `artist_sources` (read): one artist's identities, snapshots, tags, similar artists,
  YouTube links and links to other showcase acts (view `showcase_links`).
- `identity_review` (read) and `set_artist_id` (write): uncertain and shared names to
  settle; a person's answer (`how = person`) is kept by later runs.
- `start_enrichment what=sound` (write): wakes the `sxsw-sound` worker (below), which
  analyses preview clips of the artists due; `all` doesn't include it (it is a separate
  program, and its own schedule is `SOUND_EVERY`). `enrichment_status` shows a `sound`
  block: the worker's last logged run, artists analysed / ok / due / without a source
  for the latest year, whether a run request is pending, the model sets in use.
- `set_artist_genre` (write) and `start_enrichment what=genres` (write): the Discogs
  genre and style per artist (`artist_genre`, below). `set_artist_genre` takes
  `artist_id` (or `year` and `name`), `genre`, optional `style` and `note`; genre and
  style must be one of the sound model's classes (`internal/store/seed/discogs_styles.txt`,
  case ignored), the style under that genre. It writes `source = person`, `confidence`
  NULL; `clear: true` removes the person's row and the vote decides again.
  `what=genres` reruns the vote over the year at once and returns the summary.
  `artist_sources` shows the chosen `genre` (genre, style, source, confidence,
  disputed, note, the sources that `voted`, `top_candidates`).
  It also has a `sound` summary (`status`, `model_set`, `analysed`, `clips`, `line`,
  `styles`, `styles_unsure`; null when not analysed).

- `artist_sound` (read): one artist (`artist_id`, or `year` and `name`): `sound`
  (`status`, `model_set`, `analysed`, `clips`, `tempo_feel`, `tempo_min`/`tempo_max`,
  `lufs`, `lra`, `danceability`, `voice`, `approachability`, `engagement`, `spread`,
  `moods`, `instruments`, `styles`, `styles_unsure`, `line`; null when not analysed),
  `tracks` (`title`, `source`, `bpm`, `key`, `mode`, `lufs`, `top_style`), `genre`
  (the block above) and `neighbours` (`rank`, `artist_id`, `name`, `cosine`,
  `listener_similar`: either act lists the other in `artist_similar` with source
  lastfm or deezer). Neighbours only for `status = ok`. Never the embedding.
- `sounds_like` (read): `artist` (name; `year` defaults to the latest) or `artist_id`:
  its stored sound neighbours; `artists` (up to 5 names of one year): the year's `ok`
  artists ranked by cosine to the mean of the inputs' unit embeddings (computed in Go),
  inputs left out. Only inputs with `status = ok` and the first such input's
  `model_set` are used (`inputs[].used`, `why`); candidates must share that model set.
  `limit` 10 (max 50). Returns `like` (`rank`, `artist_id`, `name`, `cosine`).

### The sound line
`internal/sound/read.go` (`Line`, `LineRules`), e.g. "mostly fast (128-164 BPM),
loud, dark/energetic, guitar-driven, sung". Parts in this order, each left out when
its input is missing, joined with ", ":
1. tempo: `tempo_feel` slow / mid / fast as "mostly slow" / "mostly mid-tempo" /
   "mostly fast", with the tracks' BPM range rounded ("(128-164 BPM)", or
   "(128 BPM)" when equal); mixed (the tracks really differ in speed, not
   half/double-time readings) as the range alone ("85-172 BPM"), or "mixed tempo"
   when there is no range;
2. loudness: "loud" if `lufs` > -9, "quiet" if `lufs` < -14, else nothing;
3. the top two moods joined with "/";
4. the top instrument (skipping `voice`) as its family + "-driven": guitar, bass,
   synth (synthesizer, pad, computer, sampler), beat (drummachine, beat), keys (piano,
   rhodes, organ, accordion, ...), string (strings, violin, cello, harp, orchestra),
   horn (brass, trumpet, trombone, saxophone), woodwind (flute, clarinet, oboe,
   harmonica), drum (drums, percussion, bongo, bell); an unknown label as itself;
5. voice: "sung" if `voice` >= 0.6, "instrumental" if <= 0.4, else "partly sung".

### The Discogs style vote
Design: docver set `sxsw-artist-insights`, `changes/sound-analysis.md` (R-4); code in
`internal/genre`. One row per artist in `artist_genre`, from three sources:
- **tags** (weight 0.4): the artist's Last.fm and MusicBrainz tags (`artist_tags`),
  each through `tag_style_map`, weighted by its stored weight 0-1;
- **sound** (0.4): `artist_sound.styles` (top five, by score) when `status = ok` and
  not `styles_unsure`;
- **sxsw** (0.2): the SXSW genre text split on "/" and "," (lower case, trimmed), each
  part through `tag_style_map`, one vote each.

Tags with no `tag_style_map` row or a NULL genre are ignored. Within a source the votes
are normalised to sum 1, then multiplied by the source weight; a source with no mapped
votes is left out, and the others are not rescaled. A genre-only mapping counts toward
its genre and no style. The winner is the genre with the most weight; its style the
style with the most weight within that genre (NULL with only genre-level votes);
`confidence` the winner genre's weight over all weight cast. `disputed`: the tags (or
the SXSW text when no tag maps) and the sound both voted and their top genres differ.
`candidates`: every (genre, style) with its `score` and what each source gave
(`from`), best first. No mapped vote at all: no row (a vote row is deleted). A person's
row (`source = person`) keeps its genre, style, confidence and note; a vote refreshes
only `candidates`, `disputed` and `taken`. The weights are starting values.

The vote runs for one artist after each sound result (`POST /v1/sound/{id}`, in the
same transaction, after the neighbours; the whole year when `replace_model_set`
dropped rows) and after `record_lastfm` stores tags; for the whole year after each
MusicBrainz/Deezer run and on `start_enrichment what=genres`. Year runs are logged in
`refresh_log`, category `genres` (`added` = vote rows written, `changed` = person rows
refreshed).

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
`/sxsw/api`). It writes only the caller's own lists and ratings (`/v1/me`):
- `GET /v1/years`: the years with data.
- `GET /v1/venues?year=`: a GeoJSON FeatureCollection of the venues that have
  coordinates, plus `unplaced` (no coordinates) and `unmatched` (party venue names with
  no venue row).
- `GET /v1/parties?year=&date=&venue_id=&free=1&no_badge=1&include_cancelled=1`: in
  start-time order, each with the same day's overlapping parties (an end time before
  the start time counts as past midnight).
- `GET /v1/artists/{id}/videos`: the artist's YouTube links in the order to show them.
- `DELETE /v1/artists/{id}/videos/{video}`: drop a wrong one for good, as `hide_video`; 204,
  403 without `sxsw-write`, 404 when the artist has no such clip.
- `GET /v1/artists/{id}/research`: `summary` (`text` with `[n]`, null when it needs review;
  `status`, `citations`: `n`, `url`, `outlet`, `title`), or null, `pages` by `bio`,
  `national`, `local` and `label`, `local_press`, `researched`.
- `GET /v1/artists/{id}`: the full card (404 unknown): `id`, `name`, `year`,
  `country`, `hometown`, `genre` (SXSW text), `austin_local`, `showcase` (`date`,
  `venue`), `latest_release` / `upcoming_release` (`title`, `date`, or null),
  `listening` per source, never mixed (`lastfm`: `listeners`, `plays`, `taken`;
  `deezer`: `fans`, `taken`; the latest snapshot each, or null), `tags` (per source,
  top 10: `tag`, `weight`), `similar_in_lineup` (listener-similar acts of the same
  year, either direction: `artist_id`, `name`, `sources`, `weight`), `style` (the
  Discogs genre block as in `artist_sources`, or null), `sound` (as `artist_sound`'s
  `sound`, with `line`; no tracks), `sound_neighbours` (as `artist_sound`'s
  `neighbours`), `videos` (as `/videos`), `links` (`site`, `url`: the act's own pages from
  MusicBrainz, places to listen first, its matched YouTube channel, Deezer and Spotify artist,
  and `spotify_playlist`, the "This Is" playlist that is surely the act's)
  and `thumbnail` (the first video's
  `i.ytimg.com/vi/{id}/mqdefault.jpg`, or null).
- `GET /v1/facets?year=&mode=music`: `year`, `mode`, `artists` (the year's count),
  `genres` (artists with an `artist_genre` row: `genre`, `count`, `disputed`,
  `no_style` (genre only), `styles`: `style`, `count`, `disputed`), `listed` (the
  others by their SXSW genre text split on "/" and ",", lower case: `genre`, `count`;
  an artist counts under each part) and `none` (neither). Biggest first, then by name.
  `mode` defaults to music. For `films` (by festival section) and `speakers` (by track,
  else session type): `year`, `mode`, `items`, `genres` (`genre`, `count`) and `none`.
  Every mode has `items`, the year's count.
- `GET /v1/items?year=&mode=&genre=…&style=…&listed=…&none=1&q=`: the items that fit one of
  the facets chosen (all of them without any), narrowed by a keyword: `items` (`id`, `name`, `genre` to show, `genres` it
  counts under in the facets, `detail` (hometown, directors or role), `country`, `thumbnail`, `rating`: the person's own, or null),
  `chosen`, the filter in words (`Rock (Post-Punk) or Pop, with "austin"`), and `name`, what a
  list made from it is called. `genre`, `style` and `listed` can be there several times:
  `genre` is a facet's value, `style` a Discogs style within one of them
  (`style=Rock:Post-Punk`; without a style the whole genre fits), `listed` one of `listed`,
  `none=1` the items without a genre. The form with one choice is still read:
  `genre=Rock&style=Post-Punk`, `genre=soul&listed=1`. `q` matches the words of the item (and an artist's tags) or part of its name.
  Unrated first, then by Last.fm listeners, then by name.
- `GET /v1/films/{id}` and `GET /v1/speakers/{id}`: the tracker's facts for one.

Under `/v1/me` everything belongs to the token's `sub`; a `sub` in a body or query is
ignored, and another person's list answers 404, as one that doesn't exist. The read
groups are enough. Tables: `lists`, `list_items`, `list_positions`, `ratings`, `crews`,
`crew_members`, `crew_invites`, `crew_decisions`, `crew_sessions`,
`tvs`.
- `GET /v1/me/lists`: `lists`, the last used first: `id`, `year`, `mode`, `name`,
  `filter`, `fixed` (made from no filter), `count`, `rated`, `arrived` (how many are marked
  as new), `mine`, `shared`, `by` (the owner's name in the crew, or
  null), `position` (the item the person was on, or null), `index`
  (its place, 1 first), `created`, `updated`, `opened`.
  Reading the lists, or one, first takes in what has come to match their filters: at the
  end, by listeners, then by name, and never what the person took out. Nothing leaves by
  itself.
- `POST /v1/me/lists` `{year, mode, filter: {picks: [{genre, styles} | {listed} | {none}], q}, name}`:
  saves what matches now, in the default order of `/v1/items`; 201 `{id}`. 400 when
  nothing matches. The filter with one choice, `{genre, style, listed: true, none, q}`, is
  still read.
- `GET /v1/me/lists/{id}`: the same fields with `items` in order; `new` in one that came in
  by itself in the last 14 days and that the person has not rated. (`new` of the list is
  empty here; in `my_lists`, which only reads, it is what would come in.)
- `PATCH /v1/me/lists/{id}` with any of `name`, `remove` (ids), `add` (ids of the list's
  mode and year, put at the end), `order` (every id of the list, once; those that came in by
  themselves may be missing and stay at the end) and `position`
  (an id), applied in that order, all or nothing; 204. 409 when `order` or `position`
  doesn't fit the list (it was changed on another device: read it again). A place on a
  removed item moves to the next one. `shared` (true or false, the owner only) opens
  the list to the owner's crew: its members see and edit the same items and order, each
  with their own `position` and `rated`.
- `DELETE /v1/me/lists/{id}`: the list is gone (204); the ratings of its items stay. 403 for
  a crew member who isn't its owner.
- `GET /v1/me/crew`: `crew`, or null: `id`, `name`, `created`, `members` (`name`, `you`,
  `joined`), `invites` (how many unused). A person is in one crew at most.
- `POST /v1/me/crew` `{name, as}`: makes one; `as` is what the others see. 204, 409 for
  someone in a crew. `DELETE` leaves it: the person's lists are private again, the others'
  are gone for them, their unused invites stop working; the last one ends the crew.
- `POST /v1/me/crew/invites`: 201 `{token, expires}`, single use, 7 days; only its hash is
  kept, so it is shown once. `DELETE` withdraws the crew's unused ones.
  With `{email}` the invite is for whoever signs in with that address, checked by Rauthy: 201
  `{id, email, expires}`, no token. With `RAUTHY_API_KEY` (a Rauthy API key, Users: read)
  409 `no_account` when nobody who can use the app has it, and 429 after 20 addresses in
  a day; without the key, or when Rauthy doesn't answer, any address is taken.
  `GET /v1/me/crew/invites` lists the open ones, `DELETE .../{id}` withdraws one.
- `GET /v1/me/invites`: those for the person's own address. `POST /v1/me/invites/{id}`
  `{as}` joins, `DELETE` declines.
- `POST /v1/me/crew/look` `{token}`: `crew`, `from`, `members`, `expires`, without using
  it. `POST /v1/me/crew/join` `{token, as}`: joins (204). Both 404 when the token was
  used, has expired or never existed. Tokens go in bodies only, so that no log has them.
- `PUT /v1/me/ratings/{kind}/{id}` `{triage, stars, note, note_shared}`: the whole rating (`kind`
  artist, film or speaker; `triage` must, maybe or skip; `stars` 1-5; `note`; one of the
  three at least, and without a triage it counts nowhere as rated; `note_shared` lets the crew read the note). Answers the rating, with `crew` as
  below, or null. `DELETE` clears it (204).
- `GET /v1/me/crew/ratings/{kind}/{id}`: `crew`, how the crew sees one item, or null:
  `ratings` per member (`name`, `you`, `rated`, `triage`, `stars`, `note`), `group`,
  `for_you`, `result`, `average`, `stars`, `decision`. **Until the person has rated the
  item themselves they get only who has rated it**: the rest is null, whatever the route,
  also that it is settled.
- `GET /v1/me/together?year=&mode=`: `items` somebody in the crew rated, each as in
  `/v1/items` with those fields. `group`: `agreed` (all the same, or settled), `close`
  (one step apart), `split` (a must and a skip), `waiting` (somebody hasn't rated it), in
  that order, then by `average` (must 2, maybe 1, skip 0; from two ratings on), stars and
  name; what waits for the person by name only. `result` is the decision, else what all
  gave. 409 without a crew.
- `POST /v1/me/together/waiting` `{year, mode}`: a list of what waits for the person; 201
  `{id}`, 400 when nothing does. The person has one per year and mode: asking again
  brings it up to date and back to its first item.
- `PUT /v1/me/crew/decisions/{kind}/{id}` `{triage, note}`: settles an item (204); nobody's
  rating changes. 409 unless everyone rated it, and not alike. `changed` in a decision: a
  triage is not what it was then. `DELETE` takes it back.
- `GET /v1/me/crew/session`: `session`, what the crew listens to together now, or null:
  `leader`, `you` (whether the person leads), `year`, `mode`, `item`, and how many of the
  `members` have `rated` it, never what. `tv` (`id`, `name`) when it plays on one, else null;
  then `previous` and `next` say whether there is one to go to. Over when it has not moved for
  two hours, or when the leader leaves the crew.
- `PUT /v1/me/crew/session` `{year, mode, item_id, queue, take}`: moves the session the person
  leads (204); with `take`, starts one or takes over, on the same TV. `queue`: the ids of what
  they go through, in no answer; left out, it stays. 409 for who doesn't lead. `DELETE` ends it.
  `PUT …/session/tv` `{tv_id}` puts it on a TV, null: back on the leader's phone.
- `POST /v1/me/crew/session/move` `{to, from}`: while it plays on a TV, anybody in the crew goes
  to the `previous` or `next` one from the item they see. Answers `session`; 409 when it has
  gone on already.
- `GET /v1/me/showcases?year=&of=me|crew`: `showcases`, the parties with at least two acts on
  their `lineup`, by night, best first. `standing`: `score` (the mean of the best three acts:
  must 2, maybe 1, skip 0; null with fewer than two that count), `musts`, `counted` of
  `acts`. `of=crew` counts what everyone rated, or a decision; acts the person has not rated
  never count, whatever the others gave (`left_out`). 409 without a crew.
- `GET /v1/me/showcases/{id}`: one, its `acts` with the person's ratings; `item` is null for an
  act that is not in SXSW's lineup.
- `POST /v1/me/showcases/{id}/list` `{what}`: a list of its acts not rated yet (`rest`), or of
  the maybes and skips on a bill with a must (`again`); 201 `{id}`, 400 when there are none.
- `GET /v1/me/tvs`: `tvs` the person can play on: `id`, `name`, `mine` (else a crew member
  paired it). `POST` `{code, name}` pairs one with the code its YouTube app shows (Settings,
  Link with TV code): 201 `{id}`, 400 for a code YouTube doesn't know. `DELETE
  /v1/me/tvs/{id}` forgets it; only who paired it.
- `POST /v1/me/tvs/{id}/play` `{artist_id, video_id}`: plays one of the act's stored videos,
  without `video_id` the card's first. Answers `now` once the TV reports it (up to 15 s); 409
  `tv_silent` when it doesn't: YouTube has to be open on the TV, the server can't start it.
  `POST …/pause` and `…/resume`: 204. `GET /v1/me/tvs/{id}`: `now`, what the TV last reported
  (`state` playing, paused, ad, loading or ended, `video_id`, `at`), or null.
  YouTube's service for this is not a documented API; what knows it is in `internal/lounge`.
- `GET /v1/me/ratings?year=&kind=`: `ratings` with each item's `name` and `year`.

Routes name their columns: no notes, sources or source keys. Responses are
`Cache-Control: private, max-age=60`, and `no-store` where they hold a person's ratings
or lists.

## Sound routes (the sxsw-sound worker)
Design: docver set `sxsw-artist-insights`, `changes/sound-analysis.md`. The worker
(C++, `sound/`) does the audio; the server says what is due, stores results and
recomputes the sound neighbours. The routes are served two ways:
- under `API_PREFIX` with a token (`aud` = `API_AUDIENCE`) from a member of a
  `WRITE_GROUPS` group (todo too: it's the worker's), for running the worker off the
  server. Cloudflare cuts proxied requests at 100 s, so keep `wait`'s timeout under that;
- on a Unix socket when `SOUND_SOCKET` is set (e.g. `/run/sxsw/sound.sock`): only
  `/v1/sound/*`, no token. The file is mode 0660 (group: `SOUND_SOCKET_GROUP`, else the
  process's); with `SOUND_SOCKET_UIDS` the peer's uid (SO_PEERCRED) must be one of them,
  else 403. A stale socket file is replaced at start and removed at shutdown.

Routes:
- `GET /v1/sound/todo?year=&limit=`: `{year, artists: [{id, name, country, deezer_id,
  top_tracks_source, top_tracks, reason, analysed, status}], due, without_source,
  model_sets, rule}`. `year` defaults to the latest. `deezer_id` is set when the Deezer
  identity is a `match` or was settled by a person; `top_tracks` are Deezer's, else
  Last.fm's (for the iTunes fallback). Due (`reason`): `never` analysed; `stale` (more
  than 90 days ago); `retry` (`too_few_clips` or `no_identity`, more than 30 days ago);
  `identity_found` (`no_identity`, and a Deezer identity has appeared); `tracks_changed`
  (`ok`, the top tracks were taken on a later day than the analysis, and one of the
  first five, intro/interlude/skit/remix/live/acoustic/stripped left out, names no
  analysed track: enrichment rewrites top tracks weekly, so the date alone would make
  everyone due every week). Artists with neither a Deezer identity nor top tracks are
  only counted (`without_source`). Fetch the list once per run: an artist whose top
  track has no preview stays due.
- `POST /v1/sound/{artist_id}`: one artist's result, `artist_sound`'s columns plus
  `tracks` (`artist_sound_tracks`): `model_set`, `status` (`ok` with `clips` >= 2 and
  an `embedding`, `too_few_clips` with `clips` <= 1, `no_identity` with none),
  `clips` = the number of `tracks`, `embedding` 1280 floats, probabilities and scores
  0-1, `moods`/`instruments` `[{name, score}]`, `styles` `[{genre, style, score}]`.
  Unknown fields are refused (400). The answer carries the artist's style vote (`genre`). The row is replaced, the artist's tracks replaced,
  and the year's sound neighbours recomputed in the same transaction: each `ok` artist
  with this `model_set` gets its ten nearest by cosine in `artist_similar` (`source =
  sound`, `rank` 1-10, weight the cosine clamped to 0-1); `too_few_clips` and
  `no_identity` artists get none and are nobody's. If the year has `ok` rows from
  another `model_set`: 409 `model_set_conflict` with `model_sets`, unless the body has
  `"replace_model_set": true`, which deletes those artists' rows (they become due).
- `POST /v1/sound/runs`: `{year, analysed, errors, notes}` → a `refresh_log` row,
  category `sound` (`added` = analysed, `changed` = errors).
- `GET /v1/sound/wait?timeout=<seconds>` (default 60, at most 300): long poll;
  `{"run": true, "year": N}` once a run is requested (`start_enrichment what=sound`
  or `SOUND_EVERY`), else `{"run": false}`. The request is a flag in memory, handed to
  one waiter; a restart forgets it. The worker loops on it, so the server needs no
  systemctl rights.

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
Role `sxsw` owns database `sxsw`. Role `sxsw_read` is a login of its own for the `query`
tool: the migrations let it read the tracker's tables, and nothing of a person's (lists,
ratings, crews, TVs). It must not be a member of `sxsw`. Both are created by whoever runs
PostgreSQL. The tool runs SQL that anybody in the group may write, so a role switched to
inside the server's own connection would not do: a SELECT can switch back.

## Tests
`go test ./...` with `initdb` and `postgres` (PostgreSQL 15+) in `PATH`: each test
starts a throwaway cluster on a Unix socket. The data in tests is made up.
