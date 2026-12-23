# Seed data

- `tag_style_map.csv`: free-text tags (Last.fm, MusicBrainz) and SXSW genre-text parts
  (split on "/" and ",", lower case) mapped to a Discogs genre and style, for the style
  vote. Empty genre: the tag is ignored. Empty style: genre-level mapping. Seeded from the
  2027 lineup with Claude, checked by a person. Migration
  `../migrations/00007_tag_style_map_seed.sql` is generated from it: edit the CSV, then
  `UPDATE_SEED=1 go test ./internal/store -run TestTagStyleMapSeed`. The migration never
  overwrites rows already in the database.
- `discogs_styles.txt`: the sound model's 400 classes ("Genre---Style"). A mapped style
  must be one of them, so tag votes and sound votes use the same names.
