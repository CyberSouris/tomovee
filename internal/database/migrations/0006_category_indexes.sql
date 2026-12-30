-- Speed up browse category queries:
-- genre counts join catalog_entry_genre by genre_id (the PK leads with catalog_entry_id),
-- and matched-entry filters probe media_file by owner plus status.
CREATE INDEX IF NOT EXISTS idx_catalog_entry_genre_genre_id ON catalog_entry_genre (genre_id);
CREATE INDEX IF NOT EXISTS idx_media_file_catalog_status ON media_file (catalog_entry_id, status);
CREATE INDEX IF NOT EXISTS idx_media_file_episode_status ON media_file (episode_id, status);
