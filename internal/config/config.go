// Package config loads, validates, and normalizes Tomovee's YAML configuration.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config is the top-level application configuration. It is the merged result
// of built-in defaults, an optional YAML file, and any applied overrides.
type Config struct {
	Database_path    string `yaml:"database_path"`
	Poster_cache_dir string `yaml:"poster_cache_dir"`
	Listen           string `yaml:"listen"`
	// Libraries names the media folders to scan, keyed by a human-readable
	// name. Each entry is a library: stored file paths are relative to its
	// root and a single library can be re-scanned independently.
	Libraries map[string]string `yaml:"libraries"`
	Api       Api_config        `yaml:"api"`
	// Watch_enabled is the default for newly registered libraries and the
	// master switch for the folder watcher. Individual libraries persist their
	// own enabled state to the database and can be changed from the web UI.
	Watch_enabled bool `yaml:"watch_enabled"`
	// Match_on_start controls whether the server runs a full background
	// matching pass over the catalog at boot. Building the IMDb datasets
	// index and hitting TMDB for every unmatched entry is expensive, so
	// this is opt-in: leave it false to just start serving and launch a
	// matching run from the web UI or the API when convenient.
	Match_on_start bool          `yaml:"match_on_start"`
	Stream         Stream_config `yaml:"stream"`
	Scan           Scan_config   `yaml:"scan"`
	// Imdb_datasets_path optionally points at a directory holding IMDb dataset
	// exports (title.basics.tsv.gz with optional title.akas.tsv.gz,
	// title.episode.tsv.gz, and title.ratings.tsv.gz) used for offline,
	// network-free matching. A single title.basics.tsv(.gz) file is also
	// accepted.
	Imdb_datasets_path string `yaml:"imdb_datasets_path"`
	// Log_level sets the minimum log verbosity printed to stderr: one of
	// debug, info, warn, error. Debug enables per-file matching diagnostics
	// (parsed titles, candidate scores, threshold verdicts) which are hidden by
	// default.
	Log_level string `yaml:"log_level"`
}

// log_levels are the accepted Log_level values.
var log_levels = map[string]bool{
	"debug": true, "info": true, "warn": true, "error": true,
}

// Api_config holds credentials and settings for the external matching APIs.
type Api_config struct {
	Tmdb_key                 string `yaml:"tmdb_key"`
	Opensubtitles_api_key    string `yaml:"opensubtitles_api_key"`
	Opensubtitles_username   string `yaml:"opensubtitles_username"`
	Opensubtitles_password   string `yaml:"opensubtitles_password"`
	Opensubtitles_user_agent string `yaml:"opensubtitles_user_agent"`
}

// Scan_config tunes the scanning pipeline.
type Scan_config struct {
	Quality_subdir_min_size int `yaml:"quality_subdir_min_size"`
	Min_file_size_mb        int `yaml:"min_file_size_mb"`
}

// Stream_config tunes how video files are delivered to the browser.
type Stream_config struct {
	// Transcode controls whether and how served files are converted for the
	// browser. Most players can demux MP4/H.264/AAC natively but struggle with
	// others (e.g. an MKV container holding H.265+AAC plays with no audio).
	// Modes:
	//   - none: serve the file as-is (default; no ffmpeg needed).
	//   - container: remux into an MP4 container, copying the video streams and
	//     re-encoding audio to AAC when it uses a codec browsers cannot decode
	//     (fast; needs ffmpeg).
	//   - live: re-encode on the fly to H.264/AAC with the fastest settings
	//     (slow CPU but maximum compatibility; needs ffmpeg).
	Transcode string `yaml:"transcode"`
}

// Override keys are settings persisted in the database config table and merged
// over the config file by Apply_overrides. The web UI's Settings page writes
// them via database.Store.Config_set.
const (
	Override_tmdb_key               = "api.tmdb_key"
	Override_opensubtitles_api_key  = "api.opensubtitles_api_key"
	Override_opensubtitles_username = "api.opensubtitles_username"
	Override_opensubtitles_password = "api.opensubtitles_password"
	Override_imdb_datasets_path     = "imdb_datasets_path"
)

// Apply_overrides merges persisted runtime settings over a loaded Config,
// mutating cfg in place. Values come from the database config table so
// settings changed from the web UI survive restarts and take effect from the
// next run onward. Unknown keys are ignored.
func Apply_overrides(cfg *Config, values map[string]string) {
	if value, ok := values[Override_tmdb_key]; ok {
		cfg.Api.Tmdb_key = value
	}
	if value, ok := values[Override_opensubtitles_api_key]; ok {
		cfg.Api.Opensubtitles_api_key = value
	}
	if value, ok := values[Override_opensubtitles_username]; ok {
		cfg.Api.Opensubtitles_username = value
	}
	if value, ok := values[Override_opensubtitles_password]; ok {
		cfg.Api.Opensubtitles_password = value
	}
	if value, ok := values[Override_imdb_datasets_path]; ok {
		cfg.Imdb_datasets_path = value
	}
}

