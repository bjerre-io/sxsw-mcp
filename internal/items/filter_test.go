package items

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

// The form with a single choice, as lists are stored and addresses were kept with, and
// what is chosen twice.
func TestFilterForms(t *testing.T) {
	for in, want := range map[string]string{
		`{}`: `{}`,
		`{"genre": "Rock", "style": "Post-Punk", "q": "cork"}`:                       `{"picks":[{"genre":"Rock","styles":["Post-Punk"]}],"q":"cork"}`,
		`{"genre": "dream pop", "listed": true}`:                                     `{"picks":[{"listed":"dream pop"}]}`,
		`{"none": true, "removed": [1]}`:                                             `{"picks":[{"none":true}]}`,
		`{"picks": [{"genre": "Pop"}, {"none": true}, {"genre": " Pop "}]}`:          `{"picks":[{"genre":"Pop"},{"none":true}]}`,
		`{"picks": [{"genre": "A", "styles": ["x"]}, {"genre": "A"}]}`:               `{"picks":[{"genre":"A"}]}`,
		`{"picks": [{"genre": "A", "styles": ["x", "y", "x"]}]}`:                     `{"picks":[{"genre":"A","styles":["x","y"]}]}`,
		`{"picks": [{"genre":"A","styles":["x"]},{"genre":"A","styles":["y","x"]}]}`: `{"picks":[{"genre":"A","styles":["x","y"]}]}`,
	} {
		var f Filter
		if err := json.Unmarshal([]byte(in), &f); err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if err := f.Check("music"); err != nil {
			t.Errorf("%s: %v", in, err)
		}
		if b, _ := json.Marshal(f); string(b) != want {
			t.Errorf("%s: %s, want %s", in, b, want)
		}
	}
}

func query(t *testing.T, address string) (Filter, error) {
	q, err := url.ParseQuery(address)
	if err != nil {
		t.Fatal(err)
	}
	return FromQuery(q["genre"], q["style"], q["listed"], q.Get("none") == "1", q.Get("q"))
}

func TestFilterFromQuery(t *testing.T) {
	for in, want := range map[string]string{
		"":                              "",
		"genre=&style=&listed=0":        "",
		"genre=Rock&style=Post-Punk":    "Rock (Post-Punk)",
		"genre=post-punk&listed=1&q=UK": `post-punk, with "UK"`,
		"genre=Rock&genre=Electronic&style=Electronic:Noise&style=Rock:Noise&style=Rock:Punk": "Rock (Noise, Punk) or Electronic (Noise)",
		"genre=Pop&listed=afrobeat&listed=soul&none=1&q=austin":                               `Pop or afrobeat or soul or no genre, with "austin"`,
		"q=austin": `"austin"`,
	} {
		f, err := query(t, in)
		if err == nil {
			err = f.Check("music")
		}
		if err != nil || f.Chosen() != want {
			t.Errorf("%s: %q %v, want %q", in, f.Chosen(), err, want)
		}
	}

	many := ""
	for i := range maxPicks + 1 {
		many += fmt.Sprintf("&genre=g%d", i)
	}
	for in, mode := range map[string]string{
		"style=Punk": "music", "genre=Rock&genre=Pop&style=Punk": "music", "genre=Rock&style=Pop:Punk&genre=Folk": "music", "listed=1": "music",
		"genre=a&genre=b&listed=1": "music", "genre=a&listed=1&style=b": "music", "genre=a&style=b": "films", "listed=a": "speakers", "": "parties",
		"genre=" + strings.Repeat("a", 201): "music", many: "music",
	} {
		f, err := query(t, in)
		if err == nil {
			err = f.Check(mode)
		}
		if _, ok := err.(Invalid); !ok {
			t.Errorf("%s %.60s: %v, want it refused", mode, in, err)
		}
	}
}
