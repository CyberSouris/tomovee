package matcher

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// normalize_title lower-cases and reduces a title to space-separated
// alphanumeric tokens, so punctuation, case, and apostrophes do not affect
// comparison. Apostrophes are dropped rather than spaced so a file name that
// omits them ("Dont Breathe") aligns with the official title ("Don't Breathe").
// Diacritics are folded (NFD decomposition, combining marks dropped) so an
// accentless query matches an accented TMDB title and the other way round.
func normalize_title(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else if r != '\'' {
			b.WriteRune(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// similarity returns a 0..1 ratio between two titles based on Levenshtein
// distance over their normalized forms, boosted when one title is a clean
// suffix of the other.
func similarity(a, b string) float64 {
	an, bn := normalize_title(a), normalize_title(b)
	if an == "" || bn == "" {
		return 0
	}
	if an == bn {
		return 1
	}
	ar, br := []rune(an), []rune(bn)
	dist := levenshtein(ar, br)
	ratio := 1 - float64(dist)/float64(max(len(ar), len(br)))
	if ratio < 0 {
		ratio = 0
	}
	// Normalized token slices are computed once here and reused for the suffix
	// check instead of normalizing (and splitting) both titles a second time.
	at, bt := strings.Fields(an), strings.Fields(bn)
	if suffix_tokens(at, bt) || suffix_tokens(bt, at) {
		ratio = max(ratio, 0.85)
	}
	return ratio
}

func suffix_tokens(short, long []string) bool {
	if len(short) == 0 || len(short) >= len(long) {
		return false
	}
	if count_chars(short)*2 < count_chars(long) {
		return false
	}
	offset := len(long) - len(short)
	for i, token := range short {
		if token != long[offset+i] {
			return false
		}
	}
	return true
}

func count_chars(tokens []string) int {
	n := 0
	for _, token := range tokens {
		n += len(token)
	}
	return n
}

// levenshtein computes the edit distance between two rune slices.
func levenshtein(a, b []rune) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, curr[j-1]+1, prev[j-1]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}

// score_match combines title similarity with a release-year agreement bonus or
// penalty, clamped to 0..1.
func score_match(query string, year int, candidate_title string, candidate_year int) float64 {
	score := similarity(query, candidate_title)
	if year > 0 && candidate_year > 0 {
		switch d := abs(year - candidate_year); {
		case d == 0:
			score += 0.15
		case d <= 1:
			score += 0.05
		case d <= 10:
			score -= 0.25
		default:
			// A decades-long gap signals a remake or a different film with
			// the same name, not the file's release.
			score -= 0.5
		}
	}
	if score < 0 {
		return 0
	}
	if score > 1 {
		return 1
	}
	return score
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
