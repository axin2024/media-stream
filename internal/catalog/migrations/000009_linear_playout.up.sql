CREATE TABLE linear_programmes (
  id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
  tenant VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  channel VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  release_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  title VARCHAR(160) NOT NULL,
  audio_track VARCHAR(64) NOT NULL,
  duration_ms BIGINT NOT NULL,
  languages JSON NOT NULL,
  regions JSON NOT NULL,
  rights_from DATETIME(6) NOT NULL,
  rights_until DATETIME(6) NOT NULL,
  replay_hours INT UNSIGNED NOT NULL,
  request_key VARCHAR(96) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  spec_digest BINARY(32) NOT NULL,
  UNIQUE KEY programme_request(tenant,channel,request_key),
  FOREIGN KEY(tenant,channel) REFERENCES channels(tenant,channel),
  FOREIGN KEY(release_id) REFERENCES post_releases(id)
) ENGINE=InnoDB;

CREATE TABLE linear_parts (
  programme_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  pos_ms BIGINT NOT NULL,
  duration_ms INT UNSIGNED NOT NULL,
  blob_key VARCHAR(190) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  PRIMARY KEY(programme_id,pos_ms),
  FOREIGN KEY(programme_id) REFERENCES linear_programmes(id),
  FOREIGN KEY(blob_key) REFERENCES blobs(blob_key)
) ENGINE=InnoDB;

CREATE TABLE linear_schedules (
  id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
  tenant VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  channel VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  zone VARCHAR(80) NOT NULL,
  starts DATETIME(6) NOT NULL,
  ends DATETIME(6) NOT NULL,
  filler CHAR(24) CHARACTER SET ascii COLLATE ascii_bin,
  status ENUM('draft','approved','playing','finished') NOT NULL DEFAULT 'draft',
  revision INT UNSIGNED NOT NULL DEFAULT 1,
  next_at DATETIME(6),
  slot_index INT UNSIGNED NOT NULL DEFAULT 0,
  source_ms BIGINT NOT NULL DEFAULT 0,
  node VARCHAR(64) NOT NULL DEFAULT '',
  lease_until DATETIME(6),
  next_sequence INT UNSIGNED NOT NULL DEFAULT 1,
  interruption CHAR(24) CHARACTER SET ascii COLLATE ascii_bin,
  created_by VARCHAR(96) NOT NULL,
  approved_by VARCHAR(96),
  request_key VARCHAR(96) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  spec_digest BINARY(32) NOT NULL,
  UNIQUE KEY schedule_request(tenant,channel,request_key),
  KEY linear_due(status,next_at),
  KEY linear_calendar(tenant,channel,starts),
  FOREIGN KEY(tenant,channel) REFERENCES channels(tenant,channel),
  FOREIGN KEY(filler) REFERENCES linear_programmes(id)
) ENGINE=InnoDB;

CREATE TABLE linear_slots (
  schedule_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  ordinal INT UNSIGNED NOT NULL,
  programme_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  starts DATETIME(6) NOT NULL,
  source_slot VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  PRIMARY KEY(schedule_id,ordinal),
  FOREIGN KEY(schedule_id) REFERENCES linear_schedules(id),
  FOREIGN KEY(programme_id) REFERENCES linear_programmes(id)
) ENGINE=InnoDB;

CREATE TABLE linear_interrupts (
  id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
  schedule_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  programme_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  original_slot INT UNSIGNED NOT NULL,
  original_ms BIGINT NOT NULL,
  cut_at DATETIME(6) NOT NULL,
  return_policy ENUM('resume','next') NOT NULL,
  source_ms BIGINT NOT NULL DEFAULT 0,
  status ENUM('preview','confirmed','playing','done') NOT NULL DEFAULT 'preview',
  actor VARCHAR(96) NOT NULL,
  FOREIGN KEY(schedule_id) REFERENCES linear_schedules(id),
  FOREIGN KEY(programme_id) REFERENCES linear_programmes(id)
) ENGINE=InnoDB;

CREATE TABLE linear_asrun (
  schedule_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  sequence_no INT UNSIGNED NOT NULL,
  slot_index INT UNSIGNED NOT NULL,
  programme_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  source_ms BIGINT NOT NULL,
  duration_ms INT UNSIGNED NOT NULL,
  kind ENUM('scheduled','interrupt','filler') NOT NULL,
  starts DATETIME(6) NOT NULL,
  emitted DATETIME(6) NOT NULL,
  node VARCHAR(64) NOT NULL,
  PRIMARY KEY(schedule_id,sequence_no),
  FOREIGN KEY(schedule_id) REFERENCES linear_schedules(id),
  FOREIGN KEY(programme_id,source_ms) REFERENCES linear_parts(programme_id,pos_ms)
) ENGINE=InnoDB;

CREATE TABLE linear_viewer_regions(
  tenant VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  viewer VARCHAR(96) NOT NULL,
  region CHAR(2) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  PRIMARY KEY(tenant,viewer),
  FOREIGN KEY(tenant) REFERENCES tenants(id)
) ENGINE=InnoDB;

CREATE TABLE linear_reminders (
  schedule_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  ordinal INT UNSIGNED NOT NULL,
  viewer VARCHAR(96) NOT NULL,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY(schedule_id,ordinal,viewer),
  FOREIGN KEY(schedule_id,ordinal) REFERENCES linear_slots(schedule_id,ordinal)
) ENGINE=InnoDB;

CREATE TABLE linear_makeups(
  schedule_id CHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  ordinal INT UNSIGNED NOT NULL,
  future_schedule CHAR(24) CHARACTER SET ascii COLLATE ascii_bin,
  PRIMARY KEY(schedule_id,ordinal),
  FOREIGN KEY(schedule_id,ordinal) REFERENCES linear_slots(schedule_id,ordinal),
  FOREIGN KEY(future_schedule) REFERENCES linear_schedules(id)
) ENGINE=InnoDB;
