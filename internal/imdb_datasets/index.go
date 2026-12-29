package imdb_datasets

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode"

	"github.com/cybersouris/tomovee/internal/scanner"
	"golang.org/x/text/unicode/norm"
)

// Result is one offline match produced by Index.Search.
type Result struct {
	Id              string
	Title           string
	Original_title  string
	Year            int
	End_year        int
	Media_type      scanner.Media_type
	Runtime_minutes int
	Genres          []string
	Rating          float64
	Votes           int
	Matched_title   string
	Fuzzy           bool // true when found through the prefix fallback, not an exact key
}

// Episode_ref links an episode's tconst to its position within a series.
type Episode_ref struct {
	Id         string
	Season     int
	Episode    int
	Is_special bool
}

// Episode_title is one offline episode of a parent series joined to its
// title.basics record. It is the batch counterpart of Episode_ref plus a
// Lookup: Episodes_titles fills these in a single query for a whole series.
type Episode_title struct {
	Season        int
	Episode       int
	Primary_title string
	Start_year    int
	Is_special    bool
}

// Index serves exact-match lookups over the IMDb datasets. It is backed by an
// indexed SQLite database (an in-memory one for programmatically built
// indexes, or a file written next to the dataset exports), so only the rows
// actually queried are ever held in RAM.
type Index struct {
	db *sql.DB
}

// New_index builds an in-memory index from parsed title.basics records. The
// returned index is otherwise identical to one built by Open.
func New_index(titles []Title) *Index {
	db, err := open_memory_db()
	if err != nil || create_schema(db) != nil || create_indexes(db) != nil {
		return &Index{}
	}
	idx := &Index{db: db}
	idx.insert_titles(titles)
	return idx
}

// Index_akas adds the alternative titles from title.akas to the search index.
// Rows that are just the original title are skipped; the deduplication in
// Search collapses any remaining overlaps.
func (idx *Index) Index_akas(akas []Akas) {
	if idx.db == nil {
		return
	}
	tx, err := idx.db.Begin()
	if err != nil {
		return
	}
	stmt, err := tx.Prepare("INSERT INTO title_aka (key, title_id, title) VALUES (?, ?, ?)")
	if err != nil {
		_ = tx.Rollback()
		return
	}
	defer stmt.Close()
	for _, aka := range akas {
		if aka.Id == "" || aka.Is_original {
			continue
		}
		key := Normalize_title(aka.Title)
		if key == "" {
			continue
		}
		if _, err := stmt.Exec(key, aka.Id, aka.Title); err != nil {
			return
		}
	}
	_ = tx.Commit()
}

// Index_episodes adds the parent → episode mapping from title.episode.
func (idx *Index) Index_episodes(episodes []Episode) {
	if idx.db == nil {
		return
	}
	tx, err := idx.db.Begin()
	if err != nil {
		return
	}
	stmt, err := tx.Prepare("INSERT INTO title_episode (id, parent_id, season, episode) VALUES (?, ?, ?, ?)")
	if err != nil {
		_ = tx.Rollback()
		return
	}
	defer stmt.Close()
	for _, ep := range episodes {
		if ep.Id == "" || ep.Parent_id == "" {
			continue
		}
		if _, err := stmt.Exec(ep.Id, ep.Parent_id, ep.Season, ep.Episode); err != nil {
			return
		}
	}
	_ = tx.Commit()
}

// Index_ratings adds the title.ratings data.
func (idx *Index) Index_ratings(ratings []Rating) {
	if idx.db == nil {
		return
	}
	tx, err := idx.db.Begin()
	if err != nil {
		return
	}
	stmt, err := tx.Prepare("INSERT INTO title_rating (id, average_rating, num_votes) VALUES (?, ?, ?)")
	if err != nil {
		_ = tx.Rollback()
		return
	}
	defer stmt.Close()
	for _, rating := range ratings {
		if rating.Id == "" {
			continue
		}
		if _, err := stmt.Exec(rating.Id, rating.Average_rating, rating.Num_votes); err != nil {
			return
		}
	}
	_ = tx.Commit()
}

