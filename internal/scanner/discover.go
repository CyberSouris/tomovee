package scanner

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"time"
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
// in the same directory with the same pattern number consecutive episodes.
// A lone "James Bond 007.mkv", or one among files numbered 1, 2, 8 and 10,
// does not form such a run, so those files stay movies. When the files sit in
// a season folder ("S02"), that folder supplies the season number.
func (w *discovery_walk) expand_absolute_numbered_episodes() {
	by_dir := make(map[string][]int)
	for i := range w.files {
		dir := filepath.Dir(w.files[i].Path)
		by_dir[dir] = append(by_dir[dir], i)
	}
	for _, idxs := range by_dir {
		groups := make(map[string][]absolute_candidate)
		var prefixes []string
		for _, idx := range idxs {
			base := strings.TrimSuffix(w.files[idx].Name, filepath.Ext(w.files[idx].Name))
			start, num, ok := standalone_episode_number(base)
			if !ok || w.files[idx].Episode != nil {
				continue
			}
			prefix := base[:start]
			if _, seen := groups[prefix]; !seen {
				prefixes = append(prefixes, prefix)
			}
			groups[prefix] = append(groups[prefix], absolute_candidate{
				idx: idx, base: base, start: start, num: num,
			})
		}
		for _, prefix := range prefixes {
			cs := groups[prefix]
			nums := make([]int, len(cs))
			for i, c := range cs {
				nums[i] = c.num
			}
			sort.Ints(nums)
			if !consecutive_numbers(nums) {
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
	if root := Series_root_of(w.files[c.idx].Path); root != w.opts.Root {
		w.files[c.idx].Series_root = root
	}
}

// consecutive_numbers reports whether the sorted numbers run
// consecutively, which needs at least two of them.
func consecutive_numbers(nums []int) bool {
	if len(nums) < 2 {
		return false
	}
	for i := 1; i < len(nums); i++ {
		if nums[i] != nums[i-1]+1 {
			return false
		}
	}
	return true
}

// absolute_candidate is one file of a directory whose name carries a
// standalone episode number after a show-name prefix.
type absolute_candidate struct {
	idx   int
	base  string
	start int
	num   int
}

func is_excluded(path string, patterns []string) bool {
	for _, p := range patterns {
		if ok, _ := filepath.Match(p, path); ok {
			return true
		}
	}
	return false
}
