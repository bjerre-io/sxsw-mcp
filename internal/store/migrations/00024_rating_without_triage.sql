-- +goose Up
-- Stars or a note may be given before must, maybe or skip, or without. Design: docver set
-- sxsw-web, changes/rating-in-reach.md. Only a triage counts as rated.
ALTER TABLE ratings ALTER COLUMN triage DROP NOT NULL,
  ADD CONSTRAINT ratings_something CHECK (num_nonnulls(triage, stars, note) > 0);
COMMENT ON TABLE ratings IS 'What a person gave an artist, film or speaker: a triage, stars, a note, or some of them. Rated is what has a triage.';

-- +goose Down
DELETE FROM ratings WHERE triage IS NULL;
ALTER TABLE ratings DROP CONSTRAINT ratings_something, ALTER COLUMN triage SET NOT NULL;
COMMENT ON TABLE ratings IS 'A person''s rating of an artist, film or speaker: a triage, optional stars and a note.';
