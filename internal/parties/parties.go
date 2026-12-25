// Package parties has the pieces of SQL that the party plan is made of, in the JSON API and
// in the list_parties tool: when a party is on, and which others are on then.
package parties

// Day is a CTE, day: the parties of year $1, of one date with $2 (null: all), with when they
// begin and end (s, e). One without an end time counts as 3 hours, and an end time before
// the start time is past midnight.
const Day = `day AS (
	SELECT p.*,
	       p.event_date + p.start_time AS s,
	       CASE WHEN p.end_time IS NULL THEN p.event_date + p.start_time + interval '3 hours'
	            WHEN p.end_time <= p.start_time THEN (p.event_date + 1) + p.end_time
	            ELSE p.event_date + p.end_time END AS e
	FROM parties p
	WHERE p.year = $1 AND ($2::date IS NULL OR p.event_date = $2))`

// Overlapping is the FROM and WHERE of the parties o that are on while p is: of the same
// day, not cancelled, whatever else the list is filtered by.
const Overlapping = `
	FROM day o
	WHERE o.id <> p.id AND o.event_date = p.event_date AND o.status <> 'cancelled'
	  AND o.s < p.e AND p.s < o.e`

const (
	Free    = `lower(free) LIKE 'yes%'`
	NoBadge = `lower(badge_required) LIKE 'no%'`
	Order   = `event_date NULLS LAST, start_time NULLS LAST, name`
)
