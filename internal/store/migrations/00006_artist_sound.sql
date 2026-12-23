-- +goose Up
-- Sound analysis per artist (pace, loudness, mood, Discogs styles, a sound embedding)
-- from 30-second preview clips that are never stored, and the Discogs style per artist.
-- Design: docver set sxsw-artist-insights, changes/sound-analysis.md.

-- One row per analysed artist, written by the sxsw-sound worker through the API.
CREATE TABLE artist_sound (
  artist_id       bigint PRIMARY KEY REFERENCES artists (id) ON DELETE CASCADE,
  analysed        timestamptz NOT NULL DEFAULT now(),
  model_set       text NOT NULL CHECK (model_set <> ''),
  clips           integer NOT NULL DEFAULT 0 CHECK (clips >= 0),
  status          text NOT NULL CHECK (status IN ('ok', 'too_few_clips', 'no_identity')),
  tempo_feel      text CHECK (tempo_feel IN ('slow', 'mid', 'fast', 'mixed')),
  tempo_min       real CHECK (tempo_min > 0),
  tempo_max       real CHECK (tempo_max > 0),
  lufs            real,
  lra             real CHECK (lra >= 0),
  danceability    real CHECK (danceability BETWEEN 0 AND 1),
  voice           real CHECK (voice BETWEEN 0 AND 1),
  approachability real CHECK (approachability BETWEEN 0 AND 1),
  engagement      real CHECK (engagement BETWEEN 0 AND 1),
  moods           jsonb CHECK (jsonb_typeof(moods) = 'array'),
  instruments     jsonb CHECK (jsonb_typeof(instruments) = 'array'),
  styles          jsonb CHECK (jsonb_typeof(styles) = 'array'),
  styles_unsure   boolean NOT NULL DEFAULT false,
  embedding       real[] CHECK (embedding IS NULL OR (array_ndims(embedding) = 1 AND array_length(embedding, 1) = 1280)),
  spread          real CHECK (spread >= 0),
  CHECK (tempo_min IS NULL OR tempo_max IS NULL OR tempo_min <= tempo_max),
  CHECK (status = 'ok' AND clips >= 2 OR status = 'too_few_clips' AND clips <= 1 OR status = 'no_identity' AND clips = 0)
);
COMMENT ON TABLE artist_sound IS
  'What an artist sounds like, from up to five 30-second preview clips (never stored). Results from different model_set values are never compared.';
COMMENT ON COLUMN artist_sound.model_set IS 'The models and versions, e.g. "effnet-bsdynamic-1 / heads-1 / essentia 2.1b6".';
COMMENT ON COLUMN artist_sound.clips IS 'Clips analysed (the rows in artist_sound_tracks).';
COMMENT ON COLUMN artist_sound.status IS
  'ok (two or more clips), too_few_clips (one clip: shown on the card, never used for neighbours or the style vote; or none), no_identity (no matched Deezer artist and no iTunes result whose artist and track both match: not analysed).';
COMMENT ON COLUMN artist_sound.tempo_feel IS
  'By the share of tracks: slow (< 95 BPM), mid, fast (> 135 BPM), or mixed. One BPM per artist is noise; per track in artist_sound_tracks.';
COMMENT ON COLUMN artist_sound.tempo_min IS 'Slowest track''s BPM.';
COMMENT ON COLUMN artist_sound.tempo_max IS 'Fastest track''s BPM.';
COMMENT ON COLUMN artist_sound.lufs IS 'Mean integrated loudness (EBU R128, LUFS).';
COMMENT ON COLUMN artist_sound.lra IS 'Mean loudness range (LU).';
COMMENT ON COLUMN artist_sound.danceability IS 'Mean probability, 0-1.';
COMMENT ON COLUMN artist_sound.voice IS 'Mean probability that it is sung (voice vs instrumental), 0-1.';
COMMENT ON COLUMN artist_sound.approachability IS 'Mean probability, 0-1 (mainstream vs niche).';
COMMENT ON COLUMN artist_sound.engagement IS 'Mean probability, 0-1 (active vs background listening).';
COMMENT ON COLUMN artist_sound.moods IS 'Top 5 MTG-Jamendo moods and themes: [{"name": "dark", "score": 0.21}, ...], best first.';
COMMENT ON COLUMN artist_sound.instruments IS 'Top 5 MTG-Jamendo instruments: [{"name": "guitar", "score": 0.4}, ...], best first.';
COMMENT ON COLUMN artist_sound.styles IS
  'Top 5 Discogs styles the audio sounds like: [{"genre": "Rock", "style": "Post-Punk", "score": 0.31}, ...], best first (the model''s class "Rock---Post-Punk").';