func (idx *Index) insert_titles(titles []Title) {
	if idx.db == nil {
		return
	}
	tx, err := idx.db.Begin()
	if err != nil {
		return
	}
	stmt, err := tx.Prepare(`
		INSERT INTO title (id, title_type, primary_title, original_title, pri_key, orig_key,
		                   start_year, end_year, runtime_minutes, genres)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return
	}
	defer stmt.Close()
	for _, title := range titles {
		var orig_key any
		if title.Original_title != "" && title.Original_title != title.Primary_title {
			orig_key = Normalize_title(title.Original_title)
		}
		if _, err := stmt.Exec(title.Id, title.Title_type, title.Primary_title, title.Original_title,
			Normalize_title(title.Primary_title), orig_key, title.Start_year, title.End_year,
			title.Runtime_minutes, title.Genres); err != nil {
			return
		}
	}
	_ = tx.Commit()
}

// Close releases the underlying database handle. It is a no-op on indexes
// built by New_index.
func (idx *Index) Close() error {
	if idx.db == nil {
		return nil
	}
	return idx.db.Close()
}

const title_columns = `
	SELECT t.id, t.title_type, t.primary_title, t.original_title,
	       t.start_year, t.end_year, t.runtime_minutes, t.genres,
	       COALESCE(r.average_rating, 0), COALESCE(r.num_votes, 0),
	       t.primary_title AS matched_title
	FROM title t LEFT JOIN title_rating r ON r.id = t.id`

// Count returns how many catalogued titles the index holds.
func (idx *Index) Count() int {
	if idx.db == nil {
		return 0
	}
	var n int
	_ = idx.db.QueryRow(`
		SELECT COUNT(*) FROM title
		WHERE title_type IN ('movie', 'tvMovie', 'tvSpecial', 'short', 'tvSeries', 'tvMiniSeries')`).Scan(&n)
	return n
}

// Lookup returns the title record for an IMDb id (tconst form), if present.
func (idx *Index) Lookup(id string) (*Title, bool) {
	if idx.db == nil {
		return nil, false
	}
	row, err := scan_title(idx.db.QueryRow(title_columns+" WHERE t.id = ?", id))
	if err != nil {
		return nil, false
	}
	return &row.Title, true
}

// Rating returns the ratings record for an IMDb id, if present.
func (idx *Index) Rating(id string) (Rating, bool) {
	if idx.db == nil {
		return Rating{}, false
	}
	var rating Rating
	err := idx.db.QueryRow(`
		SELECT COALESCE(average_rating, 0), COALESCE(num_votes, 0)
		FROM title_rating WHERE id = ?`, id).Scan(&rating.Average_rating, &rating.Num_votes)
	if err != nil {
		return Rating{}, false
	}
	return rating, true
}

// Episodes returns the episode references of a series in dataset order.
func (idx *Index) Episodes(parent string) []Episode_ref {
	if idx.db == nil {
		return nil
	}
	rows, err := idx.db.Query(`
		SELECT id, season, episode FROM title_episode
		WHERE parent_id = ? ORDER BY rowid`, parent)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Episode_ref
	for rows.Next() {
		var ref Episode_ref
		if err := rows.Scan(&ref.Id, &ref.Season, &ref.Episode); err != nil {
			return out
		}
		ref.Is_special = ref.Season == 0
		out = append(out, ref)
	}
	return out
}

// Episode_lookup returns the episode reference for a series at the given
// season and episode numbers, if the dataset has it.
func (idx *Index) Episode_lookup(parent string, season, episode int) (Episode_ref, bool) {
	if idx.db == nil {
		return Episode_ref{}, false
	}
	var ref Episode_ref
	err := idx.db.QueryRow(`
		SELECT id, season, episode FROM title_episode
		WHERE parent_id = ? AND season = ? AND episode = ?
		LIMIT 1`, parent, season, episode).Scan(&ref.Id, &ref.Season, &ref.Episode)
	if err != nil {
		return Episode_ref{}, false
	}
	ref.Is_special = ref.Season == 0
	return ref, true
}

// Episodes_titles resolves every episode of a series in a single query. It
// returns one entry per offline title_episode row joined to its title.basics
// record, so enrichment can fill the episode titles of a whole catalog series
// without issuing a point lookup per episode.
func (idx *Index) Episodes_titles(parent string) []Episode_title {
	if idx.db == nil {
		return nil
	}
	rows, err := idx.db.Query(`
		SELECT e.season, e.episode, t.primary_title, t.start_year
		FROM title_episode e
		LEFT JOIN title t ON t.id = e.id
		WHERE e.parent_id = ?
		ORDER BY e.rowid`, parent)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Episode_title
	for rows.Next() {
		var et Episode_title
		var primary sql.NullString
		if err := rows.Scan(&et.Season, &et.Episode, &primary, &et.Start_year); err != nil {
			return out
		}
		et.Primary_title = primary.String
		et.Is_special = et.Season == 0
		out = append(out, et)
	}
	return out
}

// max_akas_per_title caps how many alternative titles one IMDb title contributes
// to the library autocomplete index; popular titles have hundreds of localized
// variants, only a small number of which are useful for search.
const max_akas_per_title = 50

// Akas_for_id returns the alternative titles (original spelling, not normalized
// keys) recorded for one IMDb id. It backs the library search index's aka
// entries for matched titles; the title_aka_title_id index keeps it an index
// seek.
func (idx *Index) Akas_for_id(ctx context.Context, id string) []string {
	if id == "" || idx.db == nil {
		return nil
	}
	rows, err := idx.db.QueryContext(ctx, `
		SELECT DISTINCT title FROM title_aka
		WHERE title_id = ? AND title != ''
		LIMIT ?`, id, max_akas_per_title)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var title string
		if err := rows.Scan(&title); err != nil {
			return out
		}
		out = append(out, title)
	}
	return out
}

// Search_titles returns titles whose normalized primary or original title
// equals the normalized query. It is the first of the two exact lookups used
// by the automatcher and the manual search; matched_title carries the title
// that actually matched so callers can score against it.
func (idx *Index) Search_titles(ctx context.Context, query string, want scanner.Media_type) []Result {
	key := Normalize_title(query)
	if key == "" || idx.db == nil {
		return nil
	}
	// Each arm uses its own index (title_pri_key / title_orig_key) so the
	// lookup stays an index seek instead of a full scan of title.
	rows, err := idx.db.QueryContext(ctx, `
		SELECT t.id, t.title_type, t.primary_title, t.original_title,
		       t.start_year, t.end_year, t.runtime_minutes, t.genres,
		       COALESCE(r.average_rating, 0), COALESCE(r.num_votes, 0),
		       t.primary_title AS matched_title
		FROM title t
		LEFT JOIN title_rating r ON r.id = t.id
		WHERE t.pri_key = ?
		UNION ALL
		SELECT t.id, t.title_type, t.primary_title, t.original_title,
		       t.start_year, t.end_year, t.runtime_minutes, t.genres,
		       COALESCE(r.average_rating, 0), COALESCE(r.num_votes, 0),
		       t.original_title AS matched_title
		FROM title t
		LEFT JOIN title_rating r ON r.id = t.id
		WHERE t.orig_key = ?`, key, key)
	if err != nil {
		return nil
	}
	return scan_results(rows, want)
}

// Search_akas returns titles whose normalized alternative title equals the
// normalized query. It is the second exact lookup, backed by title_aka_key;
// matched_title carries the aka's original spelling (not the folded lookup key)
// so callers display the real title while scoring folds it again.
func (idx *Index) Search_akas(ctx context.Context, query string, want scanner.Media_type) []Result {
	key := Normalize_title(query)
	if key == "" || idx.db == nil {
		return nil
	}
	rows, err := idx.db.QueryContext(ctx, `
		SELECT t.id, t.title_type, t.primary_title, t.original_title,
		       t.start_year, t.end_year, t.runtime_minutes, t.genres,
		       COALESCE(r.average_rating, 0), COALESCE(r.num_votes, 0),
		       a.title AS matched_title
		FROM title t
		JOIN title_aka a ON a.title_id = t.id
		LEFT JOIN title_rating r ON r.id = t.id
		WHERE a.key = ?`, key)
	if err != nil {
		return nil
	}
	return scan_results(rows, want)
}

// Search runs both exact lookups (primary/original titles and akas) and merges
// their results, keeping distinct matched titles for the same IMDb id so the
// automatcher can score every way a title matched and pick the best one. When
// the exact lookups miss or only find titles from a different decade, it falls
// back to an indexed prefix search over distinctive title tokens.
func (idx *Index) Search(query string, year int, want scanner.Media_type) []Result {
	ctx := context.Background()
	exact := merge_results(idx.Search_titles(ctx, query, want), idx.Search_akas(ctx, query, want))
	if len(exact) > 0 && (year <= 0 || has_close_year(exact, year)) {
		return exact
	}
	return merge_results(exact, idx.search_prefix(ctx, query, year, want))
}

func merge_results(a, b []Result) []Result {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]Result, 0, len(a)+len(b))
	for _, r := range a {
		key := result_key(r)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, r)
	}
	for _, r := range b {
		key := result_key(r)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, r)
	}
	return out
}

func has_close_year(results []Result, year int) bool {
	for _, r := range results {
		if r.Year > 0 && abs_year(r.Year-year) <= 3 {
			return true
		}
	}
	return false
}

func abs_year(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// Search_contains returns matches for a query whose matched spelling
// contains every token of the normalized query. It is a debug aid: a
// query like "Asterix" matches "Asterix in Britain" as well as a title
// whose normalized key is exactly "asterix".
func (idx *Index) Search_contains(ctx context.Context, query string) []Result {
	key := Normalize_title(query)
	if key == "" || idx.db == nil {
		return nil
	}
	tokens := strings.Fields(key)
	if len(tokens) == 0 {
		return nil
	}
	var out []Result
	seen := make(map[string]bool, 16)
	add := func(results []Result) {
		for _, result := range results {
			matchKey := result_key(result)
			if seen[matchKey] {
				continue
			}
			seen[matchKey] = true
			out = append(out, result)
		}
	}
	// Titles matched through their primary or original title.
	for _, clause := range []struct {
		column  string
		matched string
	}{
		{"pri_key", "t.primary_title"},
		{"orig_key", "t.original_title"},
	} {
		query, args := contains_lookup_query(clause.column, clause.matched, tokens)
		rows, err := idx.db.QueryContext(ctx, query, args...)
		if err != nil {
			continue
		}
		add(scan_all_rows(rows))
	}
	// Titles matched through an alternative title (aka).
	query, args := aka_contains_lookup_query(tokens)
	rows, err := idx.db.QueryContext(ctx, query, args...)
	if err != nil {
		return out
	}
	add(scan_all_rows(rows))
	return out
}

// contains_lookup_query builds a query selecting title rows whose key in
// column contains every token in tokens, with the given SQL expression as
// matched_title.
func contains_lookup_query(column, matched string, tokens []string) (string, []any) {
	clauses := make([]string, len(tokens))
	args := make([]any, len(tokens))
	for i, token := range tokens {
		clauses[i] = fmt.Sprintf("%s LIKE ?", column)
		args[i] = "%" + token + "%"
	}
	return fmt.Sprintf(`
SELECT t.id, t.title_type, t.primary_title, t.original_title,
       t.start_year, t.end_year, t.runtime_minutes, t.genres,
       COALESCE(r.average_rating, 0), COALESCE(r.num_votes, 0),
       %s AS matched_title
FROM title t
LEFT JOIN title_rating r ON r.id = t.id
WHERE %s
ORDER BY t.id`, matched, strings.Join(clauses, " AND ")), args
}

// aka_contains_lookup_query builds a query selecting title rows joined to
// an alternative title (aka) that contains every token in tokens.
func aka_contains_lookup_query(tokens []string) (string, []any) {
	clauses := make([]string, len(tokens))
	args := make([]any, len(tokens))
	for i, token := range tokens {
		clauses[i] = "a.key LIKE ?"
		args[i] = "%" + token + "%"
	}
	return fmt.Sprintf(`
SELECT t.id, t.title_type, t.primary_title, t.original_title,
       t.start_year, t.end_year, t.runtime_minutes, t.genres,
       COALESCE(r.average_rating, 0), COALESCE(r.num_votes, 0),
       a.title AS matched_title
FROM title t
JOIN title_aka a ON a.title_id = t.id
LEFT JOIN title_rating r ON r.id = t.id
WHERE %s
ORDER BY t.id`, strings.Join(clauses, " AND ")), args
}

// result_key identifies one way a title matched, folding the matched spelling
// so two akas that differ only in case or diacritics do not become duplicates.
func result_key(r Result) string {
	return r.Id + "\x00" + Normalize_title(r.Matched_title)
}

// scan_results converts rows from either exact lookup into Results,
// filtering by media type and de-duplicating by title id and matched title.
func scan_results(rows *sql.Rows, want scanner.Media_type) []Result {
	out := scan_all_rows(rows)
	if len(out) == 0 {
		return nil
	}
	if want != scanner.Movie && want != scanner.Series {
		return out
	}
	filtered := make([]Result, 0, len(out))
	for _, result := range out {
		if result.Media_type == want {
			filtered = append(filtered, result)
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	return filtered
}

// scan_all_rows converts rows from an exact lookup into Results,
// de-duplicating by title id and matched title, without media type
// filtering.
func scan_all_rows(rows *sql.Rows) []Result {
	defer rows.Close()
	seen := make(map[string]bool)
	var out []Result
	for rows.Next() {
		title, err := scan_title(rows)
		if err != nil {
			return out
		}
		media_type, ok := media_type_of(title.Title_type)
		if !ok {
			continue
		}
		key := title.Id + "\x00" + Normalize_title(title.Matched_title)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, result_from_title_row(title, media_type))
	}
	return out
}

func result_from_title_row(title *title_row, media_type scanner.Media_type) Result {
	return Result{
		Id:              title.Id,
		Title:           title.Primary_title,
		Original_title:  title.Original_title,
		Year:            title.Start_year,
		End_year:        title.End_year,
		Media_type:      media_type,
		Runtime_minutes: title.Runtime_minutes,
		Genres:          split_genres(title.Genres),
		Rating:          title.Average_rating,
		Votes:           title.Num_votes,
		Matched_title:   title.Matched_title,
	}
}

// Normalize_title lower-cases and reduces a title to space-separated
// alphanumeric tokens, matching how filenames are normalized during matching.
// Diacritics are folded to their base letters (NFD decomposition, combining
// marks dropped) so an accentless query matches an accented title and the other
// way round.
func Normalize_title(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteRune(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func split_genres(raw string) []string {
	raw = clean_null(raw)
	if raw == "" {
		return nil
	}
	return strings.Split(raw, ",")
}

// title_row adds the optional pieces (rating, votes) carried by title_columns.
type title_row struct {
	Title
	Average_rating float64
	Num_votes      int
	Matched_title  string
}

type row_scanner interface {
	Scan(dest ...any) error
}

func scan_title(row row_scanner) (*title_row, error) {
	var title title_row
	err := row.Scan(&title.Id, &title.Title_type, &title.Primary_title, &title.Original_title,
		&title.Start_year, &title.End_year, &title.Runtime_minutes, &title.Genres,
		&title.Average_rating, &title.Num_votes, &title.Matched_title)
	if err != nil {
		return nil, err
	}
	return &title, nil
}
