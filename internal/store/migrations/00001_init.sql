-- +goose Up
-- The SXSW tracker, moved from Cloudflare D1. Same tables, columns and unique keys;
-- types from SQLite's: identity ids, boolean flags, date/time/timestamptz where the data
-- is exact. Release and streaming dates stay text: announcements are often vague
-- ("2027", "spring").
CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- +goose StatementBegin
CREATE FUNCTION touch_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.updated_at := now();
  RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TABLE artists (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  year integer NOT NULL,
  name text NOT NULL,
  hometown text, country text, genre text,
  austin_local boolean NOT NULL DEFAULT false,
  wave integer,
  announced date,
  class_of_year boolean NOT NULL DEFAULT false,
  showcase_date date, showcase_venue text,
  latest_release text, latest_release_date text,
  upcoming_release text, upcoming_release_date text,
  source text, source_2 text, notes text,
  updated_at timestamptz NOT NULL DEFAULT now(),
  genre_source text,
  search tsvector GENERATED ALWAYS AS (to_tsvector('english',
    coalesce(name,'') || ' ' || coalesce(genre,'') || ' ' || coalesce(hometown,'') || ' ' ||
    coalesce(country,'') || ' ' || coalesce(notes,''))) STORED,
  UNIQUE (year, name)
);
COMMENT ON TABLE artists IS 'Showcasing music artists, one row per artist per festival year.';
COMMENT ON COLUMN artists.wave IS 'Lineup announcement wave the artist appeared in (1, 2, ...).';
COMMENT ON COLUMN artists.class_of_year IS 'Named in the festival''s "Class of <year>" feature.';
COMMENT ON COLUMN artists.latest_release_date IS 'Free text; may be vague ("2027", "spring").';
COMMENT ON COLUMN artists.upcoming_release_date IS 'Free text; may be vague ("2027", "spring").';
CREATE INDEX artists_year_lname ON artists (year, lower(name));
CREATE INDEX artists_search ON artists USING gin (search);
CREATE INDEX artists_name_trgm ON artists USING gin (name gin_trgm_ops);

CREATE TABLE speakers (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  year integer NOT NULL,
  name text NOT NULL,
  role text, session_type text, event text, session_title text,
  session_date date, session_venue text, announced date,
  latest_work text, upcoming_work text, upcoming_work_date text,
  source text, notes text,
  updated_at timestamptz NOT NULL DEFAULT now(),
  search tsvector GENERATED ALWAYS AS (to_tsvector('english',
    coalesce(name,'') || ' ' || coalesce(role,'') || ' ' || coalesce(event,'') || ' ' ||
    coalesce(session_title,'') || ' ' || coalesce(notes,''))) STORED,
  UNIQUE NULLS NOT DISTINCT (year, name, session_title)
);
COMMENT ON TABLE speakers IS 'Conference speakers, one row per speaker per session.';
COMMENT ON COLUMN speakers.upcoming_work_date IS 'Free text; may be vague.';
CREATE INDEX speakers_search ON speakers USING gin (search);
CREATE INDEX speakers_name_trgm ON speakers USING gin (name gin_trgm_ops);

