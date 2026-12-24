package mine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// TestLook: the group, average and result for every pair of triages and for three
// members, and what somebody who has not rated gets to see.
func TestLook(t *testing.T) {
	names := []person{{"a", "Ann"}, {"b", "Ben"}, {"c", "Cy"}}
	for _, c := range []struct {
		triages string // of Ann, Ben (and Cy), "-" for none; Ann asks
		settled string // "must:must,skip" is must, on Ann's must and Ben's skip
		want    string // group, average, result, changed
	}{
		{"must must", "", "agreed 2 must"},
		{"maybe maybe", "", "agreed 1 maybe"},
		{"skip skip", "", "agreed 0 skip"},
		{"must maybe", "", "close 1.5 -"},
		{"maybe must", "", "close 1.5 -"},
		{"maybe skip", "", "close 0.5 -"},
		{"skip maybe", "", "close 0.5 -"},
		{"must skip", "", "split 1 -"},
		{"skip must", "", "split 1 -"},
		{"must -", "", "waiting - -"},
		{"- must", "", "waiting - -"},
		{"- -", "", "waiting - -"},
		{"must", "", "waiting - -"}, // a crew of one agrees with nobody
		{"must must must", "", "agreed 2 must"},
		{"must must maybe", "", "close 1.67 -"},
		{"must maybe skip", "", "split 1 -"},
		{"maybe maybe skip", "", "close 0.667 -"},
		{"must must -", "", "waiting 2 -"},
		{"must - skip", "", "waiting 1 -"},
		{"- must skip", "", "waiting - -"},
		{"must skip", "maybe:must,skip", "agreed 1 maybe"},
		{"must maybe", "maybe:must,skip", "agreed 1.5 maybe changed"},
		{"must must", "maybe:must,skip", "agreed 2 maybe changed"}, // it stays until taken back
		{"must -", "maybe:must,skip", "agreed - maybe changed"},
		{"must skip must", "maybe:must,skip", "agreed 1.33 maybe changed"}, // a new member rated
		{"must skip -", "maybe:must,skip", "agreed 1 maybe"},
		{"- skip", "maybe:must,skip", "waiting - -"}, // not even that it is settled
	} {
		by := map[string]opinion{}
		ts := strings.Split(c.triages, " ")
		for i, x := range ts {
			if x != "-" {
				by[names[i].sub] = opinion{triage: x}
			}
		}
		var d *decided
		if c.settled != "" {
			p := strings.Split(c.settled, ":")
			b := strings.Split(p[1], ",")
			d = &decided{Decision: Decision{Triage: p[0]}, basedOn: map[string]string{"a": b[0], "b": b[1]}}
		}
		l := look(names[:len(ts)], "a", by, d)
		avg, res, changed := "-", "-", ""
		if l.Average != nil {
			avg = fmt.Sprintf("%.3g", *l.Average)
		}
		if l.Result != nil {
			res = *l.Result
		}
		if l.Decision != nil && l.Decision.Changed {
			changed = " changed"
		}
		if got := l.Group + " " + avg + " " + res + changed; got != c.want {
			t.Errorf("%s, settled %q: %s, want %s", c.triages, c.settled, got, c.want)
		}
		if l.ForYou != (ts[0] == "-") || len(l.Ratings) != len(ts) {
			t.Errorf("%s: for you %v, %d ratings", c.triages, l.ForYou, len(l.Ratings))
		}
		if d != nil && d.Changed {
			t.Errorf("%s: the stored decision was changed", c.triages)
		}
	}

	// Whatever the others think, somebody who has not rated gets the same answer.
	five, note := 5, "loud"
	var first string
	for _, x := range []map[string]opinion{
		{"b": {triage: "must", stars: &five, note: &note, shared: true}, "c": {triage: "skip"}},
		{"b": {triage: "skip"}, "c": {triage: "skip"}},
	} {
		for _, d := range []*decided{nil, {Decision: Decision{Triage: "must"}}} {
			b, _ := json.Marshal(look(names, "a", x, d))
			if first == "" {
				first = string(b)
			} else if string(b) != first {
				t.Errorf("the answer tells what the others think:\n%s\n%s", first, b)
			}
		}
	}

	// Stars count from two on; a note shows to others only when it is shared.
	four := 4
	by := map[string]opinion{"a": {triage: "must", stars: &five, note: &note}, "b": {triage: "must", stars: &four, note: &note}, "c": {triage: "must", note: &note, shared: true}}
	l := look(names, "a", by, nil)
	if l.Stars == nil || *l.Stars != 4.5 || l.Ratings[0].Note == nil || l.Ratings[1].Note != nil || l.Ratings[2].Note == nil {
		b, _ := json.Marshal(l)
		t.Errorf("stars and notes: %s", b)
	}
	delete(by, "b")
	if l = look(names, "a", by, nil); l.Stars != nil {
		t.Errorf("one person's stars as an average: %v", *l.Stars)
	}
}
