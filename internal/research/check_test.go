package research

import (
	"strings"
	"testing"
)

func p(s string) *string { return &s }

var three = []Source{
	{N: 1, ID: 11, Outlet: p("The Quietus"), Kind: "review", Match: "confirmed", Release: p("Wet Cement"), Rating: p("8/10"), Extract: Extract{
		Claims:      []Claim{{"members", "a four-piece from Leeds led by Zoë Marsh"}, {"sound", "clipped guitars over motorik drums"}, {"quote", `Marsh calls it "songs for people who miss the last bus"`}},
		Comparisons: []string{"Neu!", "St. Vincent"}}},
	{N: 2, ID: 12, Outlet: p("Volume One"), Kind: "feature", Match: "probable", Extract: Extract{Claims: []Claim{{"milestone", "played their first show at the Rash in 2018"}}}},
	{N: 3, ID: 13, URL: "https://www.tidyrecords.example/x", Kind: "label_pr", Match: "confirmed", Extract: Extract{Claims: []Claim{{"release", "Wet Cement is out on Tidy Records on 4 February 2026"}}}},
}

const good = `Mr. Tidy. are a four-piece from Leeds led by Zoë Marsh, and signed to Tidy Records [1][3]. Their sound is clipped guitars over motorik drums, which The Quietus compares to Neu! and St. Vincent. [1] ` +
	`The album Wet Cement came out on 4 February 2026 and got 8/10 from the same paper [3][1]. Marsh calls it "songs for people who miss the last bus" [1]. Per Volume One, the band played a first show at the Rash in 2018 [2].`

func TestCheck(t *testing.T) {
	const act = "Mr. Tidy."
	text, list, problems := Check(act, good, three)
	if len(problems) != 0 {
		t.Fatalf("refused a good one: %q", problems)
	}
	// Numbered as they come: 3 is cited second.
	if len(list) != 3 || list[1] != (Citation{2, 13}) || !strings.Contains(text, "Tidy Records [1][2].") || !strings.Contains(text, "St. Vincent [1]. The album") {
		t.Fatalf("%v\n%s", list, text)
	}
	for _, x := range []struct{ from, to, want string }{
		{"last bus\" [1].", "last bus\".", "does not end with a citation"},
		{"[3][1]", "[7]", "not in the list"},
		{"in 2018", "in 2017", `"2017" is not in`},
		{"led by Zoë Marsh", "led by Zoë Marsh of Fugazi", `"Fugazi"`},
		{"Per Volume One, the band", "The band", "per Volume One"},
		{"miss the last bus", "miss the first bus", "the quote"},
		{"Neu! and", "Can and", `"Can"`},
	} {
		s := strings.Replace(good, x.from, x.to, 1)
		if s == good {
			t.Fatal(x.from)
		}
		if _, _, problems := Check(act, s, three); !strings.Contains(strings.Join(problems, "; "), x.want) {
			t.Errorf("%s: %q", x.to, problems)
		}
	}
	if _, _, problems := Check(act, "They are from Leeds [1].", three[:1]); len(problems) != 0 {
		t.Errorf("thin: %q", problems)
	}
	for _, s := range []string{"", "They are from Leeds [1]. They are loud [1].", "They are from Leeds."} {
		if _, _, problems := Check(act, s, three[:1]); len(problems) == 0 {
			t.Errorf("thin: accepted %q", s)
		}
	}
}

// A probable source is named once, where it first stands alone.
func TestCheckNamesOnce(t *testing.T) {
	page := func(id int64, outlet string) Source {
		return Source{ID: id, Outlet: p(outlet), Kind: "feature", Match: "probable", Extract: Extract{Claims: []Claim{{"members", "a loud trio from Leeds who tour in a van"}}}}
	}
	two := []Source{page(1, "Volume One"), page(2, "Crack")}
	const rest = " They are a loud trio who tour in a van and play all that they have written in one long and loud set without a pause for breath"
	for _, x := range []struct {
		text string
		ok   bool
	}{
		{"Per Volume One, they are a loud trio from Leeds [1]." + rest + " [1]." + rest + " [1].", true},
		{"They are a loud trio from Leeds [1]." + rest + ", per Volume One [1]." + rest + " [1].", false}, // named too late
		{"Per Volume One, they are a loud trio from Leeds [1]." + rest + " [2]." + rest + " [1].", false}, // the other one never is
		{"Per Volume One, they are a loud trio from Leeds [1]." + rest + " [2][1]." + rest + " [1].", true},
		{"Per Volume One, they are a loud trio from Leeds [1]." + rest + ", Crack adds [2]." + rest + " [2].", true},
	} {
		_, _, problems := Check("Some Act", x.text, two)
		if x.ok != (len(problems) == 0) || !x.ok && !strings.Contains(strings.Join(problems, "; "), "say whose word it is") {
			t.Errorf("%s: %q", x.text, problems)
		}
	}
}

func TestJudge(t *testing.T) {
	a := act{name: "gash", hometown: p("Eau Claire, WI"), country: "USA", places: places(), tracks: []string{"Soft Landing"}, linked: []string{"https://gash.example/"}}
	page := func(id int64, url string, anchors ...string) doc {
		return doc{id: id, url: url, names: true, read: true, anchors: anchors, extract: Extract{Claims: []Claim{{"label", "signed to Angel Tapes"}}}}
	}
	docs := []doc{
		page(1, "https://one.example/a", "place:Eau Claire, WI"),
		page(2, "https://two.example/a", "place:Eau Claire, Wisconsin", "track:Soft Landing"),      // two anchors
		page(3, "https://three.example/a", "place:Eau Claire, USA", "place:Eau Claire, Wisconsin"), // two places are one
		page(4, "https://four.example/a", "label:Angel Tapes"),                                     // learned
		page(5, "https://five.example/a"),                                                          // the name only
		page(6, "https://gash.example/"),                                                           // its own page
		page(7, "https://seven.example/a", "place:Portland, OR"),                                   // somewhere else
		page(8, "https://eight.example/a", "place:Eau Claire, Wisconsin", "track:Soft Landing"),    // several acts
		page(9, "https://nine.example/a", "place:Eau Claire, Wisconsin", "label:Angel Tapes"),      // one known, one learned
		{id: 10, url: "https://ten.example/a", anchors: []string{"place:Eau Claire, Wisconsin"}},   // not read
	}
	docs[7].several = true
	unknown := a.judge(docs)
	want := []string{"probable", "confirmed", "probable", "probable", "rejected", "confirmed", "rejected", "rejected", "confirmed", "pending"}
	for i, d := range docs {
		if d.match != want[i] {
			t.Errorf("%s: %s, want %s", d.url, d.match, want[i])
		}
	}
	if len(unknown[7]) != 1 || len(unknown[4]) != 0 {
		t.Errorf("unknown: %v", unknown)
	}
	// Without its own page only one confirmed page has the label: not enough.
	docs = append(docs[:5:5], docs[6:]...)
	a.judge(docs)
	if docs[3].match != "rejected" || docs[7].match != "probable" {
		t.Errorf("a label from one page counts: %s %s", docs[3].match, docs[7].match)
	}
}

func TestCanonical(t *testing.T) {
	for in, want := range map[string]string{
		"http://Example.com/a/?utm_source=x&id=3&fbclid=9#top": "https://example.com/a/?id=3",
		"https://example.com": "https://example.com", "javascript:alert(1)": "", "https://u:p@example.com/": "", "ftp://example.com/": "", "https://localhost/": "",
	} {
		if got, _ := Canonical(in); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
}
