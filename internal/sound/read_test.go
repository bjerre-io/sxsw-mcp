package sound

import "testing"

func TestLine(t *testing.T) {
	s := func(v string) *string { return &v }
	f := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		in   Features
		want string
	}{
		{Features{TempoFeel: s("fast"), TempoMin: f(128), TempoMax: f(164), LUFS: f(-8.5), Voice: f(0.6),
			Moods: []Scored{{"dark", .3}, {"energetic", .2}, {"sad", .1}}, Instruments: []Scored{{"guitar", .5}}},
			"mostly fast (128-164 BPM), loud, dark/energetic, guitar-driven, sung"},
		{Features{TempoFeel: s("slow"), TempoMin: f(80.4), TempoMax: f(79.6), LUFS: f(-15), Voice: f(0.4),
			Instruments: []Scored{{"voice", .9}, {"synthesizer", .4}}}, "mostly slow (80 BPM), quiet, synth-driven, instrumental"},
		{Features{TempoFeel: s("mixed"), LUFS: f(-9), Voice: f(0.5), Moods: []Scored{{"calm", .2}}, Instruments: []Scored{{"theremin", .3}}},
			"mixed tempo, calm, theremin-driven, partly sung"},
		{Features{TempoFeel: s("mixed"), TempoMin: f(85.0), TempoMax: f(172.3), LUFS: f(-11), Voice: f(0.71)},
			"85-172 BPM, sung"},
		{Features{TempoFeel: s("mid"), LUFS: f(-14)}, "mostly mid-tempo"},
		{Features{}, ""},
	} {
		if got := Line(&c.in); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}
