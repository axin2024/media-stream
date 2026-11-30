CREATE TABLE post_sources (
  id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
  production_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  recording_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  recording_revision BIGINT UNSIGNED NOT NULL,
  asrun_revision BIGINT UNSIGNED NOT NULL,
  track VARCHAR(12) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  audio_track VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  duration_ms BIGINT UNSIGNED NOT NULL,
  source_digest BINARY(32) NOT NULL,
  gaps JSON NOT NULL,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  UNIQUE KEY post_source_fingerprint (production_id,source_digest),
  FOREIGN KEY (production_id) REFERENCES productions(id),
  FOREIGN KEY (recording_id) REFERENCES recordings(id)
) ENGINE=InnoDB;

CREATE TABLE post_source_parts (
  source_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  sequence_no BIGINT UNSIGNED NOT NULL,
  source_epoch BIGINT UNSIGNED NOT NULL,
  media_ms BIGINT NOT NULL,
  duration_ms INT NOT NULL,
  blob_key VARCHAR(190) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  PRIMARY KEY (source_id,sequence_no),
  KEY post_part_range (source_id,media_ms),
  KEY post_part_blob (blob_key),
  FOREIGN KEY (source_id) REFERENCES post_sources(id),
  FOREIGN KEY (blob_key) REFERENCES blobs(blob_key)
) ENGINE=InnoDB;

CREATE TABLE post_transcripts (
  id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
  source_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  language VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  revision BIGINT UNSIGNED NOT NULL,
  base_revision BIGINT UNSIGNED NOT NULL,
  method ENUM('import','edit','processor') NOT NULL,
  source_version VARCHAR(96) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  content_digest BINARY(32) NOT NULL,
  cues JSON NOT NULL,
  review_notes JSON NOT NULL,
  author VARCHAR(96) NOT NULL,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  UNIQUE KEY post_language_revision(source_id,language,revision),
  UNIQUE KEY post_transcript_reuse(source_id,language,method,source_version,base_revision,content_digest),
  FOREIGN KEY (source_id) REFERENCES post_sources(id)
) ENGINE=InnoDB;

CREATE TABLE post_jobs (
  id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
  source_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  kind ENUM('transcribe','clip','replay') NOT NULL,
  fingerprint BINARY(32) NOT NULL,
  spec JSON NOT NULL,
  state ENUM('queued','running','failed','ready') NOT NULL DEFAULT 'queued',
  owner_node VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin,
  lease_until DATETIME(6),
  attempts INT UNSIGNED NOT NULL DEFAULT 0,
  failure VARCHAR(160) NOT NULL DEFAULT '',
  transcript_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin,
  requested_by VARCHAR(96) NOT NULL,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  UNIQUE KEY post_job_reuse (source_id,kind,fingerprint),
  KEY post_job_due (state,lease_until,created_at,id),
  KEY post_job_node (owner_node,state,lease_until),
  FOREIGN KEY (source_id) REFERENCES post_sources(id),
  FOREIGN KEY (transcript_id) REFERENCES post_transcripts(id)
) ENGINE=InnoDB;

CREATE TABLE post_artifacts (
  job_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  name VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  blob_key VARCHAR(190) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  PRIMARY KEY (job_id,name),
  KEY post_artifact_blob (blob_key),
  FOREIGN KEY (job_id) REFERENCES post_jobs(id),
  FOREIGN KEY (blob_key) REFERENCES blobs(blob_key)
) ENGINE=InnoDB;

CREATE TABLE post_releases (
  id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
  source_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  production_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  edition VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  revision BIGINT UNSIGNED NOT NULL,
  job_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  scope ENUM('public','restricted') NOT NULL,
  state ENUM('review','published','superseded','withdrawn') NOT NULL DEFAULT 'review',
  requested_by VARCHAR(96) NOT NULL,
  reviewed_by VARCHAR(96),
  published_at DATETIME(6),
  withdrawn_at DATETIME(6),
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  UNIQUE KEY post_edition_revision (production_id,edition,revision),
  KEY post_releases_scope (production_id,source_id,created_at),
  FOREIGN KEY (source_id) REFERENCES post_sources(id),
  FOREIGN KEY (production_id) REFERENCES productions(id),
  FOREIGN KEY (job_id) REFERENCES post_jobs(id)
) ENGINE=InnoDB;
