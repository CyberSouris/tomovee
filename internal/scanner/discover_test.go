package scanner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func write_file(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func build_tree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write_file(t, filepath.Join(root, "Movie.2020.1080p.mkv"), 2048)
	write_file(t, filepath.Join(root, "Show.S01E02.720p.mkv"), 2048)
	write_file(t, filepath.Join(root, "sample.mkv"), 2048)
	write_file(t, filepath.Join(root, "tiny.mkv"), 10)
	write_file(t, filepath.Join(root, ".hidden.mkv"), 2048)
	write_file(t, filepath.Join(root, ".hidden_dir", "inside.mkv"), 2048)
	write_file(t, filepath.Join(root, "sub", "Nested.Movie.2019.mkv"), 2048)
	write_file(t, filepath.Join(root, "sub", "deep", "Deeper.2018.mkv"), 2048)
	write_file(t, filepath.Join(root, "notes.txt"), 2048)
	return root
}

func names_of(files []Found_file) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.Name)
	}
	sort.Strings(out)
	return out
}

func has_name(files []Found_file, name string) bool {
	for _, f := range files {
		if f.Name == name {
			return true
		}
	}
	return false
}

func Test_discover_recursive_default(t *testing.T) {
	root := build_tree(t)
	files, err := Discover(context.Background(), Discover_options{Root: root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	got := names_of(files)
	want := []string{"Deeper.2018.mkv", "Movie.2020.1080p.mkv", "Nested.Movie.2019.mkv", "Show.S01E02.720p.mkv", "tiny.mkv"}
	if len(got) != len(want) {
		t.Fatalf("names = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("names = %v, want %v", got, want)
		}
	}

	for _, f := range files {
		switch f.Name {
		case "Show.S01E02.720p.mkv":
			if f.Media_type != Series || f.Episode == nil || f.Episode.Season != 1 || f.Episode.Episode != 2 {
				t.Errorf("series classification wrong: %+v", f)
			}
		case "Movie.2020.1080p.mkv", "Nested.Movie.2019.mkv", "Deeper.2018.mkv", "tiny.mkv":
			if f.Media_type != Movie {
				t.Errorf("%s should be a movie, got %v", f.Name, f.Media_type)
			}
		}
	}
}

// Files in one directory whose names carry standalone numbers after a show
// name (as in "Some Group] Show 01 [1080p x265]") become episodes only when the
// numbers run consecutively; a lone "James Bond 007.mkv" or a set numbered
// 1, 2, 007, 8 and 10 does not.
func Test_discover_promotes_consecutive_absolute_numbered_files(t *testing.T) {
	root := t.TempDir()
	for i := 1; i <= 3; i++ {
		name := fmt.Sprintf("Some Group] Some Show %02d [1080p x265].mkv", i)
		write_file(t, filepath.Join(root, "Some Show", name), 2048)
	}
	write_file(t, filepath.Join(root, "James Bond 007.mkv"), 2048)
	for _, name := range []string{"Part 1.mkv", "Part 2.mkv", "Part 007.mkv", "Part 8.mkv", "Part 10.mkv"} {
		write_file(t, filepath.Join(root, "Parts", name), 2048)
	}

	files, err := Discover(context.Background(), Discover_options{Root: root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}

	for i, name := range []string{
		"Some Group] Some Show 01 [1080p x265].mkv",
		"Some Group] Some Show 02 [1080p x265].mkv",
		"Some Group] Some Show 03 [1080p x265].mkv",
	} {
		f := find_file_by_name(files, name)
		if f == nil {
			t.Fatalf("%s not discovered", name)
		}
		if f.Media_type != Series || f.Episode == nil || f.Episode.Episode != i+1 {
			t.Errorf("%s = %v, want a series episode %d", name, f, i+1)
		}
	}
	for _, name := range []string{
		"James Bond 007.mkv",
		"Part 1.mkv", "Part 2.mkv", "Part 007.mkv", "Part 8.mkv", "Part 10.mkv",
	} {
		f := find_file_by_name(files, name)
		if f == nil {
			t.Fatalf("%s not discovered", name)
		}
		if f.Media_type != Movie || f.Episode != nil {
			t.Errorf("%s = %v, want a movie without an episode", name, f)
		}
	}
}

// Releases that put the absolute episode number in parentheses after the show
// name ("Some Show (48) Episode Title (Some Tag)") or after a dash and before
// an underscore ("SomeShow&SomeOther-05_SomeEpisodeTitle") are recognized when
// the numbers in the directory run consecutively. A season folder supplies the
// season; four-digit years and gaps stay movies.
func Test_discover_promotes_parenthesized_and_dash_numbered_episodes(t *testing.T) {
	root := t.TempDir()
	season_dir := filepath.Join(root, "Shows", "Some Show", "S02")
	for i := 47; i <= 49; i++ {
		name := fmt.Sprintf("Some Show (%d) Some Episode Title (Some Tag).mp4", i)
		write_file(t, filepath.Join(season_dir, name), 2048)
	}
	cartoons := filepath.Join(root, "Cartoons")
	for i := 5; i <= 7; i++ {
		name := fmt.Sprintf("SomeShow&SomeOther-%02d_SomeEpisodeTitle.mp4", i)
		write_file(t, filepath.Join(cartoons, name), 2048)
	}
	write_file(t, filepath.Join(root, "Other", "SomeShow&SomeOther-10_SomeEpisodeTitle.mp4"), 2048)
	write_file(t, filepath.Join(root, "Special (1998).mkv"), 2048)
	write_file(t, filepath.Join(root, "Special (1999).mkv"), 2048)

	files, err := Discover(context.Background(), Discover_options{Root: root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	for i := 47; i <= 49; i++ {
		assert_series_episode(t, files, fmt.Sprintf("Some Show (%d) Some Episode Title (Some Tag).mp4", i), 2, i)
	}
	for i := 5; i <= 7; i++ {
		assert_series_episode(t, files, fmt.Sprintf("SomeShow&SomeOther-%02d_SomeEpisodeTitle.mp4", i), 1, i)
	}
	for _, name := range []string{
		"SomeShow&SomeOther-10_SomeEpisodeTitle.mp4",
		"Special (1998).mkv", "Special (1999).mkv",
	} {
		assert_movie_file(t, files, name)
	}
}

func assert_series_episode(t *testing.T, files []Found_file, name string, season, episode int) {
	t.Helper()
	f := find_file_by_name(files, name)
	if f == nil {
		t.Fatalf("%s not discovered", name)
	}
	if f.Media_type != Series || f.Episode == nil || f.Episode.Season != season || f.Episode.Episode != episode {
		t.Errorf("%s = %+v, want a series S%dE%d", name, f, season, episode)
	}
}

func assert_movie_file(t *testing.T, files []Found_file, name string) {
	t.Helper()
	f := find_file_by_name(files, name)
	if f == nil {
		t.Fatalf("%s not discovered", name)
	}
	if f.Media_type != Movie || f.Episode != nil {
		t.Errorf("%s = %+v, want a movie without an episode", name, f)
	}
}

func find_file_by_name(files []Found_file, name string) *Found_file {
	for i := range files {
		if files[i].Name == name {
			return &files[i]
		}
	}
	return nil
}

func Test_discover_sets_series_root(t *testing.T) {
	root := t.TempDir()
	write_file(t, filepath.Join(root, "Show.Name", "Season 1", "Show.S01E01.mkv"), 2048)
	write_file(t, filepath.Join(root, "Flat.Show.S01E02.mkv"), 2048)

	files, err := Discover(context.Background(), Discover_options{Root: root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}

	with_root := 0
	for _, f := range files {
		if f.Name == "Show.S01E01.mkv" {
			with_root++
			want := filepath.Join(root, "Show.Name")
			if f.Series_root != want {
				t.Errorf("Series_root = %q, want %q", f.Series_root, want)
			}
		}
		if f.Name == "Flat.Show.S01E02.mkv" && f.Series_root != "" {
			t.Errorf("flat episode at library root should have no series root, got %q", f.Series_root)
		}
	}
	if with_root != 1 {
		t.Fatalf("nested episode not discovered, files = %v", names_of(files))
	}
}

func Test_discover_skips_hidden_and_junk(t *testing.T) {
	root := build_tree(t)
	files, err := Discover(context.Background(), Discover_options{Root: root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	for _, name := range []string{"sample.mkv", "notes.txt", ".hidden.mkv", "inside.mkv"} {
		if has_name(files, name) {
			t.Errorf("discovery should have skipped %q", name)
		}
	}
}

func Test_discover_exclude_patterns(t *testing.T) {
	root := build_tree(t)
	files, err := Discover(context.Background(), Discover_options{
		Root:             root,
		Exclude_patterns: []string{"*.txt", "sub/deep/*", "Show*"},
	})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	for _, name := range []string{"notes.txt", "Deeper.2018.mkv", "Show.S01E02.720p.mkv"} {
		if has_name(files, name) {
			t.Errorf("%q should have been excluded", name)
		}
	}
	if !has_name(files, "Nested.Movie.2019.mkv") {
		t.Error("excluding sub/deep/* should leave the rest of sub/ alone")
	}
}

func Test_is_excluded_matches_the_whole_relative_path(t *testing.T) {
	patterns := []string{"*.txt", "sub/deep/*"}
	for path, want := range map[string]bool{
		"notes.txt":      true,
		"sub/deep/a.mkv": true,
		"sub/other.mkv":  false,
		"movie.mkv":      false,
		"a.txt.bak":      false,
	} {
		if got := is_excluded(path, patterns); got != want {
			t.Errorf("is_excluded(%q) = %v, want %v", path, got, want)
		}
	}
	// No patterns means nothing is excluded.
	if is_excluded("anything.mkv", nil) {
		t.Error("a path must not be excluded without patterns")
	}
}

func Test_discover_size_filter(t *testing.T) {
	root := build_tree(t)
	files, err := Discover(context.Background(), Discover_options{Root: root, Min_size_bytes: 1000})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if has_name(files, "tiny.mkv") {
		t.Error("tiny.mkv should be filtered by size")
	}
	if !has_name(files, "Movie.2020.1080p.mkv") {
		t.Error("large movie should pass size filter")
	}
}

func Test_discover_flat(t *testing.T) {
	root := build_tree(t)
	files, err := Discover(context.Background(), Discover_options{Root: root, Flat: true})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if has_name(files, "Nested.Movie.2019.mkv") || has_name(files, "Deeper.2018.mkv") {
		t.Errorf("flat discovery should not descend: %v", names_of(files))
	}
	if !has_name(files, "Movie.2020.1080p.mkv") {
		t.Errorf("expected root-level movie, got %v", names_of(files))
	}
}

func Test_discover_missing_root_is_error(t *testing.T) {
	if _, err := Discover(context.Background(), Discover_options{Root: filepath.Join(t.TempDir(), "nope")}); err == nil {
		t.Fatal("expected error for missing root")
	}
}

func Test_discover_empty_root_is_error(t *testing.T) {
	if _, err := Discover(context.Background(), Discover_options{}); err == nil {
		t.Fatal("expected error for empty root")
	}
}

func Test_discover_duplicate_numbered_episodes_with_season_folder(t *testing.T) {
	root := t.TempDir()
	season := filepath.Join(root, "Example Show", "S02")
	// Two language releases of the same episodes, plus a gap (no 4).
	for num := 1; num <= 5; num++ {
		if num == 4 {
			continue
		}
		for _, lang := range []string{"SK dabing", "CZ titulky"} {
			name := fmt.Sprintf("Example Show (%02d) Story %d (%s).mp4", num, num, lang)
			write_file(t, filepath.Join(season, name), 2048)
		}
	}
	files, err := Discover(context.Background(), Discover_options{Root: root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	for num := 1; num <= 5; num++ {
		if num == 4 {
			continue
		}
		for _, lang := range []string{"SK dabing", "CZ titulky"} {
			name := fmt.Sprintf("Example Show (%02d) Story %d (%s).mp4", num, num, lang)
			assert_series_episode(t, files, name, 2, num)
			if got := find_file_by_name(files, name).Series_root; got != filepath.Join(root, "Example Show") {
				t.Errorf("Series_root = %q, want the show folder", got)
			}
		}
	}
}

func Test_discover_bare_numbered_episodes_in_show_folder(t *testing.T) {
	root := t.TempDir()
	show := filepath.Join(root, "Bare Number Show")
	for _, num := range []int{1, 2, 3, 4, 7, 10, 13} {
		write_file(t, filepath.Join(show, fmt.Sprintf("%02d.avi", num)), 2048)
	}
	files, err := Discover(context.Background(), Discover_options{Root: root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	for _, num := range []int{1, 2, 3, 4, 7, 10, 13} {
		name := fmt.Sprintf("%02d.avi", num)
		assert_series_episode(t, files, name, 1, num)
		if got := find_file_by_name(files, name).Series_root; got != show {
			t.Errorf("Series_root = %q, want %q", got, show)
		}
	}
}

func Test_discover_bare_numbers_at_root_and_year_names_stay_movies(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"01.avi", "02.avi", "1917.mkv", "1918.mkv"} {
		write_file(t, filepath.Join(root, name), 2048)
	}
	files, err := Discover(context.Background(), Discover_options{Root: root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	for _, name := range []string{"01.avi", "02.avi", "1917.mkv", "1918.mkv"} {
		assert_movie_file(t, files, name)
	}
}

func Test_discover_leading_numbered_titled_files_in_show_folder(t *testing.T) {
	root := t.TempDir()
	show := filepath.Join(root, "Synthetic Numbered Show")
	names := []string{
		"1. Alpha Tale.avi",
		"2. Beta Tale.avi",
		"3 Gamma Tale.avi",
		"4. Delta Tale.avi",
	}
	for _, name := range names {
		write_file(t, filepath.Join(show, name), 2048)
	}
	write_file(t, filepath.Join(root, "Solo Folder", "7. Lone Tale.avi"), 2048)

	files, err := Discover(context.Background(), Discover_options{Root: root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	for i, name := range names {
		assert_series_episode(t, files, name, 1, i+1)
		f := find_file_by_name(files, name)
		if f.Series_root != show {
			t.Errorf("Series_root = %q, want %q", f.Series_root, show)
		}
	}
	assert_movie_file(t, files, "7. Lone Tale.avi")
}

func Test_discover_leading_numbered_titled_files_need_context_and_sequence(t *testing.T) {
	root := t.TempDir()
	show := filepath.Join(root, "Synthetic Year Show")
	for _, name := range []string{"1. Synthetic Tale (2001).mkv", "2. Synthetic Tale (2002).mkv"} {
		write_file(t, filepath.Join(show, name), 2048)
	}
	for _, name := range []string{"1. Root Tale.avi", "2. Root Tale.avi", "3. Root Tale.avi"} {
		write_file(t, filepath.Join(root, name), 2048)
	}
	files, err := Discover(context.Background(), Discover_options{Root: root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	for _, name := range []string{
		"1. Synthetic Tale (2001).mkv",
		"2. Synthetic Tale (2002).mkv",
		"1. Root Tale.avi",
		"2. Root Tale.avi",
		"3. Root Tale.avi",
	} {
		assert_movie_file(t, files, name)
	}
}

// A show collection holding only some of its episodes (01, 06, 09, 10) is
// sparse, so the consecutive-run tests reject it; the episode title following
// the number is what marks these files as episodes of one show.
func Test_discover_promotes_sparse_titled_numbered_files(t *testing.T) {
	root := t.TempDir()
	show := filepath.Join(root, "Synthetic Meadow Show")
	names := []string{
		"Synthetic Meadow Show 01 Alpha Tale.mkv",
		"Synthetic Meadow Show 06 Beta Tale.mkv",
		"Synthetic Meadow Show 09 Gamma Tale.mkv",
		"Synthetic Meadow Show 10 Delta Tale.mkv",
	}
	for _, name := range names {
		write_file(t, filepath.Join(show, name), 2048)
	}
	parts := filepath.Join(root, "Synthetic Parts")
	for _, name := range []string{
		"Part 01 [1080p].mkv",
		"Part 06 [1080p].mkv",
		"Part 09 [1080p].mkv",
		"Part 10 [1080p].mkv",
	} {
		write_file(t, filepath.Join(parts, name), 2048)
	}
	write_file(t, filepath.Join(show, "Synthetic Meadow Show 20 Epsilon Tale.mkv"), 2048)

	files, err := Discover(context.Background(), Discover_options{Root: root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	for i, episode := range []int{1, 6, 9, 10} {
		name := names[i]
		assert_series_episode(t, files, name, 1, episode)
		if got := find_file_by_name(files, name).Series_root; got != show {
			t.Errorf("Series_root = %q, want %q", got, show)
		}
	}
	assert_series_episode(t, files, "Synthetic Meadow Show 20 Epsilon Tale.mkv", 1, 20)
	for _, name := range []string{
		"Part 01 [1080p].mkv",
		"Part 06 [1080p].mkv",
		"Part 09 [1080p].mkv",
		"Part 10 [1080p].mkv",
	} {
		assert_movie_file(t, files, name)
	}
}

// A show folder named with a season range ("1 - 3. series (XX)[TVRip]") over
// per-season folders must stay the series root: the "- 3." in the show name
// is not an episode folder, only the numbered season folder below it is.
func Test_discover_series_root_stops_at_season_range_show_folder(t *testing.T) {
	root := t.TempDir()
	show := filepath.Join(root, "Synthetic Range Show 1 - 3. series (XX)[TVRip]")
	season := filepath.Join(show, "1.series (2001 - 2002) 3 episodes")
	names := []string{
		"1x01.First Tale.avi",
		"1x02.Second Tale.avi",
		"1x03.Third Tale.avi",
	}
	for _, name := range names {
		write_file(t, filepath.Join(season, name), 2048)
	}

	files, err := Discover(context.Background(), Discover_options{Root: root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	for i, name := range names {
		assert_series_episode(t, files, name, 1, i+1)
		if got := find_file_by_name(files, name).Series_root; got != show {
			t.Errorf("Series_root = %q, want %q", got, show)
		}
	}
}
