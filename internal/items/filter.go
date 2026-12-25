package items

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bjerre-io/sxsw-mcp/internal/genre"
)

// Filter narrows a mode's year: what fits one of the picks (all of it without any), and
// a keyword within that. Design: docver set sxsw-web, changes/filters-and-lists.md.
type Filter struct {
	Picks []Pick `json:"picks,omitempty"`
	Q     string `json:"q,omitempty"`
}

// Pick is one choice of those /v1/facets offers: a genre of the mode, one of SXSW's own
// words, or the items without any genre.
type Pick struct {
	// Genre is a value of the mode's genres; for music a Discogs genre.
	Genre string `json:"genre,omitempty"`
	// Styles within Genre (music only): one of them is enough; none is the whole genre.
	Styles []string `json:"styles,omitempty"`
	// Listed is one part of the SXSW genre text of an artist without a Discogs genre.
	Listed string `json:"listed,omitempty"`
	None   bool   `json:"none,omitempty"`
}

const maxPicks = 50

// UnmarshalJSON also reads the form with a single choice, {genre, style, listed: true,
// none, q}, which lists made before 2026-12-26 are stored with.
func (f *Filter) UnmarshalJSON(b []byte) error {
	var v struct {
		Picks  []Pick `json:"picks"`
		Q      string `json:"q"`
		Genre  string `json:"genre"`
		Style  string `json:"style"`
		Listed bool   `json:"listed"`
		None   bool   `json:"none"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*f = Filter{Picks: v.Picks, Q: v.Q}
	if v.Genre != "" || v.Style != "" || v.Listed {
		f.Picks = append(f.Picks, single(v.Genre, v.Style, v.Listed))
	}
	if v.None {
		f.Picks = append(f.Picks, Pick{None: true})
	}
	return nil
}

func single(genre, style string, listed bool) Pick {
	p := Pick{Genre: genre}
	if listed {
		p = Pick{Listed: genre}
	}
	if style != "" {
		p.Styles = []string{style}
	}
	return p
}

// FromQuery reads the picks of an address: genre=Rock&genre=Pop&style=Rock:Post-Punk&
// listed=afrobeat&none=1. A style says its genre, since some are in two. With one genre
// it may leave that out, and listed=1 says that the genre is one of SXSW's own words: the
// form with a single choice.
func FromQuery(genres, styles, listed []string, none bool, q string) (Filter, error) {
	f := Filter{Q: q}
	some := func(xs []string) []string {
		return slices.DeleteFunc(slices.Clone(xs), func(x string) bool { return x == "" })
	}
	genres, styles, listed = some(genres), some(styles), some(listed)
	if len(listed) == 1 && (listed[0] == "1" || listed[0] == "true") {
		if len(genres) != 1 {
			return f, Invalid("listed=1: needs one genre")
		}
		f.Picks = append(f.Picks, single(genres[0], strings.Join(styles, ","), true))
		genres, styles, listed = nil, nil, nil
	}
	for _, g := range genres {
		f.Picks = append(f.Picks, Pick{Genre: g})
	}
	for _, s := range styles {
		i := slices.IndexFunc(f.Picks, func(p Pick) bool { return strings.HasPrefix(s, p.Genre+":") })
		switch {
		case i >= 0:
			s = s[len(f.Picks[i].Genre)+1:]
		case len(genres) == 1:
			i = 0
		default:
			return f, Invalid("style: needs its Discogs genre, as in style=Rock:Post-Punk")
		}
		f.Picks[i].Styles = append(f.Picks[i].Styles, s)
	}
	for _, l := range listed {
		if l != "0" && l != "false" {
			f.Picks = append(f.Picks, Pick{Listed: l})
		}
	}
	if none {
		f.Picks = append(f.Picks, Pick{None: true})
	}
	return f, nil
}

// Invalid is a filter that can't be answered; its text is for the caller.
type Invalid string

func (e Invalid) Error() string { return string(e) }

// Check tidies the filter, a choice made twice becoming one, and refuses what means nothing.
func (f *Filter) Check(mode string) error {
	f.Q = strings.TrimSpace(f.Q)
	if kinds[mode] == "" {
		return Invalid("mode: want music, films or speakers")
	}
	if len(f.Picks) > maxPicks {
		return Invalid(fmt.Sprintf("filter: at most %d choices", maxPicks))
	}
	long := utf8.RuneCountInString(f.Q) > 200
	var picks []Pick
	for _, p := range f.Picks {
		p.Genre, p.Listed = strings.TrimSpace(p.Genre), strings.TrimSpace(p.Listed)
		var styles []string
		for _, s := range p.Styles {
			if s = strings.TrimSpace(s); s != "" && !slices.Contains(styles, s) {
				styles = append(styles, s)
			}
			long = long || utf8.RuneCountInString(s) > 200
		}
		p.Styles = styles
		long = long || max(utf8.RuneCountInString(p.Genre), utf8.RuneCountInString(p.Listed)) > 200
		is := 0
		for _, b := range []bool{p.Genre != "", p.Listed != "", p.None} {
			if b {
				is++
			}
		}
		switch {
		case is != 1:
			return Invalid("filter: each choice is a genre, one of the listed words, or none")
		case p.Styles != nil && p.Genre == "":
			return Invalid("style: needs its Discogs genre")
		case mode != "music" && (p.Styles != nil || p.Listed != ""):
			return Invalid("style and listed are for music")
		case len(p.Styles) > maxPicks:
			return Invalid(fmt.Sprintf("style: at most %d of a genre", maxPicks))
		}
		i := slices.IndexFunc(picks, func(o Pick) bool { return o.Genre == p.Genre && o.Listed == p.Listed && o.None == p.None })
		switch {
		case i < 0:
			picks = append(picks, p)
		case p.Styles == nil || picks[i].Styles == nil:
			picks[i].Styles = nil // the whole genre has its styles too
		default:
			for _, s := range p.Styles {
				if !slices.Contains(picks[i].Styles, s) {
					picks[i].Styles = append(picks[i].Styles, s)
				}
			}
		}
	}
	if long {
		return Invalid("filter: at most 200 characters each")
	}
	f.Picks = picks
	return nil
}

// under: the genres an item counts under: the mode's, else (music) the parts of SXSW's text.
func under(g, listed *string) []string {
	switch {
	case g != nil:
		return []string{*g}
	case listed != nil:
		return append([]string{}, genre.TextParts(*listed)...)
	}
	return []string{}
}

// fits: whether an item with this genre, style and SXSW text is one of the picks.
func (f Filter) fits(g, style, listed *string) bool {
	if len(f.Picks) == 0 {
		return true
	}
	in := under(g, listed)
	return slices.ContainsFunc(f.Picks, func(p Pick) bool {
		switch {
		case p.None:
			return len(in) == 0
		case p.Listed != "":
			return g == nil && slices.Contains(in, p.Listed)
		}
		return g != nil && *g == p.Genre && (len(p.Styles) == 0 || style != nil && slices.Contains(p.Styles, *style))
	})
}

// Chosen says a filter in words: Rock (Post-Punk, Garage Rock) or Pop, with "austin".
func (f Filter) Chosen() string {
	var picks []string
	for _, p := range f.Picks {
		s := p.Genre + p.Listed
		if p.None {
			s = "no genre"
		}
		if len(p.Styles) > 0 {
			s += " (" + strings.Join(p.Styles, ", ") + ")"
		}
		picks = append(picks, s)
	}
	out := strings.Join(picks, " or ")
	if f.Q != "" {
		if out != "" {
			out += ", with "
		}
		out += `"` + f.Q + `"`
	}
	return out
}

// Name of a list made from a filter: Music 2027: Rock or Pop.
func Name(year int, mode string, f Filter) string {
	name := fmt.Sprintf("%s %d", strings.ToUpper(mode[:1])+mode[1:], year)
	if c := f.Chosen(); c != "" {
		name += ": " + c
	}
	if r := []rune(name); len(r) > 200 {
		name = string(r[:200])
	}
	return name
}