CREATE TABLE parties (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  year integer NOT NULL,
  name text NOT NULL,
  kind text,
  official boolean NOT NULL DEFAULT false,
  event_date date, start_time time, end_time time,
  venue text, address text, host text,
  badge_required text, free text, rsvp_required text, rsvp_platform text,
  url text,
  source text NOT NULL, source_key text NOT NULL,
  status text NOT NULL DEFAULT 'announced',
  first_seen date NOT NULL DEFAULT current_date,
  notes text,
  updated_at timestamptz NOT NULL DEFAULT now(),
  search tsvector GENERATED ALWAYS AS (to_tsvector('english',
    coalesce(name,'') || ' ' || coalesce(kind,'') || ' ' || coalesce(venue,'') || ' ' ||
    coalesce(host,'') || ' ' || coalesce(notes,''))) STORED,
  UNIQUE (year, source_key)
);
COMMENT ON TABLE parties IS 'Parties, showcases and side events, official and unofficial.';
COMMENT ON COLUMN parties.source_key IS 'Stable key from the source listing; the upsert key with year.';
COMMENT ON COLUMN parties.badge_required IS 'Free text as the listing says it ("no", "no (not stated)", "unknown").';
COMMENT ON COLUMN parties.free IS 'Free text ("yes", empty when unknown).';
COMMENT ON COLUMN parties.rsvp_required IS 'Free text ("yes", "yes (host approval)").';
COMMENT ON COLUMN parties.status IS 'announced, cancelled, ... Rows are marked, not deleted.';
CREATE INDEX parties_year_date ON parties (year, event_date, start_time);
CREATE INDEX parties_search ON parties USING gin (search);
CREATE INDEX parties_name_trgm ON parties USING gin (name gin_trgm_ops);

CREATE TABLE films (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  year integer NOT NULL,
  title text NOT NULL,
  directors text, festival_section text, premiere_status text,
  announced date,
  theater_release_date text,
  netflix text, hulu_disney_plus text, prime_video text, max text, peacock text,
  apple_tv_plus text, other_vod text,
  source text, notes text,
  updated_at timestamptz NOT NULL DEFAULT now(),
  search tsvector GENERATED ALWAYS AS (to_tsvector('english',
    coalesce(title,'') || ' ' || coalesce(directors,'') || ' ' ||
    coalesce(festival_section,'') || ' ' || coalesce(notes,''))) STORED,
  UNIQUE (year, title)
);
COMMENT ON TABLE films IS 'Film festival titles and where they can be seen later.';
COMMENT ON COLUMN films.theater_release_date IS 'Free text; may be vague.';
COMMENT ON COLUMN films.netflix IS 'Streaming availability, free text (date, "announced", ...); same for the other service columns.';
CREATE INDEX films_search ON films USING gin (search);
CREATE INDEX films_title_trgm ON films USING gin (title gin_trgm_ops);

CREATE TABLE venues (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  year integer NOT NULL,
  name text NOT NULL,
  address text, area text, roles text,
  on_map boolean NOT NULL DEFAULT false,
  source text, notes text,
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (year, name)
);
COMMENT ON TABLE venues IS 'Venues used by the festival and parties.';

CREATE TABLE prompts (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  year integer NOT NULL,
  name text NOT NULL,
  target text, purpose text,
  prompt text NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (year, name)
);
COMMENT ON TABLE prompts IS 'Prompts for the refresh routines and planning; served as MCP prompts.';

CREATE TABLE ai_resources (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  year integer NOT NULL,
  name text NOT NULL,
  kind text, url text, endpoint text, auth text,
  official boolean NOT NULL DEFAULT false,
  status text, use_for text, caveats text,
  checked_at date DEFAULT current_date,
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (year, name)
);
COMMENT ON TABLE ai_resources IS 'APIs, feeds and tools useful for researching the festival.';

CREATE TABLE refresh_log (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  run_at timestamptz NOT NULL DEFAULT now(),
  category text, added integer, changed integer, notes text
);
COMMENT ON TABLE refresh_log IS 'One row per refresh routine run.';
CREATE INDEX refresh_log_cat_run ON refresh_log (category, run_at);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['artists','speakers','parties','films','venues','prompts','ai_resources'] LOOP
    EXECUTE format('CREATE TRIGGER %I BEFORE UPDATE ON %I FOR EACH ROW EXECUTE FUNCTION touch_updated_at()', t || '_touch', t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- sxsw_read: SELECT only, for the `query` tool (SET LOCAL ROLE). The fleet creates the
-- role and grants it to the owner; the owner can grant on its own tables.
GRANT USAGE ON SCHEMA public TO sxsw_read;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO sxsw_read;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO sxsw_read;

-- +goose Down
DROP TABLE refresh_log, ai_resources, prompts, venues, films, parties, speakers, artists;
DROP FUNCTION touch_updated_at();
