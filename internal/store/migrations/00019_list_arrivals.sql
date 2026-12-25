-- +goose Up
-- Lists made from a filter take in by themselves what comes to match it. Design: docver
-- set sxsw-web, changes/filters-and-lists.md "Lists that fill themselves".

ALTER TABLE list_items ADD COLUMN arrived boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN list_items.arrived IS 'It came in by itself, at added, because it fits the list''s filter.';
COMMENT ON COLUMN lists.filter IS
  'What the list was made from: picks (genre with styles, listed, none; it takes in what fits one of them) and q; before 00019 a single genre, style, listed, none. removed: ids the person took out, which stay out. fixed: made from no filter.';

-- +goose Down
COMMENT ON COLUMN lists.filter IS
  'What the list was made from (genre, style, listed, none, q), for the "new matches" offer; removed: ids the person took out, not offered again.';
ALTER TABLE list_items DROP COLUMN arrived;