COMMENT ON COLUMN artist_sound.styles_unsure IS 'The top style scored below 0.12: the model is unsure, and the styles do not vote.';
COMMENT ON COLUMN artist_sound.embedding IS
  'Sound embedding: 1280 floats, effnet embeddings averaged over patches, then over clips. Cosine similarity gives the sound neighbours (artist_similar source sound).';
COMMENT ON COLUMN artist_sound.spread IS 'Mean cosine distance of the clips from the artist''s mean: low is consistent, high is varied.';

-- The tracks analysed, so a refresh knows whether anything changed. Not the audio.
CREATE TABLE artist_sound_tracks (
  artist_id bigint NOT NULL REFERENCES artists (id) ON DELETE CASCADE,
  source    text NOT NULL CHECK (source IN ('deezer', 'itunes')),
  track_id  text NOT NULL CHECK (track_id <> ''),
  title     text NOT NULL CHECK (title <> ''),
  bpm       real CHECK (bpm > 0),
  bpm_conf  real CHECK (bpm_conf >= 0),
  key       text,
  mode      text CHECK (mode IN ('major', 'minor')),
  lufs      real,
  top_style text,
  taken     date NOT NULL DEFAULT current_date,
  PRIMARY KEY (artist_id, source, track_id)
);
COMMENT ON TABLE artist_sound_tracks IS
  'The preview clips an artist''s sound was computed from, with per-track values. Key and BPM are kept per track only.';
COMMENT ON COLUMN artist_sound_tracks.track_id IS 'Deezer track id or iTunes trackId.';
COMMENT ON COLUMN artist_sound_tracks.bpm IS 'Tempo (RhythmExtractor2013); may be half or double time.';
COMMENT ON COLUMN artist_sound_tracks.key IS 'Key (KeyExtractor, EDMA profile), e.g. A, Bb, F#.';
COMMENT ON COLUMN artist_sound_tracks.top_style IS 'The track''s top Discogs style as "Genre---Style", e.g. "Rock---Post-Punk".';
COMMENT ON COLUMN artist_sound_tracks.taken IS 'When the clip was analysed.';

-- Discogs genres as in the effnet model's 400 classes (the part before "---").
-- +goose StatementBegin
CREATE FUNCTION discogs_genre_ok(g text) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
  SELECT g IN ('Blues', 'Brass & Military', 'Children''s', 'Classical', 'Electronic',
               'Folk, World, & Country', 'Funk / Soul', 'Hip Hop', 'Jazz', 'Latin',
               'Non-Music', 'Pop', 'Reggae', 'Rock', 'Stage & Screen')
$$;
-- +goose StatementEnd

-- The Discogs style per artist: one row per artist, the chosen genre/style with every
-- candidate of the vote. A person settles it with source = person; vote runs then
-- refresh only candidates and disputed, never genre, style, source or confidence.
CREATE TABLE artist_genre (
  artist_id  bigint PRIMARY KEY REFERENCES artists (id) ON DELETE CASCADE,
  genre      text NOT NULL CHECK (discogs_genre_ok(genre)),
  style      text CHECK (style <> ''),
  source     text NOT NULL CHECK (source IN ('vote', 'person')),
  confidence real CHECK (confidence BETWEEN 0 AND 1),
  disputed   boolean NOT NULL DEFAULT false,
  candidates jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(candidates) = 'array'),
  note       text,
  taken      date NOT NULL DEFAULT current_date
);
COMMENT ON TABLE artist_genre IS
  'The Discogs genre and style chosen for an artist, from a weighted vote of tags, sound and the SXSW genre text, or settled by a person.';
