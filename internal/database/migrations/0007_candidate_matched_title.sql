-- 0007_candidate_matched_title.sql — remember which spelling actually matched
-- for a persisted candidate. An offline candidate found through an aka carries
-- the aka's original spelling (diacritics included) here, so picking it later
-- can name the entry after that aka instead of the primary title.

ALTER TABLE candidate ADD COLUMN matched_title TEXT NOT NULL DEFAULT '';
