package enrich

import (
	"strings"
	"testing"
)

const (
	leipzig = "3Xp7gOUxxgoXyJsK3P6uFs" // DOGBITE, hardcore
	rapper  = "0ZZPrdKQzbnAQhPcJCy2nH" // Dogbite, Sweden
	bogus   = "2zgy03hn0IeW6pxKJYMLq1"
)

func song(title string, artists ...string) SpotifySong { // name, id, name, id, ...
	s := SpotifySong{Title: title}
	for i := 0; i < len(artists); i += 2 {
		s.Artists = append(s.Artists, SpotifyArtist{Name: artists[i], ID: artists[i+1]})
	}
	return s
}

func TestJudgePlaylists(t *testing.T) {
	dogbite := ThisIs{ID: "37i9dQZF1DZ06evO0wPbH9", Name: "This Is Dogbite", MadeBy: "Spotify", Songs: []SpotifySong{
		song("360", "Dogbite", rapper, "Chad Bogus", bogus), song("PARADOX", "Dogbite", rapper, "Chad Bogus", bogus),
		song("donna tart broke my heart", "Mattis", "0JMKOzAe77KyZ7oouH0CxK", "Dogbite", rapper)}}
	chad := dogbite // named after the other one of the two
	chad.Name = "This Is Chad Bogus"
	fan := dogbite
	fan.MadeBy = "Jeremy White"
	guest := ThisIs{ID: dogbite.ID, Name: "This Is Dogbite", MadeBy: "Spotify", Songs: []SpotifySong{
		song("One", "Dogbite", rapper), song("Two", "Mattis", "m"), song("Three", "Mattis", "m")}}
	queenie := func(id, artist string) ThisIs {
		return ThisIs{ID: id, Name: "This Is Queenie", MadeBy: "Spotify", Songs: []SpotifySong{song("Letting Up Now (Radio Edit)", "Queenie", artist)}}
	}
	other := queenie("q2", "artist2")
	other.Songs[0].Title = "Dream of Flight"
	guested := queenie("q3", "artist3") // the song is there, by somebody else
	guested.Songs = append(guested.Songs, song("Bold", "Someone", "s"), song("Third", "Queenie", "artist3"))

	for _, c := range []struct {
		what, act, known string
		ours             []string
		found            []ThisIs
		match, artist    string
		note             string
	}{
		{"the known artist", "DOGBITE", rapper, nil, []ThisIs{dogbite}, "match", rapper, ""},
		{"another artist of the name than the known one, also with a song we have", "DOGBITE", leipzig, []string{"Paradox"}, []ThisIs{dogbite}, "", "", "by another artist"},
		{"the known artist's among several", "Queenie", "artist2", nil, []ThisIs{queenie("q1", "artist1"), other}, "match", "artist2", ""},
		{"the known artist only as a guest", "DOGBITE", rapper, nil, []ThisIs{chad}, "", "", "by another artist"},
		{"on too few of the songs", "DOGBITE", rapper, nil, []ThisIs{guest}, "", "", "not named after"},
		{"made by a listener", "DOGBITE", rapper, nil, []ThisIs{fan}, "", "", "not made by Spotify"},
		{"the name and a song", "queenie", "", []string{"Letting up now"}, []ThisIs{other, queenie("q1", "artist1")}, "match", "artist1", ""},
		{"the name alone", "Queenie", "", []string{"Something else"}, []ThisIs{other}, "uncertain", "artist2", "none of the songs"},
		{"the name alone, no songs of ours", "Queenie", "", nil, []ThisIs{other}, "uncertain", "artist2", ""},
		{"a song of ours, but by a guest", "Queenie", "", []string{"Bold"}, []ThisIs{guested}, "uncertain", "artist3", ""},
		{"several of the name", "Queenie", "", nil, []ThisIs{queenie("q1", "artist1"), other}, "shared_name", "", "2 artists of this name: https://open.spotify.com/playlist/q1"},
		{"another name", "Queen", "", []string{"Letting Up Now"}, []ThisIs{queenie("q1", "artist1")}, "", "", "by Queenie"},
		{"none", "Queenie", "", nil, nil, "", "", ""},
	} {
		v := judge(c.act, c.known, c.ours, c.found)
		if v.match != c.match || v.artist.ID != c.artist || !strings.Contains(v.note, c.note) || c.artist != "" && v.playlist.ID == "" {
			t.Errorf("%s: %q, artist %q, note %q", c.what, v.match, v.artist.ID, v.note)
		}
	}
}

func TestClipSongs(t *testing.T) {
	for _, c := range [][3]string{
		{"Orca", "Orca - skin&skin (Official Music Video)", "skin&skin"},
		{"Bathing Suits", "Swan Princess (Official Video)", "Swan Princess"},
		{"Buddy Red", "Sexy - Buddy Red (Official Video)", "Sexy"},
		{"bed", "bed - 円相｜Enso", "円相|Enso"},
		{"Daytime TV", "Daytime TV – Sun (Official Music Video)", "Sun"},
		{"Ultra Lights", "Ultra Lights, \"Bad Feeling\"", "Bad Feeling"},
		{"MARCO PLUS", "MARCO PLUS, Veeze - 4EVA (Official Music Video)", "4EVA"},
		{"Oscar Lindsey", "Oscar Lindsey - Metal Through Her Lips - (Official Video)", "Metal Through Her Lips"},
		{"YOYOKA and Ai Furusato", "YOYOKA and Ai Furusato - Sparkling (Duo Version) / Official Music Video", "Sparkling"},
		{"Amelia's Best Friend", "amelia's best friend- be safe #indie", "be safe"},
	} {
		if got := strings.Join(clipSongs(c[1], c[0]), "|"); got != c[2] {
			t.Errorf("%q: %q, want %q", c[1], got, c[2])
		}
	}
}

func TestSpotifyIDs(t *testing.T) {
	for in, want := range map[string]string{
		leipzig:                     leipzig,
		"spotify:artist:" + leipzig: leipzig,
		"https://open.spotify.com/artist/" + leipzig + "?si=x":    leipzig,
		"https://open.spotify.com/intl-de/artist/" + leipzig:      leipzig,
		"https://open.spotify.com/album/" + leipzig:               "",
		"spotify:playlist:" + leipzig:                             "",
		"https://evil.example/open.spotify.com/artist/" + leipzig: "",
		"https://open.spotify.com/artist/" + leipzig + "extra":    "",
		"https://open.spotify.com.evil.example/artist/" + leipzig: "",
	} {
		if got := SpotifyArtistID(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
