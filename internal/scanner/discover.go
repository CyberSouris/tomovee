package scanner

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Discover_options configures a discovery walk.
type Discover_options struct {
	Root           string
	Min_size_bytes int64
	// Flat disables recursion, scanning only the root directory. The default
	// is a recursive walk per the specification.
	Flat bool
	// Exclude_patterns are glob patterns (relative to Root) whose matches are
	// skipped.
	Exclude_patterns []string
}

// Found_file is a single discoverable media file.
type Found_file struct {
	Path       string
	Name       string
	Size_bytes int64
	Mtime      time.Time
	Episode    *Episode_hint
	Media_type Media_type
	Is_special bool
	// Series_root is the directory that names the series containing this file
	// (its show folder, outside any Season/Specials folders). Empty when the
	// file lives directly in the library root, meaning the title comes from the
	// file name instead.
	Series_root string
}

// Discover walks Root and returns all files classified as usable content
// (movie or series episode). Permission errors are collected and returned
// alongside the partial result rather than aborting the walk.
func Discover(ctx context.Context, opts Discover_options) ([]Found_file, error) {
	if opts.Root == "" {
		return nil, fmt.Errorf("scanner: root must not be empty")
	}
	root, err := filepath.Abs(opts.Root)
	if err != nil {
		return nil, err
	}
	w := &discovery_walk{ctx: ctx, root: root, opts: opts, excl: resolve_excludes(opts)}
	if err := filepath.WalkDir(root, w.visit); err != nil {
		return w.files, err
	}
	w.expand_absolute_numbered_episodes()
	if len(w.errs) > 0 {
		sort.Strings(w.errs)
		return w.files, fmt.Errorf("discovery reported %d problem(s): %s", len(w.errs), strings.Join(w.errs, "; "))
	}
	return w.files, nil
}

type discovery_walk struct {
	ctx   context.Context
	root  string
	opts  Discover_options
	excl  []string
	files []Found_file
	errs  []string
}

func resolve_excludes(opts Discover_options) []string {
	var excl []string
	for _, p := range opts.Exclude_patterns {
		abs, err := filepath.Abs(filepath.Join(opts.Root, p))
		if err != nil {
			continue
		}
		excl = append(excl, abs)
	}
	return excl
}

func (w *discovery_walk) visit(path string, d fs.DirEntry, err error) error {
	if err != nil {
		w.errs = append(w.errs, fmt.Sprintf("%s: %v", path, err))
		return nil
	}
	if w.ctx != nil {
		if cerr := w.ctx.Err(); cerr != nil {
			return cerr
		}
	}
	name := d.Name()
	if d.IsDir() {
		if name == "." || name == ".." {
			return nil
		}
		if strings.HasPrefix(name, ".") {
			return filepath.SkipDir
		}
		if w.opts.Flat && path != w.root {
			return filepath.SkipDir
		}
		return nil
	}
	if strings.HasPrefix(name, ".") || is_excluded(path, w.excl) {
		return nil
	}
	return w.add_file(path, name, d)
}

func (w *discovery_walk) add_file(path, name string, d fs.DirEntry) error {
	info, err := d.Info()
	if err != nil {
		w.errs = append(w.errs, fmt.Sprintf("%s: %v", path, err))
		return nil
	}
	classified := Classify(name, info.Size(), w.opts.Min_size_bytes)
	if classified.Kind == Video && classified.Type == Movie {
		if hint, ok := episode_hint_of_folder(path, w.root); ok {
			classified = Classified{Kind: Video, Type: Series, Episode: hint}
		}
	}
	if classified.Kind != Video {
		return nil
	}
	series_root := ""
	if classified.Type == Series {
		if root := Series_root_of(path); root != w.opts.Root {
			series_root = root
		}
	}
	w.files = append(w.files, Found_file{
		Path:        path,
		Name:        name,
		Size_bytes:  info.Size(),
		Mtime:       info.ModTime(),
		Episode:     classified.Episode,
		Media_type:  classified.Type,
		Is_special:  classified.Episode != nil && classified.Episode.Is_special,
		Series_root: series_root,
	})
	return nil
}

