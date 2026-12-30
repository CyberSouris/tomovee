// Package matcher orchestrates identifying media files against external
// sources (OpenSubtitles hash, TMDB) and produces catalog metadata.
package matcher

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/cybersouris/tomovee/internal/scanner"
)

// Filename_hint is the best guess at title/year/season/episode parsed from a
// file name, used to drive external searches.
type Filename_hint struct {
	Title     string
	Year      int
	Is_series bool
	Season    int
	Episode   int
}

var (
	year_re    = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	bracket_re = regexp.MustCompile(`[\[\(\{][^\]\)\}]*[\]\)\}]`)
	// year_range_re matches a release year range such as "2001-2005" (hyphen or
	// en dash). TV release folders commonly append the show's run to the show
	// name, e.g. "Some.Show.2001-2005.D5"; the whole range is a tag, not part of
	// the title.
	year_range_re = regexp.MustCompile(`\b(19\d{2}|20\d{2})\s*[-–]\s*(19\d{2}|20\d{2})\b`)
	// audio_spec_re matches an audio codec together with its channel layout,
	// e.g. "DDP5.1", "DD5 1", or "TrueHD.7.1". Dots are treated as separators,
	// so "DDP5.1" otherwise splits into two stray title words ("DDP5", "1").
	audio_spec_re = regexp.MustCompile(`(?i)\b(?:ddp|dd|dts|truehd|ac3|eac3|flac)[\s._-]*[57][\s._-]*1\b`)
	// season_only_re matches a bare season tag ("S03") that remains after a
	// season/episode pattern failed to match (e.g. a season release folder).
	season_only_re = regexp.MustCompile(`(?i)^s\d{1,3}$`)
	camel_case_re  = regexp.MustCompile(`([a-z])([A-Z])`)
	// date_stamp_re matches pure eight-digit tokens that are release date
	// stamps ("..._19520524_JonesMM"), not title content.
	date_stamp_re = regexp.MustCompile(`^\d{8}$`)
	// date_stamp_search_re locates an eight-digit release date stamp anywhere
	// in a raw name so its year can be recovered and trailing credits dropped.
	date_stamp_search_re = regexp.MustCompile(`(?:^|[^0-9])(19\d{2}|20\d{2})\d{4}(?:[^0-9]|$)`)
	// localized_movie_phrase_re finds a "ve filmu" / "v filmu" phrase that
	// separates a localized label from the original title in a file name
	// ("Super Mario Bros ve filmu The Super Mario Bros Movie").
	localized_movie_phrase_re = regexp.MustCompile(`(?i)\b(?:ve|v) filmu\b`)
)

// release_tags are scene/quality tokens that carry no title information and
// are stripped when guessing a title. The list is deliberately conservative to
// avoid deleting ordinary title words.
var release_tags = map[string]bool{
	// resolution / quality
	"480p": true, "576p": true, "720p": true, "1080p": true, "2160p": true,
	"4k": true, "8k": true, "uhd": true, "fhd": true,
	// source
	"bluray": true, "blu-ray": true, "bdrip": true, "brrip": true, "bdremux": true,
	"webrip": true, "web-dl": true, "webdl": true, "hdtv": true,
	"dvdrip": true, "hdrip": true, "remux": true, "r5": true,
	// video codec
	"x264": true, "x265": true, "h264": true, "h265": true, "hevc": true,
	"avc": true, "mpeg2": true, "xvid": true, "av1": true, "vp9": true,
	// audio codec / channels
	"aac": true, "ac3": true, "eac3": true, "dts": true, "dts-hd": true,
	"truehd": true, "atmos": true, "flac": true, "opus": true, "dolby": true,
	"dd": true, "dd5": true, "dd7": true, "ddp": true, "ddp5": true, "ddp7": true,
	// other scene markers
	"proper": true, "repack": true, "unrated": true, "remastered": true,
	"subs": true, "subbed": true, "dubbed": true, "hdr": true,
	"hdr10": true, "dv": true, "10bit": true, "sdr": true,
}

