package imdb_datasets

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/cybersouris/tomovee/internal/scanner"
)

const (
	// prefix_probe_limit caps the rows read per indexed prefix range. The range
	// itself is an index seek, so this keeps fuzzy lookups bounded even for a
	// common first word.
	prefix_probe_limit = 200
	// prefix_max_probes caps how many distinctive query tokens are probed.
	prefix_max_probes = 4
	// prefix_top_results caps the candidates handed back to the matcher after
	// relevance ranking.
	prefix_top_results = 12
	// prefix_year_window is the release-year tolerance used to narrow prefix
	// probes when the filename carries a year.
	prefix_year_window = 3
	// prefix_short_len is the length of the extra short prefix tried for long
	// tokens, so spelling variants ("Zootropolis" / "Zootopia") are found.
	prefix_short_len = 6
)

// prefix_stopwords are common title or release words that are too broad to use
// as an indexed prefix probe.
var prefix_stopwords = map[string]bool{
	"about": true, "and": true, "film": true, "for": true, "from": true,
	"into": true, "movie": true, "of": true, "over": true, "season": true,
	"series": true, "some": true, "that": true, "the": true, "their": true, "this": true,
	"under": true, "with": true, "your": true,
}

// search_prefix finds likely titles using indexed prefix ranges over normalized
// primary, original, and alternative title keys. It is the fallback for
// localized or shortened names whose exact key is absent from the dataset; it
// avoids the full-table LIKE scans of Search_contains.
func (idx *Index) search_prefix(ctx context.Context, query string, year int, want scanner.Media_type) []Result {
	key := Normalize_title(query)
	probes := prefix_probes(key)
	if idx.db == nil || len(probes) == 0 {
		return nil
	}
	var collected []Result
	for _, probe := range probes {
		collected = append(collected, idx.probe_prefix(ctx, probe, year, want)...)
	}
	return rank_prefix_results(collected, key, year, want)
}

// prefix_probes picks the query's most distinctive tokens as prefix probes,
// plus a short prefix of the longest token to tolerate small spelling
// differences. Distinctive means at least four letters and not a stopword.
func prefix_probes(key string) []string {
	distinct := distinctive_tokens(key)
	if len(distinct) == 0 {
		return nil
	}
	longest := distinct[0]
	for _, token := range distinct[1:] {
		if len(token) > len(longest) {
			longest = token
		}
	}
	probes := []string{distinct[0]}
	if longest != distinct[0] {
		probes = append(probes, longest)
	}
	for _, token := range distinct {
		if len(probes) >= prefix_max_probes {
			break
		}
		if !contains_token(probes, token) {
			probes = append(probes, token)
		}
	}
	if runes := []rune(longest); len(runes) > prefix_short_len {
		short := string(runes[:prefix_short_len])
		if !contains_token(probes, short) {
			probes = append(probes, short)
		}
	}
	return probes
}

func distinctive_tokens(key string) []string {
	var distinct []string
	for _, token := range strings.Fields(key) {
		if len(token) < 4 || prefix_stopwords[token] || contains_token(distinct, token) {
			continue
		}
		distinct = append(distinct, token)
	}
	return distinct
}

