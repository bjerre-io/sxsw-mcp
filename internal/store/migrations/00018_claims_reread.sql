-- +goose Up
-- The prompt artist_research: claims are read again against the page before they are sent.
-- In the check of the first 86 summaries every mistake found came from a claim that said
-- something else than its page, which the server can't see. A reworded prompt stays as it is.
UPDATE prompts SET prompt = replace(prompt,
  'Leave out a claim that conflicts with better pages.',
  'Leave out a claim that conflicts with better pages.
   Before you send them, read each claim again next to the page: numbers and dates as printed there, never filled in or worked out; whose album, show, band or prize it is (opening a sold-out show is not selling one out, a member''s partner or other band is not this band''s member); "debut" of what (a first album for a label is not a debut album); and whether it has happened or was only announced. An opinion names who holds it. What you can''t find on the page again, leave out.'), updated_at = now()
WHERE year = 2027 AND name = 'artist_research';

-- +goose Down
UPDATE prompts SET prompt = replace(prompt,
  'Leave out a claim that conflicts with better pages.
   Before you send them, read each claim again next to the page: numbers and dates as printed there, never filled in or worked out; whose album, show, band or prize it is (opening a sold-out show is not selling one out, a member''s partner or other band is not this band''s member); "debut" of what (a first album for a label is not a debut album); and whether it has happened or was only announced. An opinion names who holds it. What you can''t find on the page again, leave out.',
  'Leave out a claim that conflicts with better pages.'), updated_at = now()
WHERE year = 2027 AND name = 'artist_research';
