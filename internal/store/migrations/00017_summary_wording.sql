-- +goose Up
-- The prompt artist_summary: a less sure source is named once, old facts get their year.
-- A rule that somebody has reworded since stays as it is.
UPDATE prompts SET prompt = replace(replace(prompt,
  '5. A sentence that rests only on "probable" sources names the outlet ("per Volume One").',
  '5. Name the outlet of a "probable" source once, in the first sentence that rests on it ("per Volume One"). After that the citation is enough: do not repeat "per ...".'),
  '6. When sources disagree, use the newer one; mention a change only if it matters.',
  '6. When sources disagree, use the newer one; mention a change only if it matters. What can have changed since (members, label, where they live, "new" or "upcoming") and comes only from a source dated two years ago or more: give the source''s year ("in 2018 the band was ...") and use the past tense. Without a date, don''t call it current.'), updated_at = now()
WHERE year = 2027 AND name = 'artist_summary';

-- +goose Down
UPDATE prompts SET prompt = replace(replace(prompt,
  '5. Name the outlet of a "probable" source once, in the first sentence that rests on it ("per Volume One"). After that the citation is enough: do not repeat "per ...".',
  '5. A sentence that rests only on "probable" sources names the outlet ("per Volume One").'),
  '6. When sources disagree, use the newer one; mention a change only if it matters. What can have changed since (members, label, where they live, "new" or "upcoming") and comes only from a source dated two years ago or more: give the source''s year ("in 2018 the band was ...") and use the past tense. Without a date, don''t call it current.',
  '6. When sources disagree, use the newer one; mention a change only if it matters.'), updated_at = now()
WHERE year = 2027 AND name = 'artist_summary';