func contains_token(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// probe_prefix runs one bounded prefix range against the primary, original, and
// alternative title indexes for a single probe.
func (idx *Index) probe_prefix(ctx context.Context, prefix string, year int, want scanner.Media_type) []Result {
	upper := prefix_upper(prefix)
	var out []Result
	for _, clause := range []struct {
		column  string
		matched string
		extra   string
	}{
		{"t.pri_key", "t.primary_title", ""},
		{"t.orig_key", "t.original_title", " AND t.orig_key IS NOT NULL"},
	} {
		query, args := title_prefix_query(clause.column, clause.matched, clause.extra, year)
		args = append([]any{prefix, upper}, args...)
		rows, err := idx.db.QueryContext(ctx, query, args...)
		if err != nil {
			continue
		}
		out = append(out, scan_results(rows, want)...)
	}
	query, args := aka_prefix_query(year)
	args = append([]any{prefix, upper}, args...)
	rows, err := idx.db.QueryContext(ctx, query, args...)
	if err != nil {
		return out
	}
	return append(out, scan_results(rows, want)...)
}

func title_prefix_query(column, matched, extra string, year int) (string, []any) {
	where := column + " >= ? AND " + column + " < ?" + extra
	var args []any
	if year > 0 {
		where += " AND t.start_year BETWEEN ? AND ?"
		args = append(args, year-prefix_year_window, year+prefix_year_window)
	}
	args = append(args, prefix_probe_limit)
	return fmt.Sprintf(`
		SELECT t.id, t.title_type, t.primary_title, t.original_title,
		       t.start_year, t.end_year, t.runtime_minutes, t.genres,
		       COALESCE(r.average_rating, 0), COALESCE(r.num_votes, 0),
		       %s AS matched_title
		FROM title t
		LEFT JOIN title_rating r ON r.id = t.id
		WHERE %s
		ORDER BY %s
		LIMIT ?`, matched, where, column), args
}

func aka_prefix_query(year int) (string, []any) {
	where := "a.key >= ? AND a.key < ?"
	var args []any
	if year > 0 {
		where += " AND t.start_year BETWEEN ? AND ?"
		args = append(args, year-prefix_year_window, year+prefix_year_window)
	}
	args = append(args, prefix_probe_limit)
	return fmt.Sprintf(`
		SELECT t.id, t.title_type, t.primary_title, t.original_title,
		       t.start_year, t.end_year, t.runtime_minutes, t.genres,
		       COALESCE(r.average_rating, 0), COALESCE(r.num_votes, 0),
		       a.title AS matched_title
		FROM title t
		JOIN title_aka a ON a.title_id = t.id
		LEFT JOIN title_rating r ON r.id = t.id
		WHERE %s
		ORDER BY a.key
		LIMIT ?`, where), args
}

// prefix_upper returns the exclusive upper bound for a prefix range on an
// indexed normalized key. For "asterix" it returns "asteriy", so
// `key >= ? AND key < ?` selects every key starting with "asterix".
func prefix_upper(prefix string) string {
	runes := []rune(prefix)
	if len(runes) == 0 {
		return prefix
	}
	last := runes[len(runes)-1]
	if last < unicode.MaxRune {
		runes[len(runes)-1] = last + 1
		return string(runes)
	}
	return prefix + "\x00"
}

// rank_prefix_results keeps the most relevant distinct prefix candidates,
// preferring shared distinctive tokens and a release year close to the query.
func rank_prefix_results(results []Result, query_key string, year int, want scanner.Media_type) []Result {
	seen := make(map[string]bool, len(results))
	type ranked struct {
		result Result
		score  float64
	}
	var scored []ranked
	for _, r := range results {
		if want == scanner.Movie || want == scanner.Series {
			if r.Media_type != want {
				continue
			}
		}
		key := result_key(r)
		if seen[key] {
			continue
		}
		seen[key] = true
		score := token_overlap(strings.Fields(query_key), strings.Fields(Normalize_title(r.Matched_title)))
		if year > 0 && r.Year > 0 {
			switch gap := abs_year(r.Year - year); {
			case gap == 0:
				score += 0.4
			case gap <= prefix_year_window:
				score += 0.2
			default:
				score -= 0.3
			}
		}
		scored = append(scored, ranked{result: r, score: score})
	}
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].score > scored[j].score })
	out := make([]Result, 0, min(len(scored), prefix_top_results))
	for _, r := range scored {
		if len(out) >= prefix_top_results {
			break
		}
		r.result.Fuzzy = true
		out = append(out, r.result)
	}
	return out
}

func token_overlap(query_tokens, candidate_tokens []string) float64 {
	var distinctive []string
	for _, token := range query_tokens {
		if len(token) >= 3 && !prefix_stopwords[token] && !contains_token(distinctive, token) {
			distinctive = append(distinctive, token)
		}
	}
	if len(distinctive) == 0 {
		return 0
	}
	hits := 0
	for _, token := range distinctive {
		if contains_token(candidate_tokens, token) {
			hits++
		}
	}
	return float64(hits) / float64(len(distinctive))
}