// expand_absolute_numbered_episodes promotes files whose names carry a
// standalone episode number after a show name (as in "Show 01 [1080p x265]",
// "Show (48) Episode Title", or "Show-05_Episode") to episodes when the files
// in the same directory with the same pattern number form a run of consecutive
// episodes. Duplicate releases of one episode, and occasional missing
// episodes, are tolerated; a lone "James Bond 007.mkv", or one among files
// numbered 1, 2 and 8, does not form such a run, so those files stay movies.
// When the files sit in a season folder ("S02"), that folder supplies the
// season number. Bare-number file names ("01.avi") carry no show name of
// their own, so they are only promoted inside a named folder, where the
// folder provides the series context.
func (w *discovery_walk) expand_absolute_numbered_episodes() {
	by_dir := make(map[string][]int)
	for i := range w.files {
		dir := filepath.Dir(w.files[i].Path)
		by_dir[dir] = append(by_dir[dir], i)
	}
	for dir, idxs := range by_dir {
		groups := make(map[string][]absolute_candidate)
		var prefixes []string
		for _, idx := range idxs {
			base := strings.TrimSuffix(w.files[idx].Name, filepath.Ext(w.files[idx].Name))
			start, num, ok := standalone_episode_number(base)
			if w.files[idx].Episode != nil {
				continue
			}
			titled := false
			if !ok {
				// Bare numeric names like "01.avi" carry no show-name prefix, so
				// the normal standalone-number rule skips them. Keep them as
				// candidates; promotion below only accepts them inside a named
				// folder when they form a numbered sequence.
				n, bare := bare_episode_number(base)
				if !bare {
					// "3.Episode title.avi" / "23 Episode title.avi": a leading
					// number followed by the episode title, common in numbered
					// collections. The empty prefix makes it a bare-prefix candidate,
					// so it needs a named folder and a real numbered sequence.
					n, is_titled := leading_titled_episode_number(base)
					if !is_titled {
						continue
					}
					start, num, titled = 0, n, true
				} else {
					start, num = 0, n
				}
			} else {
				titled = episode_title_after_number(base, start)
			}
			prefix := base[:start]
			if _, seen := groups[prefix]; !seen {
				prefixes = append(prefixes, prefix)
			}
			groups[prefix] = append(groups[prefix], absolute_candidate{
				idx: idx, base: base, start: start, num: num, titled: titled,
			})
		}
		for _, prefix := range prefixes {
			cs := groups[prefix]
			nums := make([]int, len(cs))
			for i, c := range cs {
				nums[i] = c.num
			}
			sort.Ints(nums)
			bare := is_bare_number_prefix(prefix)
			// A bare-number file ("01.avi") carries no show name of its own, so
			// it is only an episode when a named show folder provides context.
			if bare && dir == w.root {
				continue
			}
			// A collection can legitimately have gaps (missing episodes), so
			// a mostly-consecutive run is accepted too. A sparse set whose
			// files all carry an episode title after the number is accepted
			// the same way: the titles prove one show even when most
			// episodes are missing from disk.
			if !consecutive_numbers(nums) && !numbered_sequence(nums, bare) && !titled_numbered_sequence(cs) {
				continue
			}
			for _, c := range cs {
				w.promote_absolute_episode(c)
			}
		}
	}
}

// promote_absolute_episode files one confirmed consecutive-numbered release
// as an episode, taking the season from its container folder when present.
func (w *discovery_walk) promote_absolute_episode(c absolute_candidate) {
	hint := absolute_episode_hint(c.base, c.start, c.num)
	if season, ok := Season_of(w.files[c.idx].Path); ok {
		hint.Season = season
		if season == 0 {
			hint.Is_special = true
		}
	}
	w.files[c.idx].Episode = hint
	w.files[c.idx].Is_special = hint.Is_special
	w.files[c.idx].Media_type = Series
	if root := Series_root_of(w.files[c.idx].Path); root != w.root {
		w.files[c.idx].Series_root = root
	}
}

// consecutive_numbers reports whether the sorted numbers form a run of at
// least two distinct values with no gaps. Duplicates are allowed so that the
// same episode released as multiple files is still recognized.
func consecutive_numbers(nums []int) bool {
	if len(nums) < 2 {
		return false
	}
	distinct := distinct_sorted(nums)
	if len(distinct) < 2 {
		return false
	}
	for i := 1; i < len(distinct); i++ {
		if distinct[i] != distinct[i-1]+1 {
			return false
		}
	}
	return true
}

// numbered_sequence reports whether the sorted nums form a mostly-consecutive
// numbered run: a clear stretch of adjacent numbers, with missing episodes
// allowed. Bare-number filenames ("01.avi") need a longer adjacent stretch
// because the show name comes from the containing folder rather than the file;
// a named prefix ("Dynotrax 01 - Ty a Revvit") already proves the files
// belong together, so its gap allowance is looser.
func numbered_sequence(nums []int, bare bool) bool {
	distinct := distinct_sorted(nums)
	if len(distinct) < 2 {
		return false
	}
	adjacent, gaps := 0, 0
	for i := 1; i < len(distinct); i++ {
		switch distinct[i] - distinct[i-1] {
		case 1:
			adjacent++
		default:
			gaps++
		}
	}
	if bare {
		return adjacent >= 3 && gaps <= (len(distinct)-1)/2
	}
	return adjacent >= 2 && gaps*4 <= len(distinct)
}

