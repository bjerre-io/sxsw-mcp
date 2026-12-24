-- +goose Up
-- Places on pages about an act are compared as places ("Eau Claire, Wisconsin" is "Eau
-- Claire, WI"). Design: docver set sxsw-artist-insights, changes/research-place-matching.md.

CREATE TABLE place_regions (
  country text NOT NULL,
  code    text NOT NULL,
  name    text NOT NULL,
  PRIMARY KEY (country, code)
);
COMMENT ON TABLE place_regions IS 'States, provinces and nations as they are abbreviated. The country as in artists.country.';

CREATE TABLE place_aliases (
  hometown text NOT NULL,
  alias    text NOT NULL,
  PRIMARY KEY (hometown, alias)
);
COMMENT ON TABLE place_aliases IS
  'Other names a page may use for a hometown (as in artists.hometown). Without a region the alias alone is enough ("Brooklyn"); with one it is compared like a hometown; "*, KS" is anywhere in Kansas. Hand-kept.';

ALTER TABLE artist_docs ADD COLUMN reasons text[] NOT NULL DEFAULT '{}';
COMMENT ON COLUMN artist_docs.reasons IS 'What the match rests on, worked out by the server: the anchors that counted, or a place that contradicts.';

INSERT INTO place_regions (country, code, name) VALUES
  ('USA', 'AL', 'Alabama'), ('USA', 'AK', 'Alaska'), ('USA', 'AZ', 'Arizona'), ('USA', 'AR', 'Arkansas'),
  ('USA', 'CA', 'California'), ('USA', 'CO', 'Colorado'), ('USA', 'CT', 'Connecticut'), ('USA', 'DE', 'Delaware'),
  ('USA', 'FL', 'Florida'), ('USA', 'GA', 'Georgia'), ('USA', 'HI', 'Hawaii'), ('USA', 'ID', 'Idaho'),
  ('USA', 'IL', 'Illinois'), ('USA', 'IN', 'Indiana'), ('USA', 'IA', 'Iowa'), ('USA', 'KS', 'Kansas'),
  ('USA', 'KY', 'Kentucky'), ('USA', 'LA', 'Louisiana'), ('USA', 'ME', 'Maine'), ('USA', 'MD', 'Maryland'),
  ('USA', 'MA', 'Massachusetts'), ('USA', 'MI', 'Michigan'), ('USA', 'MN', 'Minnesota'), ('USA', 'MS', 'Mississippi'),
  ('USA', 'MO', 'Missouri'), ('USA', 'MT', 'Montana'), ('USA', 'NE', 'Nebraska'), ('USA', 'NV', 'Nevada'),
  ('USA', 'NH', 'New Hampshire'), ('USA', 'NJ', 'New Jersey'), ('USA', 'NM', 'New Mexico'), ('USA', 'NY', 'New York'),
  ('USA', 'NC', 'North Carolina'), ('USA', 'ND', 'North Dakota'), ('USA', 'OH', 'Ohio'), ('USA', 'OK', 'Oklahoma'),
  ('USA', 'OR', 'Oregon'), ('USA', 'PA', 'Pennsylvania'), ('USA', 'RI', 'Rhode Island'), ('USA', 'SC', 'South Carolina'),
  ('USA', 'SD', 'South Dakota'), ('USA', 'TN', 'Tennessee'), ('USA', 'TX', 'Texas'), ('USA', 'UT', 'Utah'),
  ('USA', 'VT', 'Vermont'), ('USA', 'VA', 'Virginia'), ('USA', 'WA', 'Washington'), ('USA', 'WV', 'West Virginia'),
  ('USA', 'WI', 'Wisconsin'), ('USA', 'WY', 'Wyoming'), ('USA', 'DC', 'District of Columbia'), ('USA', 'PR', 'Puerto Rico'),
  ('Canada', 'AB', 'Alberta'), ('Canada', 'BC', 'British Columbia'), ('Canada', 'MB', 'Manitoba'), ('Canada', 'NB', 'New Brunswick'),
  ('Canada', 'NL', 'Newfoundland and Labrador'), ('Canada', 'NS', 'Nova Scotia'), ('Canada', 'NT', 'Northwest Territories'), ('Canada', 'NU', 'Nunavut'),
  ('Canada', 'ON', 'Ontario'), ('Canada', 'PE', 'Prince Edward Island'), ('Canada', 'QC', 'Quebec'), ('Canada', 'SK', 'Saskatchewan'),
  ('Canada', 'YT', 'Yukon'), ('Australia', 'ACT', 'Australian Capital Territory'), ('Australia', 'NSW', 'New South Wales'), ('Australia', 'NT', 'Northern Territory'),
  ('Australia', 'QLD', 'Queensland'), ('Australia', 'SA', 'South Australia'), ('Australia', 'TAS', 'Tasmania'), ('Australia', 'VIC', 'Victoria'),
  ('Australia', 'WA', 'Western Australia'), ('UK', 'ENG', 'England'), ('UK', 'SCT', 'Scotland'), ('UK', 'WLS', 'Wales'),
  ('UK', 'NIR', 'Northern Ireland');

INSERT INTO place_aliases (hometown, alias) VALUES
  ('New York, NY', 'New York'), ('New York, NY', 'New York City'), ('New York, NY', 'NYC'), ('New York, NY', 'Brooklyn'),
  ('New York, NY', 'Queens'), ('New York, NY', 'Manhattan'), ('New York, NY', 'The Bronx'), ('New York, NY', 'Staten Island'),
  ('Brooklyn, NY', 'New York'), ('Brooklyn, NY', 'New York City'), ('Brooklyn, NY', 'NYC'), ('Queens, NY', 'New York'),
  ('Queens, NY', 'New York City'), ('Queens, NY', 'NYC'), ('Los Angeles, CA', 'LA'), ('Los Angeles, CA', 'L.A.'),
  ('Bay Area, CA', 'San Francisco'), ('Bay Area, CA', 'Oakland'), ('Bay Area, CA', 'San Jose, CA'), ('Bay Area, CA', 'San Francisco Bay Area'),
  ('San Francisco, CA', 'Bay Area'), ('San Francisco, CA', 'San Francisco Bay Area'), ('New Orleans, LA', 'NOLA'), ('Vancouver, MB', 'Vancouver, BC'),
  ('Kansas, KS', 'Kansas'), ('Kansas, KS', '*, KS'), ('Newcastle upon Tyne, England', 'Newcastle, England'), ('Stoke-on-Trent, England', 'Stoke, England'),
  ('Mexico City, Mexico', 'CDMX'), ('Mexico City, Mexico', 'Ciudad de México'), ('Ciudad Satélite, Mexico', 'Naucalpan, Mexico'), ('Ciudad Satélite, Mexico', 'Satélite, Mexico'),
  ('Eltham, Australia', 'Melbourne, VIC'), ('Milan, Italy', 'Milano'), ('Rome, Italy', 'Roma, Italy'), ('Lisbon, Portugal', 'Lisboa');

-- +goose Down
ALTER TABLE artist_docs DROP COLUMN reasons;
DROP TABLE place_aliases, place_regions;