// Defaults returns a configuration populated with built-in defaults.
func Defaults() *Config {
	base_dir := user_data_dir()
	return &Config{
		Database_path:    filepath.Join(base_dir, "tomovee.db"),
		Poster_cache_dir: filepath.Join(base_dir, "posters"),
		Listen:           "127.0.0.1:8080",
		Api: Api_config{
			Opensubtitles_user_agent: "Tomovee/0.1 by Cyber Souris",
		},
		Scan: Scan_config{
			Quality_subdir_min_size: 2,
			Min_file_size_mb:        50,
		},
		Stream: Stream_config{
			Transcode: "none",
		},
		Log_level: "info",
	}
}

// Default_config_path returns the default configuration file location used
// when no --config flag is given: $XDG_CONFIG_HOME/tomovee/config.yaml, else
// $HOME/.config/tomovee/config.yaml, else ./config.yaml.
func Default_config_path() string {
	if dir, ok := os.LookupEnv("XDG_CONFIG_HOME"); ok && dir != "" {
		return filepath.Join(dir, "tomovee", "config.yaml")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "tomovee", "config.yaml")
	}
	return "config.yaml"
}

// Load reads and parses the YAML config file at path, merging it over
// defaults, then applies TOMOVEE_* environment overrides. The config file is
// optional: a missing file is not an error; it produces a config with only
// defaults and the environment overrides. An unreadable file or one with
// invalid YAML is an error.
//
// Load normalizes and validates the result; callers must call both again if
// they modify the returned config further.
func Load(path string) (*Config, error) {
	cfg := Defaults()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// A missing config file is not an error: start from defaults. While we
		// are here, seed an example file at that path so the available options
		// are discoverable; every active entry is commented out, so the seeded
		// file changes no behaviour.
		write_example_config(path)
	} else if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	} else if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if err := Apply_env(cfg); err != nil {
		return nil, err
	}
	if err := cfg.Normalize(); err != nil {
		return nil, fmt.Errorf("normalize config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}
	return cfg, nil
}

// Apply_env merges TOMOVEE_* environment variables over cfg, mutating it in
// place. Unset or empty variables are ignored, so an empty value never clears
// a setting from the config file. Boolean and integer values are parsed
// strictly; invalid values return a descriptive error. The intended precedence
// is CLI flags > environment > database-saved settings > config file > defaults.
func Apply_env(cfg *Config) error {
	for key, dst := range env_string_fields(cfg) {
		if value, ok := os.LookupEnv(key); ok && value != "" {
			*dst = value
		}
	}
	for key, dst := range map[string]*bool{
		"TOMOVEE_WATCH_ENABLED":  &cfg.Watch_enabled,
		"TOMOVEE_MATCH_ON_START": &cfg.Match_on_start,
	} {
		if value, ok := os.LookupEnv(key); ok && value != "" {
			parsed, err := parse_env_bool(value)
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			*dst = parsed
		}
	}
	for key, dst := range map[string]*int{
		"TOMOVEE_SCAN_QUALITY_SUBDIR_MIN_SIZE": &cfg.Scan.Quality_subdir_min_size,
		"TOMOVEE_SCAN_MIN_FILE_SIZE_MB":        &cfg.Scan.Min_file_size_mb,
	} {
		if value, ok := os.LookupEnv(key); ok && value != "" {
			parsed, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				return fmt.Errorf("%s: invalid integer %q: %w", key, value, err)
			}
			*dst = parsed
		}
	}
	return nil
}

func env_string_fields(cfg *Config) map[string]*string {
	return map[string]*string{
		"TOMOVEE_DATABASE_PATH":                &cfg.Database_path,
		"TOMOVEE_POSTER_CACHE_DIR":             &cfg.Poster_cache_dir,
		"TOMOVEE_LISTEN":                       &cfg.Listen,
		"TOMOVEE_API_TMDB_KEY":                 &cfg.Api.Tmdb_key,
		"TOMOVEE_API_OPENSUBTITLES_API_KEY":    &cfg.Api.Opensubtitles_api_key,
		"TOMOVEE_API_OPENSUBTITLES_USERNAME":   &cfg.Api.Opensubtitles_username,
		"TOMOVEE_API_OPENSUBTITLES_PASSWORD":   &cfg.Api.Opensubtitles_password,
		"TOMOVEE_API_OPENSUBTITLES_USER_AGENT": &cfg.Api.Opensubtitles_user_agent,
		"TOMOVEE_IMDB_DATASETS_PATH":           &cfg.Imdb_datasets_path,
		"TOMOVEE_LOG_LEVEL":                    &cfg.Log_level,
		"TOMOVEE_STREAM_TRANSCODE":             &cfg.Stream.Transcode,
	}
}