// localized_tag_words are tokens that name a locale, dubbing language, or
// release decoration rather than the title ("LADY-A-TRAMP-1-cz",
// "Lego Ledove kralovstvi - Pomsta papuchalku (CZ dabing) (ANIMOVANY)").
var localized_tag_words = map[string]bool{
	"cz": true, "cs": true, "sk": true, "en": true, "de": true, "fr": true,
	"it": true, "ru": true, "pl": true, "dub": true, "dab": true,
	"dabing": true, "titulky": true, "anim": true, "animovany": true,
	"pohádka": true, "pohadka": true, "barevně": true,
	"česká": true, "ceska": true, "upravená": true, "čr": true,
}

// Parse_filename extracts a title/year (and series info when present) from a
// media file name. It is deliberately heuristic: it strips scene release tags,
// bracketed groups, and separator noise.
func Parse_filename(name string) Filename_hint {
	base := strings.TrimSuffix(name, filepath.Ext(name))

	if episode, ok := scanner.Parse_episode_series(name); ok {
		hint := Filename_hint{
			Title:     clean_title(episode.Show_name),
			Is_series: true,
			Season:    episode.Season,
			Episode:   episode.Episode,
		}
		if year, loc := last_year(base); year > 0 && len(loc) != 0 {
			hint.Year = year
		}
		return hint
	}

	year, loc := last_year(base)
	cutoff := len(base)
	if len(loc) != 0 && loc[0] > 0 {
		cutoff = loc[0]
	} else {
		year = date_stamp_year(base)
	}
	title := clean_title(base[:cutoff])
	if title == "" {
		title = clean_title(base)
	}
	return Filename_hint{Title: title, Year: year}
}

// Parse_foldername extracts a title/year from a media folder name. Unlike
// Parse_filename it does not strip an extension, because show folders
// legitimately contain dots ("The.Office", "Breaking.Bad") that would
// otherwise be eaten as a file extension.
func Parse_foldername(name string) Filename_hint {
	// A trailing year range ("Some.Show.2001-2005.D5") ends the title before its
	// first year; without this, cutting at the last year would leave that year
	// stranded in the title ("Some Show 2001").
	if match := year_range_re.FindStringSubmatchIndex(name); len(match) != 0 && match[0] > 0 {
		if year, err := strconv.Atoi(name[match[2]:match[3]]); err == nil {
			title := clean_title(name[:match[0]])
			if title == "" {
				title = clean_title(name)
			}
			return Filename_hint{Title: title, Year: year}
		}
	}
	year, loc := last_year(name)
	cutoff := len(name)
	if len(loc) != 0 && loc[0] > 0 {
		cutoff = loc[0]
	} else {
		year = date_stamp_year(name)
	}
	title := clean_title(name[:cutoff])
	if title == "" {
		title = clean_title(name)
	}
	return Filename_hint{Title: title, Year: year}
}

// date_stamp_year recovers the release year from an eight-digit YYYYMMDD
// release date stamp such as "19520524" when no ordinary four-digit year is
// present. It returns 0 when s has no valid date stamp.
func date_stamp_year(s string) int {
	match := date_stamp_search_re.FindStringSubmatch(s)
	if len(match) < 2 {
		return 0
	}
	year, err := strconv.Atoi(match[1])
	if err != nil {
		return 0
	}
	return year
}

// last_year returns the last plausible release year in s and the location of
// its match, or 0/nil when none is found.
func last_year(s string) (int, []int) {
	matches := year_re.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return 0, nil
	}
	last := matches[len(matches)-1]
	year, err := strconv.Atoi(s[last[2]:last[3]])
	if err != nil {
		return 0, nil
	}
	return year, last
}

// split_camel_case inserts spaces at lowercase-to-uppercase boundaries, so a
// compact show folder such as "RedDwarf" also reads as "Red Dwarf". It is used
// for fallback lookup variants rather than rewriting the parsed title, so
// genuine CamelCase names ("McDonald") still match their exact spelling first.
func split_camel_case(s string) string {
	return camel_case_re.ReplaceAllString(s, "$1 $2")
}

