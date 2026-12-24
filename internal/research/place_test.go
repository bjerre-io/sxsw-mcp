package research

import (
	"strings"
	"testing"
)

func places(aliases ...string) gazetteer {
	r := []region{}
	for _, x := range []string{"usa|wi|wisconsin", "usa|or|oregon", "usa|me|maine", "usa|al|alabama", "usa|ks|kansas", "usa|mo|missouri", "usa|ny|new york", "usa|de|delaware",
		"usa|ca|california", "usa|wa|washington", "usa|mi|michigan", "canada|mb|manitoba", "canada|bc|british columbia", "canada|on|ontario", "australia|wa|western australia",
		"australia|vic|victoria", "uk|eng|england", "uk|nir|northern ireland"} {
		f := strings.Split(x, "|")
		r = append(r, region{f[0], f[1], f[2]})
	}
	return gazetteer{regions: r, countries: []string{"usa", "uk", "chile", "mexico", "iceland", "germany", "italy"}, aliases: aliases}
}

func TestPlaces(t *testing.T) {
	ny := []string{"New York", "NYC", "Brooklyn", "Queens"}
	for _, x := range []struct {
		home, country, reported string
		local                   bool
		aliases                 []string
		want                    fit
	}{
		{"Eau Claire, WI", "USA", "Eau Claire, Wisconsin", false, nil, agrees},
		{"Eau Claire, WI", "USA", "eau claire, wi, United States", false, nil, agrees},
		{"Eau Claire, WI", "USA", "Eau Claire", true, nil, agrees}, // its own paper leaves the state out
		{"Eau Claire, WI", "USA", "Eau Claire", false, nil, unsure},
		{"Eau Claire, WI", "USA", "Wisconsin", false, nil, unsure},
		{"Eau Claire, WI", "USA", "USA", true, nil, unsure},
		{"Eau Claire, WI", "USA", "Eau Claire, Michigan", true, nil, conflicts},
		{"Manchester, England", "UK", "Manchester, UK", false, nil, agrees},
		{"Manchester, England", "UK", "Manchester, Greater Manchester, England", false, nil, agrees},
		{"Manchester, England", "UK", "Manchester, Greater Manchester", false, nil, unsure},
		{"Manchester, England", "UK", "Manchester", false, nil, unsure},
		{"Birmingham, AL", "USA", "Birmingham, England", false, nil, conflicts},
		{"Birmingham, AL", "USA", "Birmingham, UK", false, nil, conflicts},
		{"Birmingham, England", "UK", "Birmingham, Alabama", false, nil, conflicts},
		{"Birmingham, AL", "USA", "Birmingham", false, nil, unsure},
		{"Portland, OR", "USA", "Portland, ME", false, nil, conflicts},
		{"Portland, OR", "USA", "Portland, Maine, USA", false, nil, conflicts},
		{"Portland, OR", "USA", "Los Angeles, CA", false, nil, unsure}, // they may have recorded there
		{"Reykjavík, Iceland", "Iceland", "Reykjavik, Iceland", false, nil, agrees},
		{"Mérida, Mexico", "Mexico", "Merida, Yucatán, Mexico", false, nil, agrees},
		{"Berlin, Germany", "Germany", "Berlin, DE", false, nil, agrees}, // not Delaware
		{"Toronto, ON", "Canada", "Toronto, CA", false, nil, agrees},     // not California
		{"Perth, WA", "Australia", "Perth, Western Australia", false, nil, agrees},
		{"Perth, WA", "Australia", "Perth, WA, USA", false, nil, conflicts},
		{"Eltham, Australia", "Australia", "Eltham, Victoria", false, nil, agrees},
		{"St. Louis, MO", "USA", "Saint Louis, Missouri", false, nil, agrees},
		{"New York, NY", "USA", "Brooklyn and Queens", false, ny, agrees},
		{"New York, NY", "USA", "Brooklyn, New York", false, ny, agrees},
		{"New York, NY", "USA", "Brooklyn, Michigan", false, ny, unsure},
		{"New York, NY", "USA", "Buffalo, New York", false, ny, unsure},
		{"New York, NY", "USA", "New York", false, ny, agrees},
		{"Vancouver, MB", "Canada", "Vancouver, British Columbia", false, []string{"Vancouver, BC"}, agrees},
		{"Vancouver, MB", "Canada", "Vancouver, Washington", false, []string{"Vancouver, BC"}, conflicts},
		{"Kansas, KS", "USA", "Wichita, Kansas", false, []string{"Kansas", "*, KS"}, agrees},
		{"Kansas, KS", "USA", "Kansas", false, []string{"Kansas", "*, KS"}, agrees},
		{"Kansas, KS", "USA", "Kansas City, Missouri", false, []string{"Kansas", "*, KS"}, unsure},
		{"Kansas, KS", "USA", "Chicago, USA", false, []string{"Kansas", "*, KS"}, unsure},
		{"", "", "Leeds", false, nil, unsure},
	} {
		if got, why := places(x.aliases...).match(x.home, x.country, x.reported, x.local); got != x.want {
			t.Errorf("%q for %q (local %v): %d %q, want %d", x.reported, x.home, x.local, got, why, x.want)
		}
	}
	if _, why := places().match("Eau Claire, WI", "USA", "Eau Claire, Wisconsin", false); why != "region expanded WI = Wisconsin" {
		t.Errorf("why: %q", why)
	}
}