COMMENT ON COLUMN artist_genre.style IS 'Discogs style, e.g. Post-Punk; NULL when only the genre is known.';
COMMENT ON COLUMN artist_genre.source IS
  'vote (computed) or person (set_artist_genre). Rows with source = person keep their genre and style: a vote run refreshes only candidates and disputed.';
COMMENT ON COLUMN artist_genre.confidence IS 'The winner''s share of the vote, 0-1; NULL when a person chose.';
COMMENT ON COLUMN artist_genre.disputed IS 'Tags and sound point to different Discogs genres; shown as such.';
COMMENT ON COLUMN artist_genre.candidates IS
  'Every candidate of the last vote, best first: [{"genre": "Rock", "style": "Post-Punk", "score": 0.52, "from": {"tags": 0.4, "sound": 0.12}}, ...].';
COMMENT ON COLUMN artist_genre.taken IS 'When the row was last written.';
CREATE INDEX artist_genre_style ON artist_genre (genre, style);

-- Hand-kept map from free-text tags (Last.fm, MusicBrainz) and SXSW genre texts to
-- Discogs genre and style. One row per tag, lower case.
CREATE TABLE tag_style_map (
  tag   text PRIMARY KEY CHECK (tag <> '' AND tag = lower(btrim(tag))),
  genre text CHECK (discogs_genre_ok(genre)),
  style text CHECK (style <> ''),
  note  text,
  CHECK (genre IS NOT NULL OR style IS NULL)
);
COMMENT ON TABLE tag_style_map IS
  'Tag or SXSW genre text (lower case) to Discogs genre and style, for the style vote. Hand-kept: seeded with Claude, checked by a person.';
COMMENT ON COLUMN tag_style_map.genre IS 'Discogs genre; NULL: the tag says nothing about style (e.g. seen live, british) and is ignored.';
COMMENT ON COLUMN tag_style_map.style IS 'Discogs style; NULL: the tag only gives the genre.';

-- Sound neighbours: each artist's ten nearest lineup acts by cosine of the embedding,
-- kept next to the listener-based edges and never merged with them.
ALTER TABLE artist_similar DROP CONSTRAINT artist_similar_source_check;
ALTER TABLE artist_similar ADD CONSTRAINT artist_similar_source_check
  CHECK (source IN ('lastfm', 'deezer', 'review', 'sound'));
ALTER TABLE artist_similar ADD COLUMN rank integer CHECK (rank >= 1);
ALTER TABLE artist_similar ADD CONSTRAINT artist_similar_sound_rank CHECK (source <> 'sound' OR rank IS NOT NULL);
COMMENT ON TABLE artist_similar IS
  'Similar-artist edges per source. The latest set per source. lastfm, deezer, review are listener-based (Last.fm match 0-1); sound is sound-based (cosine of artist_sound.embedding). Never merged.';
COMMENT ON COLUMN artist_similar.rank IS 'Order of the edge in its source, 1 nearest. Always set for sound (the ten nearest).';

-- +goose Down
DELETE FROM artist_similar WHERE source = 'sound';
ALTER TABLE artist_similar DROP CONSTRAINT artist_similar_sound_rank;
ALTER TABLE artist_similar DROP COLUMN rank;
ALTER TABLE artist_similar DROP CONSTRAINT artist_similar_source_check;
ALTER TABLE artist_similar ADD CONSTRAINT artist_similar_source_check
  CHECK (source IN ('lastfm', 'deezer', 'review'));
COMMENT ON TABLE artist_similar IS
  'Similar-artist edges per source (Last.fm match 0-1). The latest set per source. Listener-based, not sound-based.';
DROP TABLE tag_style_map, artist_genre, artist_sound_tracks, artist_sound;
DROP FUNCTION discogs_genre_ok(text);