// titled_numbered_sequence reports whether cs form a sparse but titled
// episode run: every file carries an episode title after its number, there
// are at least three distinct numbers, and at least one adjacent pair ties
// them together. A partial collection holding only some episodes ("Show 01
// Alpha Tale", "Show 06 Beta Tale", "Show 09 Gamma Tale", "Show 10 Delta
// Tale") passes, while two titled movies or an untitled sparse set of sequel
// parts do not.
func titled_numbered_sequence(cs []absolute_candidate) bool {
	nums := make([]int, len(cs))
	for i, c := range cs {
		if !c.titled {
			return false
		}
		nums[i] = c.num
	}
	sort.Ints(nums)
	distinct := distinct_sorted(nums)
	if len(distinct) < 3 {
		return false
	}
	for i := 1; i < len(distinct); i++ {
		if distinct[i] == distinct[i-1]+1 {
			return true
		}
	}
	return false
}

// episode_title_after_number reports whether the text after the episode
// number at start is an episode title ("Show 01 Alpha Tale", "Show (48)
// Episode Title") rather than nothing or a release tag ("Show 01 [1080p
// x265]", "Show 01 1080p").
func episode_title_after_number(base string, start int) bool {
	i := start
	for i < len(base) && is_ascii_digit(base[i]) {
		i++
	}
	for i < len(base) {
		c := base[i]
		if c == '[' || c == '(' {
			return false // a bracketed group after the number is a release tag
		}
		if is_ascii_alnum(c) || c >= 0x80 {
			break
		}
		i++
	}
	token := ""
	for _, r := range base[i:] {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			break
		}
		token += string(r)
	}
	if token == "" || is_release_tag_token(token) {
		return false
	}
	for _, r := range token {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// release_tag_tokens are scene/quality tokens that can follow an episode
// number without naming an episode.
var release_tag_tokens = map[string]bool{
	"x264": true, "x265": true, "h264": true, "h265": true, "hevc": true,
	"avc": true, "webrip": true, "bluray": true, "bdrip": true, "hdtv": true,
	"dvdrip": true, "aac": true, "ac3": true, "dts": true, "mp3": true,
	"remux": true, "dubbed": true, "subbed": true,
}

func is_release_tag_token(token string) bool {
	lower := strings.ToLower(token)
	if release_tag_tokens[lower] {
		return true
	}
	if !strings.HasSuffix(lower, "p") {
		return false
	}
	digits := strings.TrimSuffix(lower, "p")
	if len(digits) < 3 {
		return false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func distinct_sorted(nums []int) []int {
	if len(nums) == 0 {
		return nil
	}
	out := make([]int, 0, len(nums))
	for _, n := range nums {
		if len(out) == 0 || out[len(out)-1] != n {
			out = append(out, n)
		}
	}
	return out
}

// is_bare_number_prefix reports whether the text before a detected episode
// number carries no real show-name content (e.g. "01.avi" -> "", " 01.avi" -> " ").
func is_bare_number_prefix(prefix string) bool {
	return strings.Trim(prefix, " \t\n\r-_.[](){}") == ""
}

// leading_titled_episode_number recognises a file whose name starts with an
// episode number followed by the episode title ("3.Pani tvorstva",
// "23 Jak Sebestovi prijeli na vikend"). The number is 1-3 digits at the very
// start, followed by a separator and text that contains a letter. Names that
// carry a release year are left alone, so movie titles like "12 Angry Men
// (1957)" or "9 (2009)" are not mistaken for episodes. Like bare numeric names,
// these are only promoted when a named folder provides the series context and
// the files form a numbered sequence.
func leading_titled_episode_number(base string) (int, bool) {
	i := 0
	for i < len(base) && is_ascii_digit(base[i]) {
		i++
	}
	if i == 0 || i > 3 {
		return 0, false
	}
	if i >= len(base) || is_ascii_alnum(base[i]) {
		return 0, false
	}
	j := i
	for j < len(base) && !is_ascii_alnum(base[j]) {
		j++
	}
	if j >= len(base) {
		return 0, false
	}
	has_letter := false
	for _, r := range base[j:] {
		if unicode.IsLetter(r) {
			has_letter = true
			break
		}
	}
	if !has_letter {
		return 0, false
	}
	if year_in_name_re.MatchString(base) {
		return 0, false
	}
	n, err := strconv.Atoi(base[:i])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// bare_episode_number parses a file name that consists solely of a 1-3 digit
// episode number (with optional surrounding separators), such as "01.avi".
// Numbers of four or more digits are left alone so a film like "1917.mkv" is
// never mistaken for an episode.
func bare_episode_number(base string) (int, bool) {
	s := strings.Trim(base, " \t\n\r-_.[](){}")
	if len(s) == 0 || len(s) > 3 {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// absolute_candidate is one file of a directory whose name carries a
// standalone episode number after a show-name prefix.
type absolute_candidate struct {
	idx    int
	base   string
	start  int
	num    int
	titled bool // an episode title follows the number ("Show 01 Alpha Tale")
}

func is_excluded(path string, patterns []string) bool {
	for _, p := range patterns {
		if ok, _ := filepath.Match(p, path); ok {
			return true
		}
	}
	return false
}
