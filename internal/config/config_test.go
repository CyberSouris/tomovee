package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write_temp_config(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func Test_Defaults(t *testing.T) {
	cfg := Defaults()
	if cfg.Listen != "127.0.0.1:8080" {
		t.Errorf("expected default listen 127.0.0.1:8080, got %q", cfg.Listen)
	}
	if cfg.Api.Opensubtitles_user_agent == "" {
		t.Error("expected a default OpenSubtitles user agent")
	}
	if cfg.Database_path == "" || cfg.Poster_cache_dir == "" {
		t.Error("expected default database and poster paths")
	}
}

func Test_load_full_config(t *testing.T) {
	path := write_temp_config(t, `
database_path: /tmp/library.db
poster_cache_dir: /tmp/posters
listen: 0.0.0.0:9090
libraries:
  movies: /mnt/media/movies
  shows: /mnt/media/shows
api:
  tmdb_key: abc123
  opensubtitles_api_key: os-key
  opensubtitles_username: user
  opensubtitles_password: pass
watch_enabled: true
scan:
  min_file_size_mb: 120
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Listen != "0.0.0.0:9090" {
		t.Errorf("listen = %q, want 0.0.0.0:9090", cfg.Listen)
	}
	if cfg.Api.Tmdb_key != "abc123" {
		t.Errorf("tmdb_key = %q, want abc123", cfg.Api.Tmdb_key)
	}
	if cfg.Api.Opensubtitles_api_key != "os-key" {
		t.Errorf("opensubtitles_api_key = %q, want os-key", cfg.Api.Opensubtitles_api_key)
	}
	if len(cfg.Libraries) != 2 || cfg.Libraries["movies"] != "/mnt/media/movies" {
		t.Fatalf("libraries = %v, want movies and shows", cfg.Libraries)
	}
	if cfg.Scan.Min_file_size_mb != 120 {
		t.Errorf("min_file_size_mb = %d, want 120", cfg.Scan.Min_file_size_mb)
	}
	if cfg.Database_path != "/tmp/library.db" {
		t.Errorf("database_path = %q, want /tmp/library.db", cfg.Database_path)
	}
}

func Test_load_missing_file_creates_example_config(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "config.yaml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load missing: %v", err)
	}
	if cfg == nil {
		t.Fatal("expected default config")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("example config was not created: %v", err)
	}
	if !strings.Contains(string(data), "#database_path:") {
		t.Errorf("example config missing commented database_path")
	}
}

func Test_load_missing_file_returns_defaults(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if err != nil {
		t.Fatalf("load missing file: %v", err)
	}
	if cfg.Listen != "127.0.0.1:8080" {
		t.Errorf("expected defaults for missing file, got listen %q", cfg.Listen)
	}
}

func Test_load_invalid_yaml_is_error(t *testing.T) {
	path := write_temp_config(t, "database_path: [unclosed")
	if _, err := Load(path); err == nil {
		t.Fatal("expected error for invalid YAML, got none")
	}
}

func Test_normalize_expands_tilde(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skipf("no home dir: %v", err)
	}
	cfg := Defaults()
	cfg.Database_path = "~/library.db"
	cfg.Libraries = map[string]string{"movies": "~/movies", "other": "/absolute/path"}
	if err := cfg.Normalize(); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if cfg.Database_path != filepath.Join(home, "library.db") {
		t.Errorf("database_path = %q, want %q", cfg.Database_path, filepath.Join(home, "library.db"))
	}
	if cfg.Libraries["movies"] != filepath.Join(home, "movies") {
		t.Errorf("library movies = %q, want %q", cfg.Libraries["movies"], filepath.Join(home, "movies"))
	}
	if cfg.Libraries["other"] != "/absolute/path" {
		t.Errorf("library other = %q, want /absolute/path", cfg.Libraries["other"])
	}
}

func Test_normalize_rejects_empty_library(t *testing.T) {
	cfg := Defaults()
	cfg.Libraries = map[string]string{"empty": "   ", "good": "/media"}
	err := cfg.Normalize()
	if err == nil {
		t.Fatal("expected error for empty library path")
	}
	if !strings.Contains(err.Error(), "empty") {
		t.Errorf("error should mention the bad library, got: %v", err)
	}
}

func Test_apply_overrides_merges_settings_over_config(t *testing.T) {
	cfg := Defaults()
	cfg.Api.Tmdb_key = "file-key"
	cfg.Api.Opensubtitles_api_key = "file-os"
	cfg.Api.Opensubtitles_username = "file-user"
	cfg.Api.Opensubtitles_password = "file-pass"
	cfg.Imdb_datasets_path = "/file/datasets"

	Apply_overrides(cfg, map[string]string{
		Override_tmdb_key:               "db-key",
		Override_opensubtitles_username: "db-user",
		Override_imdb_datasets_path:     "/db/datasets",
		"unrelated.setting":             "ignored",
	})
	if cfg.Api.Tmdb_key != "db-key" {
		t.Errorf("tmdb_key = %q, want db-key", cfg.Api.Tmdb_key)
	}
	if cfg.Api.Opensubtitles_username != "db-user" {
		t.Errorf("opensubtitles_username = %q, want db-user", cfg.Api.Opensubtitles_username)
	}
	if cfg.Api.Opensubtitles_api_key != "file-os" {
		t.Errorf("opensubtitles_api_key = %q, want file-os (unset override)", cfg.Api.Opensubtitles_api_key)
	}
	if cfg.Api.Opensubtitles_password != "file-pass" {
		t.Errorf("opensubtitles_password = %q, want file-pass", cfg.Api.Opensubtitles_password)
	}
	if cfg.Imdb_datasets_path != "/db/datasets" {
		t.Errorf("imdb_datasets_path = %q, want /db/datasets", cfg.Imdb_datasets_path)
	}
}

func Test_apply_overrides_can_clear_a_setting(t *testing.T) {
	cfg := Defaults()
	cfg.Api.Tmdb_key = "file-key"
	Apply_overrides(cfg, map[string]string{Override_tmdb_key: ""})
	if cfg.Api.Tmdb_key != "" {
		t.Errorf("tmdb_key = %q, want empty after clear", cfg.Api.Tmdb_key)
	}
}

func Test_validate_log_level(t *testing.T) {
	cfg := Defaults()
	cfg.Libraries = map[string]string{"movies": "/media/movies"}
	for _, level := range []string{"debug", "info", "warn", "error", "DEBUG", "Info"} {
		cfg.Log_level = level
		if err := cfg.Validate(); err != nil {
			t.Errorf("log_level %q should validate, got: %v", level, err)
		}
	}
	for _, level := range []string{"verbose", "loud"} {
		cfg.Log_level = level
		if err := cfg.Validate(); err == nil {
			t.Errorf("log_level %q should be rejected", level)
		}
	}
	cfg.Log_level = ""
	if err := cfg.Validate(); err != nil {
		t.Errorf("empty log_level is valid (falls back to info), got: %v", err)
	}
	cfg.Log_level = "info"
	if err := cfg.Validate(); err != nil {
		t.Errorf("default log_level should validate, got: %v", err)
	}
}

func Test_load_log_level(t *testing.T) {
	path := write_temp_config(t, `
database_path: /tmp/library.db
poster_cache_dir: /tmp/posters
listen: 127.0.0.1:8080
libraries:
  movies: /mnt/media/movies
log_level: debug
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Log_level != "debug" {
		t.Errorf("log_level = %q, want debug", cfg.Log_level)
	}
}

func Test_validate_allows_empty_libraries(t *testing.T) {
	cfg := Defaults()
	cfg.Libraries = nil
	cfg.Watch_enabled = false
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected no error without libraries, got: %v", err)
	}

	cfg.Libraries = map[string]string{"movies": "/media/movies"}
	if err := cfg.Validate(); err != nil {
		t.Errorf("no error expected with a library, got: %v", err)
	}
}

func Test_default_config_path_prefers_xdg_config_home(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/xdg/config")
	if got := Default_config_path(); got != filepath.FromSlash("/xdg/config/tomovee/config.yaml") {
		t.Errorf("Default_config_path() = %q, want the XDG location", got)
	}
	// An empty value is no value at all, so the home directory is used.
	t.Setenv("XDG_CONFIG_HOME", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := Default_config_path(); got != filepath.Join(home, ".config", "tomovee", "config.yaml") {
		t.Errorf("Default_config_path() = %q, want the home location", got)
	}
	// Without a home directory to speak of, the working directory is the only
	// place left.
	t.Setenv("HOME", "")
	if got := Default_config_path(); got != "config.yaml" {
		t.Errorf("Default_config_path() = %q, want the bare file name", got)
	}
}

func Test_user_data_dir_prefers_xdg_data_home(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "/xdg/data")
	if got := user_data_dir(); got != filepath.FromSlash("/xdg/data/tomovee") {
		t.Errorf("user_data_dir() = %q, want the XDG location", got)
	}
	t.Setenv("XDG_DATA_HOME", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := user_data_dir(); got != filepath.Join(home, ".local", "share", "tomovee") {
		t.Errorf("user_data_dir() = %q, want the home location", got)
	}
	t.Setenv("HOME", "")
	if got := user_data_dir(); got != "tomovee" {
		t.Errorf("user_data_dir() = %q, want the bare directory name", got)
	}
}

func Test_default_cache_dir_prefers_xdg_cache_home(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", "/xdg/cache")
	if got := Default_cache_dir(); got != filepath.FromSlash("/xdg/cache/tomovee") {
		t.Errorf("Default_cache_dir() = %q, want the XDG location", got)
	}
	t.Setenv("XDG_CACHE_HOME", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := Default_cache_dir(); got != filepath.Join(home, ".cache", "tomovee") {
		t.Errorf("Default_cache_dir() = %q, want the home location", got)
	}
	t.Setenv("HOME", "")
	if got := Default_cache_dir(); got != "tomovee" {
		t.Errorf("Default_cache_dir() = %q, want the bare directory name", got)
	}
}

func assert_equal[T comparable](t *testing.T, name string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func Test_apply_env_overrides_config(t *testing.T) {
	path := write_temp_config(t, `
database_path: /tmp/from-file.db
poster_cache_dir: /tmp/posters-from-file
listen: 127.0.0.1:9090
api:
  tmdb_key: file-key
  opensubtitles_api_key: file-os
  opensubtitles_username: file-user
  opensubtitles_password: file-pass
  opensubtitles_user_agent: file-agent
watch_enabled: false
match_on_start: false
stream:
  transcode: none
scan:
  quality_subdir_min_size: 2
  min_file_size_mb: 50
imdb_datasets_path: /tmp/datasets-from-file
log_level: info
`)
	home := t.TempDir()
	t.Setenv("HOME", home)
	env := map[string]string{
		"TOMOVEE_DATABASE_PATH":                "~/env.db",
		"TOMOVEE_POSTER_CACHE_DIR":             "/tmp/posters-env",
		"TOMOVEE_LISTEN":                       "127.0.0.1:8088",
		"TOMOVEE_API_TMDB_KEY":                 "env-key",
		"TOMOVEE_API_OPENSUBTITLES_API_KEY":    "env-os",
		"TOMOVEE_API_OPENSUBTITLES_USERNAME":   "env-user",
		"TOMOVEE_API_OPENSUBTITLES_PASSWORD":   "env-pass",
		"TOMOVEE_API_OPENSUBTITLES_USER_AGENT": "env-agent",
		"TOMOVEE_WATCH_ENABLED":                "yes",
		"TOMOVEE_MATCH_ON_START":               "on",
		"TOMOVEE_STREAM_TRANSCODE":             "container",
		"TOMOVEE_SCAN_QUALITY_SUBDIR_MIN_SIZE": "4",
		"TOMOVEE_SCAN_MIN_FILE_SIZE_MB":        "120",
		"TOMOVEE_IMDB_DATASETS_PATH":           "~/datasets-env",
		"TOMOVEE_LOG_LEVEL":                    "debug",
	}
	for key, value := range env {
		t.Setenv(key, value)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	assert_equal(t, "database_path", cfg.Database_path, filepath.Join(home, "env.db"))
	assert_equal(t, "poster_cache_dir", cfg.Poster_cache_dir, "/tmp/posters-env")
	assert_equal(t, "listen", cfg.Listen, "127.0.0.1:8088")
	assert_equal(t, "tmdb_key", cfg.Api.Tmdb_key, "env-key")
	assert_equal(t, "opensubtitles_api_key", cfg.Api.Opensubtitles_api_key, "env-os")
	assert_equal(t, "opensubtitles_username", cfg.Api.Opensubtitles_username, "env-user")
	assert_equal(t, "opensubtitles_password", cfg.Api.Opensubtitles_password, "env-pass")
	assert_equal(t, "opensubtitles_user_agent", cfg.Api.Opensubtitles_user_agent, "env-agent")
	assert_equal(t, "watch_enabled", cfg.Watch_enabled, true)
	assert_equal(t, "match_on_start", cfg.Match_on_start, true)
	assert_equal(t, "stream.transcode", cfg.Stream.Transcode, "container")
	assert_equal(t, "scan.quality_subdir_min_size", cfg.Scan.Quality_subdir_min_size, 4)
	assert_equal(t, "scan.min_file_size_mb", cfg.Scan.Min_file_size_mb, 120)
	assert_equal(t, "imdb_datasets_path", cfg.Imdb_datasets_path, filepath.Join(home, "datasets-env"))
	assert_equal(t, "log_level", cfg.Log_level, "debug")
}

func Test_apply_env_empty_values_are_ignored(t *testing.T) {
	path := write_temp_config(t, "listen: 127.0.0.1:9090\napi:\n  tmdb_key: file-key\n")
	t.Setenv("TOMOVEE_LISTEN", "")
	t.Setenv("TOMOVEE_API_TMDB_KEY", "")
	t.Setenv("TOMOVEE_WATCH_ENABLED", "")
	t.Setenv("TOMOVEE_SCAN_MIN_FILE_SIZE_MB", "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	assert_equal(t, "listen", cfg.Listen, "127.0.0.1:9090")
	assert_equal(t, "tmdb_key", cfg.Api.Tmdb_key, "file-key")
	assert_equal(t, "watch_enabled", cfg.Watch_enabled, false)
	assert_equal(t, "scan.min_file_size_mb", cfg.Scan.Min_file_size_mb, 50)
}

func Test_apply_env_wins_over_persisted_overrides(t *testing.T) {
	cfg := Defaults()
	Apply_overrides(cfg, map[string]string{
		Override_tmdb_key:           "db-key",
		Override_imdb_datasets_path: "/db/datasets",
	})
	t.Setenv("TOMOVEE_API_TMDB_KEY", "env-key")
	if err := Apply_env(cfg); err != nil {
		t.Fatalf("apply env: %v", err)
	}
	assert_equal(t, "tmdb_key", cfg.Api.Tmdb_key, "env-key")
	assert_equal(t, "imdb_datasets_path", cfg.Imdb_datasets_path, "/db/datasets")
}

func Test_apply_env_invalid_values(t *testing.T) {
	for _, tc := range []struct{ key, value, want string }{
		{"TOMOVEE_WATCH_ENABLED", "maybe", "invalid boolean"},
		{"TOMOVEE_SCAN_MIN_FILE_SIZE_MB", "lots", "invalid integer"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			err := Apply_env(Defaults())
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), tc.key) {
				t.Errorf("Apply_env error = %v, want %q mentioning %s", err, tc.want, tc.key)
			}
		})
	}
}
