package research

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// fold makes names comparable: no case, accents or punctuation, single spaces.
func fold(s string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(s) {
		switch {
		case unicode.Is(unicode.Mn, r):
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(unicode.ToLower(r))
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// has: phrase is in text as whole words; both folded.
func has(text, phrase string) bool {
	return phrase != "" && strings.Contains(" "+text+" ", " "+phrase+" ")
}

var (
	citeAfter = regexp.MustCompile(`\s*([.!?]["”’)]*)\s*((?:\[\d+\]\s*)+)`)
	cites     = regexp.MustCompile(`(?:\s*\[\d+\])+`)
	cite      = regexp.MustCompile(`\[(\d+)\]`)
	endCited  = regexp.MustCompile(`(?:\[\d+\])+["”’)]*[.!?]["”’)]*$`)
	quoted    = regexp.MustCompile(`[“"]([^“”"]+)[”"]`)
	abbrev    = map[string]bool{"st": true, "dr": true, "mr": true, "mrs": true, "ms": true, "jr": true, "sr": true,
		"vs": true, "feat": true, "ft": true, "no": true, "vol": true, "pt": true}
)

const nameMark = "\x01" // stands for the act's name, which may have any punctuation in it

func maskName(text, name string) string {
	word := func(r rune) bool { return r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsDigit(r)) }
	var b strings.Builder
	for name != "" {
		i := strings.Index(text, name)
		if i < 0 {
			break
		}
		before, _ := utf8.DecodeLastRuneInString(text[:i])
		after, _ := utf8.DecodeRuneInString(text[i+len(name):])
		b.WriteString(text[:i])
		if word(before) || word(after) {
			b.WriteString(name)
		} else {
			b.WriteString(nameMark)
		}
		text = text[i+len(name):]
	}
	return b.String() + text
}

// tidy puts citations before the full stop: "Loud. [1] [2]" is "Loud [1][2]."
func tidy(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	text = citeAfter.ReplaceAllString(text, " $2$1 ")
	text = cites.ReplaceAllStringFunc(text, func(m string) string { return " " + strings.ReplaceAll(m, " ", "") })
	text = regexp.MustCompile(`\] +([.!?,;])`).ReplaceAllString(text, "]$1")
	return strings.Join(strings.Fields(text), " ")
}

// sentences of a tidied text.
func sentences(text string) (out []string) {
	rs := []rune(text)
	start := 0
	for i := 0; i < len(rs); i++ {
		if !strings.ContainsRune(".!?", rs[i]) {
			continue
		}
		end := i + 1
		for end < len(rs) && strings.ContainsRune(`.!?"”’)`, rs[end]) {
			end++
		}
		if end < len(rs) && rs[end] != ' ' {
			continue // 4.8, U.K
		}
		if end+1 < len(rs) && !strings.ContainsRune(`]"”’)`, rs[i-min(i, 1)]) {
			w := strings.Fields(string(rs[start:i]))
			last := ""
			if len(w) > 0 {
				last = strings.TrimLeft(w[len(w)-1], `"“‘(`)
			}
			initial := utf8.RuneCountInString(last) == 1 && last != nameMark
			if unicode.IsLower(rs[end+1]) || rs[i] == '.' && (abbrev[strings.ToLower(last)] || initial || strings.Contains(last, ".")) {
				continue // Neu! and, St. Louis, J. Doe, U.S. tour
			}
		}
		out = append(out, strings.TrimSpace(string(rs[start:end])))
		start, i = end, end-1
	}
	if rest := strings.TrimSpace(string(rs[start:])); rest != "" {
		out = append(out, rest)
	}
	return out
}

// facts is all a sentence may rest on that cites this source.
func (s Source) facts() string {
	parts := []string{s.outletName(), s.Kind, val(s.Title), val(s.Author), val(s.Release), val(s.Rating), s.Extract.Tone}
	if s.Published != nil {
		parts = append(parts, s.Published.Format("2 January 2006"), s.Published.Format("Jan"))
	}
	for _, c := range s.Extract.Claims {
		parts = append(parts, c.Text)
	}
	parts = append(parts, s.Extract.Descriptors...)
	return fold(strings.Join(append(parts, s.Extract.Comparisons...), " | "))
}

// Check holds a summary against the sources it cites: every sentence cites, only sources
// that are in the list, and has no name, number or quote they don't have. An outlet that is
// only probably about the act is named the first time. It returns the
// text with its citations numbered as they come, and what is wrong. A sentence's first word
// has a capital anyway, so a one-word name there goes unnoticed.
func Check(name, text string, sources []Source) (string, []Citation, []string) {
	var problems []string
	bad := func(f string, a ...any) { problems = append(problems, fmt.Sprintf(f, a...)) }
	text = tidy(text)
	masked := maskName(text, name)
	all := sentences(masked)
	words := len(strings.Fields(cite.ReplaceAllString(text, " ")))
	switch thin := len(sources) < 2; {
	case thin && (len(all) != 1 || words > 45):
		bad("with a single source: one sentence, at most 45 words (it has %d sentences, %d words)", len(all), words)
	case !thin && (words < 45 || words > 115):
		bad("60-100 words, not %d", words)
	case !thin && (len(all) < 2 || len(all) > 6):
		bad("3-5 sentences, not %d", len(all))
	}
	introduced := map[int]bool{} // sources whose outlet a sentence that cites them has named
	for _, s := range all {
		short := strings.ReplaceAll(s, nameMark, name)
		if r := []rune(short); len(r) > 60 {
			short = string(r[:60]) + "…"
		}
		if !endCited.MatchString(s) {
			bad("%q does not end with a citation like [1]", short)
		}
		var facts []string
		probable, cited := true, []int{}
		for _, m := range cite.FindAllStringSubmatch(s, -1) {
			n, err := strconv.Atoi(m[1])
			if err != nil || n < 1 || n > len(sources) {
				bad("%q cites %s, which is not in the list", short, m[0])
				continue
			}
			src := sources[n-1]
			facts = append(facts, src.facts())
			probable = probable && src.Match == "probable"
			cited = append(cited, n)
		}
		if len(facts) == 0 {
			continue
		}
		known := strings.Join(facts, " | ")
		plain := cite.ReplaceAllString(s, " ")
		named := false
		for _, n := range cited {
			if has(fold(plain), fold(sources[n-1].outletName())) {
				introduced[n] = true
			}
			named = named || introduced[n]
		}
		if probable && !named {
			bad("%q rests on a probable source only, not named so far: say whose word it is, once (per %s)", short, sources[cited[0]-1].outletName())
		}
		for _, q := range quoted.FindAllStringSubmatch(plain, -1) {
			if strings.Contains(q[1], nameMark) {
				continue
			}
			if !strings.Contains(known, fold(q[1])) {
				bad("the quote %q is not in the cited claims", q[1])
			} else if len(strings.Fields(q[1])) >= 15 {
				bad("the quote %q is 15 words or more", q[1])
			}
		}
		for _, w := range names(plain) {
			if !has(known, fold(w)) {
				bad("%q is not in the claims cited by %q", w, short)
			}
		}
	}
	// Number the citations as they come.
	list, seen := []Citation{}, map[string]string{}
	text = cite.ReplaceAllStringFunc(text, func(m string) string {
		n, _ := strconv.Atoi(m[1 : len(m)-1])
		if n < 1 || n > len(sources) {
			return m
		}
		if seen[m] == "" {
			list = append(list, Citation{N: len(list) + 1, DocID: sources[n-1].ID})
			seen[m] = fmt.Sprintf("[%d]", len(list))
		}
		return seen[m]
	})
	return text, list, problems
}

// names: the words of a sentence that need a source: with a capital or a digit, but for
// its first word.
func names(s string) (out []string) {
	for i, w := range strings.Fields(s) {
		for j, p := range strings.FieldsFunc(w, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.Is(unicode.Mn, r) }) {
			first, _ := utf8.DecodeRuneInString(p)
			digit := strings.ContainsFunc(p, unicode.IsDigit)
			if p == "SXSW" || !digit && (!unicode.IsUpper(first) || utf8.RuneCountInString(p) == 1 || i == 0 && j == 0) {
				continue
			}
			out = append(out, p)
		}
	}
	return out
}