// clean_title removes bracketed groups, separator noise, leading-dash release
// tags, known scene tags, audio specs, bare season tags, apostrophes, and
// trailing junk tokens from a raw title fragment.
func clean_title(raw string) string {
	raw = bracket_re.ReplaceAllString(raw, " ")
	raw = strings.NewReplacer(
		".", " ", "_", " ",
		"'", "", // "Dont Breathe" must match "Don't Breathe"
		"(", " ", ")", " ", "[", " ", "]", " ", "{", " ", "}", " ",
	).Replace(raw)
	raw = audio_spec_re.ReplaceAllString(raw, " ")

	fields := drop_genre_introducer(strings.Fields(raw))
	kept := make([]string, 0, len(fields))
	for i := 0; i < len(fields); i++ {
		field := fields[i]
		lower := strings.ToLower(field)
		// A two-word season label ("Season 3", "Series 2") says nothing about
		// the show's identity.
		if (lower == "season" || lower == "series") && i+1 < len(fields) && is_season_number(fields[i+1]) {
			i++
			continue
		}
		// An eight-digit release date stamp is followed by the director or
		// release-group credit ("..._19520524_JonesLT"), not title content.
		if date_stamp_re.MatchString(field) {
			break
		}
		if is_release_tag(field) || localized_tag_words[lower] {
			continue
		}
		kept = append(kept, field)
	}
	// Drop trailing junk that is not part of a title, e.g. a bare release-group
	// acronym ("… FGT") or leftover quality token, unless a single token is the
	// whole title (the Pixar movie "UP").
	for len(kept) > 1 && is_junk_suffix(kept[len(kept)-1]) {
		kept = kept[:len(kept)-1]
	}
	out := strings.Trim(strings.Join(kept, " "), " -")
	return strings.Join(strings.Fields(out), " ")
}

// drop_genre_introducer removes a "fantasy" that introduces another
// decoration token, as in "Zakletá jeskyně fantasy pohádka SK ČR", while
// keeping a real title word ("Fantasy Island").
func drop_genre_introducer(fields []string) []string {
	out := make([]string, 0, len(fields))
	for i := 0; i < len(fields); i++ {
		if fields[i] == "fantasy" && i+1 < len(fields) && is_decoration_token(fields[i+1]) {
			continue
		}
		out = append(out, fields[i])
	}
	return out
}

// is_decoration_token reports whether field names a token clean_title drops
// as release decoration.
func is_decoration_token(field string) bool {
	return localized_tag_words[strings.ToLower(field)] || date_stamp_re.MatchString(field)
}

// is_release_tag reports whether a token is a scene/quality tag or a release
// group attached to one ("x265-HODL", "-RARBG").
func is_release_tag(field string) bool {
	if strings.HasPrefix(field, "-") || season_only_re.MatchString(field) {
		return true
	}
	lower := strings.ToLower(field)
	if release_tags[lower] {
		return true
	}
	if idx := strings.IndexByte(field, '-'); idx > 0 {
		return release_tags[strings.ToLower(field[:idx])]
	}
	return false
}

