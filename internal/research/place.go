package research

import (
	"regexp"
	"slices"
	"strings"
)

// Places are compared as places, not as text (docver set sxsw-artist-insights,
// changes/research-place-matching.md): city, region and country apart, regions with their
// abbreviations, and other names of a town from place_aliases.

type region struct{ country, code, name string } // folded

// gazetteer is what is known of places, small and hand-kept.
type gazetteer struct {
	regions   []region
	countries []string // folded, the lineup's
	aliases   []string // of the act's hometown, as written
}

// iso: the codes some pages put after a town. Read as a country only for that country's
// acts: DE is Delaware too, and CA is California.
var iso = map[string]string{"germany": "de", "canada": "ca", "indonesia": "id", "netherlands": "nl", "denmark": "dk", "italy": "it",
	"mexico": "mx", "chile": "cl", "japan": "jp", "sweden": "se", "iceland": "is", "ireland": "ie", "portugal": "pt", "serbia": "rs",
	"hungary": "hu", "australia": "au", "new zealand": "nz", "uk": "gb", "south korea": "kr"}

var sameCountry = map[string]string{"united states": "usa", "us": "usa", "u s": "usa", "u s a": "usa", "united states of america": "usa",
	"united kingdom": "uk", "u k": "uk", "great britain": "uk", "britain": "uk", "the netherlands": "netherlands", "holland": "netherlands",
	"republic of ireland": "ireland", "korea": "south korea", "republic of korea": "south korea", "aotearoa": "new zealand"}

func country(s string) string {
	s = fold(s)
	if c := sameCountry[s]; c != "" {
		return c
	}
	return s
}

// town folds a town's name: Saint for St., without a leading The.
func town(s string) string {
	w := strings.Fields(fold(s))
	if len(w) > 1 && w[0] == "the" {
		w = w[1:]
	}
	for i := range w {
		if w[i] == "st" && len(w) > 1 {
			w[i] = "saint"
		}
	}
	return strings.Join(w, " ")
}

func split(s string) (city string, rest []string) {
	for i, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); i == 0 {
			city = p
		} else if p != "" {
			rest = append(rest, p)
		}
	}
	return city, rest
}

type fit int

const (
	unsure    fit = iota // nothing said, or nothing known
	agrees               // the region or the country is the act's
	conflicts            // it is another one
)

// where compares what stands after a town ("Wisconsin", "WI", "England, UK") with a home's
// region and country. why says it when an abbreviation was read.
func (g gazetteer) where(parts []string, homeRegion, homeCountry string) (f fit, why string) {
	var home *region
	for i, r := range g.regions {
		if r.country == homeCountry && homeRegion != "" && (r.code == fold(homeRegion) || r.name == fold(homeRegion)) {
			home = &g.regions[i]
		}
	}
	for _, p := range parts {
		x := fold(p)
		inHome := slices.ContainsFunc(g.regions, func(r region) bool { return r.country == homeCountry && (r.code == x || r.name == x) })
		switch {
		case home != nil && (x == home.code || x == home.name):
			f = agrees
			if x != fold(homeRegion) {
				why = "region expanded " + homeRegion + " = " + p
			}
		case homeCountry != "" && (country(p) == homeCountry || x == iso[homeCountry]):
			f = max(f, agrees)
		case home == nil && homeRegion != "" && x == fold(homeRegion):
			f = agrees
		case home == nil && inHome: // the tracker names no region: "Eltham, Australia"
			f = agrees
		case inHome || slices.Contains(g.countries, country(p)) ||
			slices.ContainsFunc(g.regions, func(r region) bool { return r.code == x || r.name == x || r.country == country(p) }):
			return conflicts, ""
		}
	}
	return f, why
}

var several = regexp.MustCompile(`(?i)\s+and\s+|\s*[&/;]\s*`)

// match says whether a place on a page is the act's hometown. local: the page is from one of
// the hometown's own outlets, which leave the region out. why is the rule that decided.
func (g gazetteer) match(hometown, homeCountry, reported string, local bool) (f fit, why string) {
	if hometown == "" || fold(reported) == "" {
		return unsure, ""
	}
	if fold(reported) == fold(hometown) {
		return agrees, "as in the tracker"
	}
	homeCountry = country(homeCountry)
	pieces := []string{reported}
	if x := several.Split(reported, -1); len(x) > 1 {
		pieces = append(pieces, x...)
	}
	conflict := ""
	for _, piece := range pieces {
		city, parts := split(piece)
		// the hometown itself
		home, homeParts := split(hometown)
		homeRegion := ""
		if len(homeParts) > 0 {
			homeRegion = homeParts[0]
		}
		if town(city) == town(home) {
			switch f, why := g.where(parts, homeRegion, homeCountry); {
			case f == agrees && why != "":
				return agrees, why
			case f == agrees:
				return agrees, "city and region or country"
			case f == conflicts:
				conflict = piece + " is not " + hometown
			case local:
				return agrees, "city, in the hometown's own outlet"
			}
		}
		// its other names
		for _, alias := range g.aliases {
			name, aliasParts := split(alias)
			aliasRegion := homeRegion
			if len(aliasParts) > 0 {
				aliasRegion = aliasParts[0]
			}
			f, _ := g.where(parts, aliasRegion, homeCountry)
			same := fold(piece) == fold(alias) || town(city) == town(name) && (f == agrees || f == unsure && len(aliasParts) == 0)
			if name == "*" { // anywhere in the region; the country alone is not enough
				same = f == agrees && slices.ContainsFunc(parts, func(p string) bool { return g.sameRegion(p, aliasRegion, homeCountry) })
			}
			if same {
				return agrees, "alias " + alias + " of " + hometown
			}
		}
	}
	if conflict != "" {
		return conflicts, conflict
	}
	return unsure, ""
}

func (g gazetteer) sameRegion(a, b, homeCountry string) bool {
	return slices.ContainsFunc(g.regions, func(r region) bool {
		return r.country == homeCountry && (r.code == fold(a) || r.name == fold(a)) && (r.code == fold(b) || r.name == fold(b))
	})
}
