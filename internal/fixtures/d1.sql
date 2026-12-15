-- The D1 schema as of 2026-12-13, with made-up rows (no real data in this repo).
CREATE TABLE ai_resources (id INTEGER PRIMARY KEY, year INTEGER NOT NULL, name TEXT NOT NULL, kind TEXT, url TEXT, endpoint TEXT, auth TEXT, official INTEGER DEFAULT 0, status TEXT, use_for TEXT, caveats TEXT, checked_at TEXT DEFAULT (date('now')), updated_at TEXT DEFAULT (datetime('now')), UNIQUE(year, name));
CREATE TABLE artists (id INTEGER PRIMARY KEY, year INTEGER NOT NULL, name TEXT NOT NULL, hometown TEXT, country TEXT, genre TEXT, austin_local INTEGER DEFAULT 0, wave INTEGER, announced TEXT, class_of_year INTEGER DEFAULT 0, showcase_date TEXT, showcase_venue TEXT, latest_release TEXT, latest_release_date TEXT, upcoming_release TEXT, upcoming_release_date TEXT, source TEXT, source_2 TEXT, notes TEXT, updated_at TEXT DEFAULT (datetime('now')), genre_source TEXT, UNIQUE(year, name));
CREATE TABLE films (id INTEGER PRIMARY KEY, year INTEGER NOT NULL, title TEXT NOT NULL, directors TEXT, festival_section TEXT, premiere_status TEXT, announced TEXT, theater_release_date TEXT, netflix TEXT, hulu_disney_plus TEXT, prime_video TEXT, max TEXT, peacock TEXT, apple_tv_plus TEXT, other_vod TEXT, source TEXT, notes TEXT, updated_at TEXT DEFAULT (datetime('now')), UNIQUE(year, title));
CREATE TABLE parties (id INTEGER PRIMARY KEY, year INTEGER NOT NULL, name TEXT NOT NULL, kind TEXT, official INTEGER DEFAULT 0, event_date TEXT, start_time TEXT, end_time TEXT, venue TEXT, address TEXT, host TEXT, badge_required TEXT, free TEXT, rsvp_required TEXT, rsvp_platform TEXT, url TEXT, source TEXT NOT NULL, source_key TEXT NOT NULL, status TEXT DEFAULT 'announced', first_seen TEXT DEFAULT (date('now')), notes TEXT, updated_at TEXT DEFAULT (datetime('now')), UNIQUE(year, source_key));
CREATE TABLE prompts (id INTEGER PRIMARY KEY, year INTEGER NOT NULL, name TEXT NOT NULL, target TEXT, purpose TEXT, prompt TEXT NOT NULL, updated_at TEXT DEFAULT (datetime('now')), UNIQUE(year, name));
CREATE TABLE refresh_log (id INTEGER PRIMARY KEY, run_at TEXT DEFAULT (datetime('now')), category TEXT, added INTEGER, changed INTEGER, notes TEXT);
CREATE TABLE speakers (id INTEGER PRIMARY KEY, year INTEGER NOT NULL, name TEXT NOT NULL, role TEXT, session_type TEXT, event TEXT, session_title TEXT, session_date TEXT, session_venue TEXT, announced TEXT, latest_work TEXT, upcoming_work TEXT, upcoming_work_date TEXT, source TEXT, notes TEXT, updated_at TEXT DEFAULT (datetime('now')), UNIQUE(year, name, session_title));
CREATE TABLE venues (id INTEGER PRIMARY KEY, year INTEGER NOT NULL, name TEXT NOT NULL, address TEXT, area TEXT, roles TEXT, on_map INTEGER DEFAULT 0, source TEXT, notes TEXT, updated_at TEXT DEFAULT (datetime('now')), UNIQUE(year, name));

INSERT INTO artists (year, name, hometown, country, genre, austin_local, wave, announced, class_of_year, notes, updated_at) VALUES
 (2027, 'The Velvet Comets', 'Austin, TX', 'US', 'Indie Rock', 1, 1, '2026-11-17', 0, 'loud guitars', '2026-12-12 03:39:27'),
 (2027, 'Marigold Static', 'Leeds', 'UK', 'Shoegaze', 0, 1, '2026-11-17', 1, NULL, '2026-12-12 03:39:27'),
 (2027, 'DJ Paper Lantern', 'Osaka', 'JP', 'Electronic', 0, 2, '2026-11-17', 0, NULL, '2026-12-12 03:39:27');
INSERT INTO speakers (year, name, role, event, session_title, announced, updated_at) VALUES
 (2027, 'Ada Lumen', 'CEO, Example Robotics', 'Conference', 'Robots in the Kitchen', '2026-09-15', '2026-12-12 03:39:27'),
 (2027, 'Ada Lumen', 'CEO, Example Robotics', 'Conference', NULL, '2026-09-15', '2026-12-12 03:39:27');
INSERT INTO parties (year, name, kind, event_date, start_time, end_time, venue, host, badge_required, free, rsvp_required, source, source_key, first_seen, updated_at) VALUES
 (2027, 'Comet Day Party', 'side event', '2027-03-14', '14:00', '18:00', 'The Example Bar', 'Comet Records', 'no', 'yes', 'yes', 'listing', 'comet-day', '2026-12-12', '2026-12-12 03:39:27'),
 (2027, 'Static Night', 'unofficial showcase', '2027-03-14', '17:00', '22:00', 'Hall B', 'Static Club', 'unknown', NULL, NULL, 'listing', 'static-night', '2026-12-12', '2026-12-12 03:39:27'),
 (2027, 'Late Lanterns', 'independent show', '2027-03-15', '18:00', NULL, 'Rooftop', NULL, 'no (not stated)', 'yes', 'yes (host approval)', 'listing', 'late-lanterns', '2026-12-12', '2026-12-12 03:39:27');
INSERT INTO venues (year, name, area, on_map, updated_at) VALUES (2027, 'Hall B', 'Downtown', 1, '2026-12-12 03:39:27');
INSERT INTO prompts (year, name, target, purpose, prompt, updated_at) VALUES (2027, 'lineup-scrape', 'routine', 'Find newly announced artists', 'Check the lineup page and upsert new artists.', '2026-12-12 03:39:27');
INSERT INTO ai_resources (year, name, kind, official, checked_at, updated_at) VALUES (2027, 'Example Schedule API', 'api', 1, '2026-12-12', '2026-12-12 03:39:27');
INSERT INTO refresh_log (run_at, category, added, changed, notes) VALUES ('2026-12-12 03:39:27', 'artists', 3, 0, 'first run'), ('2026-12-12 04:22:25', 'parties', 3, 0, NULL);