func is_season_number(field string) bool {
	if field == "" || len(field) > 3 {
		return false
	}
	for _, r := range field {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// is_junk_suffix reports whether a trailing token looks like a release-group
// acronym or a leftover quality/container marker rather than a title word.
func is_junk_suffix(token string) bool {
	if len(token) < 2 || len(token) > 8 {
		return false
	}
	for _, r := range token {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

// title_lookup_variants returns fallback readings of a title for the exact
// key lookups. The first entry repeats the title; later entries add readings
// with release decoration removed, so a file name like
// "LADY-A-TRAMP-1-cz" contributes "LADY A TRAMP" and "LADY A TRAMP 1"
// (after the language tag "cz" is dropped), and "Asterix 1 - Asterix a
// Galové" also contributes the title without the leading "Asterix 1"
// collection index. Lookups try the readings in order, so the first one
// with a hit decides the match.
func title_lookup_variants(title string) []string {
	base := strings.TrimSpace(title)
	out := []string{}
	seen := map[string]bool{}
	push := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	push(base)
	// Compact CamelCase names and hyphen/ampersand separators hide the real
	// title from exact-key lookups, so derive cleaned readings from both the
	// original spelling and its CamelCase-split form.
	for _, reading := range []string{base, split_camel_case(base)} {
		append_reading_variants(reading, push)
	}
	return out
}

func append_reading_variants(reading string, push func(string)) {
	// Hyphen and ampersand splitting: "LADY-A-TRAMP" becomes
	// "LADY A TRAMP", "RoadRunner&WileECoyote" becomes
	// "RoadRunner and WileECoyote".
	split := strings.ReplaceAll(strings.ReplaceAll(reading, "&", " and "), "-", " ")
	push(split)
	// The cleaned form of the split drops release tags, locale tokens,
	// date stamps, and trailing credits.
	cleaned := clean_title(split)
	// Cut a trailing release year off, the way Parse_filename does, so
	// "Zootropolis 2016 microbes" reads as "Zootropolis".
	if year, loc := last_year(cleaned); year > 0 && len(loc) != 0 && loc[0] > 0 {
		cleaned = strings.TrimSpace(cleaned[:loc[0]])
	}
	if cleaned == "" {
		return
	}
	push(cleaned)
	fields := strings.Fields(cleaned)
	// A leading "<word> <number>" pair is a collection index
	// ("Asterix 1 Asterix a Galové").
	if len(fields) > 2 && is_alpha_token(fields[0]) && is_number_token(fields[1]) {
		push(strings.Join(fields[2:], " "))
	}
	// A trailing standalone number is often a part of the file name
	// ("LADY A TRAMP 1").
	if len(fields) > 1 && is_number_token(fields[len(fields)-1]) {
		push(strings.Join(fields[:len(fields)-1], " "))
	}
	// A leading series/collection prefix can end at a small episode number
	// before the actual episode or short title.
	for i := 1; i+1 < len(fields); i++ {
		if is_collection_number(fields[i]) && is_alpha_token(fields[i+1]) {
			push(strings.Join(fields[i+1:], " "))
			break
		}
	}
	// Character or studio prefixes are often prepended to shorts in file
	// names but absent from their IMDb titles.
	if rest := strip_character_prefix(cleaned); rest != "" {
		push(rest)
	}
	// A localized "ve filmu" phrase can join a franchise label to the actual
	// movie title; either side may be the IMDb key.
	if parts := localized_movie_phrase_re.Split(cleaned, 2); len(parts) == 2 {
		for _, part := range parts {
			fields := strings.Fields(clean_title(part))
			if len(fields) >= 2 {
				push(strings.Join(fields, " "))
			}
		}
	}
}

// character_prefixes are well-known character or studio names prepended to
// cartoon shorts in file names ("Bugs Bunny-Hare Breadth Hurry"), but not part
// of the short's own title.
var character_prefixes = []string{
	"bugs bunny",
	"warner bros",
	"warner brothers",
	"looney tunes",
	"wile e coyote",
}

func strip_character_prefix(title string) string {
	lower := strings.ToLower(title)
	for _, prefix := range character_prefixes {
		if !strings.HasPrefix(lower, prefix+" ") {
			continue
		}
		rest := strings.TrimSpace(title[len(prefix):])
		if len(strings.Fields(rest)) >= 2 {
			return rest
		}
		return ""
	}
	return ""
}

func is_collection_number(field string) bool {
	return len(field) <= 3 && is_number_token(field)
}

// is_numeric_title reports whether the title is nothing but digits and
// spaces, as in "01" or "1 900". Such names are episode/collection numbers,
// not titles, so they must not drive exact matches on their own.
func is_numeric_title(title string) bool {
	for _, r := range title {
		if r >= '0' && r <= '9' {
			continue
		}
		if unicode.IsSpace(r) {
			continue
		}
		return false
	}
	return true
}

// is_alpha_token reports whether field contains at least one letter, so a
// collection index like "Asterix 1" is told apart from a purely numeric
// fragment.
func is_alpha_token(field string) bool {
	if field == "" {
		return false
	}
	for _, r := range field {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

func is_number_token(field string) bool {
	if field == "" {
		return false
	}
	for _, r := range field {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