func parse_env_bool(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "t", "true", "yes", "on":
		return true, nil
	case "0", "f", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("invalid boolean %q (expected true or false)", value)
	}
}

// Normalize expands "~" and makes paths absolute where possible. It should be
// called after any programmatic modification before using the config.
func (c *Config) Normalize() error {
	var errs []string
	c.Database_path = normalize_path(c.Database_path)
	c.Poster_cache_dir = normalize_path(c.Poster_cache_dir)
	if c.Imdb_datasets_path != "" {
		c.Imdb_datasets_path = normalize_path(c.Imdb_datasets_path)
	}
	libraries := make(map[string]string, len(c.Libraries))
	for name, dir := range c.Libraries {
		if strings.TrimSpace(name) == "" {
			errs = append(errs, "libraries: library name must not be empty")
			continue
		}
		norm := normalize_path(dir)
		if norm == "" {
			errs = append(errs, fmt.Sprintf("libraries: %q path is empty", name))
			continue
		}
		libraries[strings.TrimSpace(name)] = norm
	}
	c.Libraries = libraries
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Validate checks field-level constraints and returns descriptive errors.
func (c *Config) Validate() error {
	var errs []string
	if c.Database_path == "" {
		errs = append(errs, "database_path must not be empty")
	}
	if c.Poster_cache_dir == "" {
		errs = append(errs, "poster_cache_dir must not be empty")
	}
	if c.Listen == "" {
		errs = append(errs, "listen must not be empty")
	}
	// A library may be added later from the web UI, so the daemon is allowed to
	// start without one. Libraries, when present, are still validated above.
	if c.Scan.Min_file_size_mb < 0 {
		errs = append(errs, "scan.min_file_size_mb must not be negative")
	}

	switch c.Stream.Transcode {
	case "", "none", "container", "live":
		// valid
	default:
		errs = append(errs, fmt.Sprintf("stream.transcode must be one of none, container, live (got %q)", c.Stream.Transcode))
	}
	level := strings.ToLower(strings.TrimSpace(c.Log_level))
	if level != "" && !log_levels[level] {
		errs = append(errs, fmt.Sprintf("log_level must be one of debug, info, warn, error (got %q)", c.Log_level))
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func normalize_path(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if path == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return path
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, path[2:])
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}

// example_config is the commented-out template seeded when no config file exists.
// Every active setting is prefixed with "# " so the defaults still apply until
// the user opts in by editing them.
const example_config = `# Tomovee example configuration.
# Created automatically when no config file is present; lines are commented
# out so the built-in defaults apply until you uncomment and adjust them.

# SQLite database file.
#database_path: ~/.local/share/tomovee/tomovee.db

# Directory where poster images are cached.
#poster_cache_dir: ~/.local/share/tomovee/posters

# HTTP listen address.
#listen: 127.0.0.1:8080

# Named media libraries scanned for files. At least one is usually wanted, but
# the daemon also starts with none so libraries can be added from the web UI.
#libraries:
#  movies: ~/Media/Movies
#  tv: ~/Media/TV

# External API credentials. All are optional; matching degrades gracefully.
#api:
#  tmdb_key: ""
#  opensubtitles_api_key: ""
#  opensubtitles_username: ""
#  opensubtitles_password: ""
#  opensubtitles_user_agent: "Tomovee/0.1 by Cyber Souris"

# Default for newly registered libraries' watching state, and master switch for
# folder watching. Per-library toggles persist to the database and can be
# changed from the web UI.
#watch_enabled: false

# Run a full background matching pass over the catalog at boot.
#match_on_start: false

# How video files are delivered to the browser.
#stream:
#  transcode: none

# scan:
#   quality_subdir_min_size: 2
#   min_file_size_mb: 50

# Optional path to a directory holding IMDb dataset exports.
#imdb_datasets_path: ""

# Minimum log verbosity: debug, info, warn, or error.
#log_level: info
`

func write_example_config(path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return
	}
	if _, err := os.Stat(path); err == nil {
		return
	}
	_ = os.WriteFile(path, []byte(example_config), 0o600)
}

func user_data_dir() string {
	if dir, ok := os.LookupEnv("XDG_DATA_HOME"); ok && dir != "" {
		return filepath.Join(dir, "tomovee")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".local", "share", "tomovee")
	}
	return "tomovee"
}

// Default_cache_dir returns the directory for rebuildable caches:
// $XDG_CACHE_HOME/tomovee, else $HOME/.cache/tomovee, else ./tomovee.
func Default_cache_dir() string {
	if dir, ok := os.LookupEnv("XDG_CACHE_HOME"); ok && dir != "" {
		return filepath.Join(dir, "tomovee")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cache", "tomovee")
	}
	return "tomovee"
}
