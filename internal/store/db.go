package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"

	_ "github.com/lib/pq"
)

type DB struct {
	*sql.DB
}

func New(dsn string) (*DB, error) {
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, fmt.Errorf("opening db: %w", err)
	}
	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("connecting to db: %w", err)
	}
	return &DB{db}, nil
}

// Migrate runs all schema migrations idempotently.
// Safe to call on every startup — all statements use IF NOT EXISTS.
func (db *DB) Migrate(ctx context.Context) error {
	steps := []struct {
		name string
		sql  string
	}{
		{
			"create runbooks table",
			`CREATE TABLE IF NOT EXISTS runbooks (
				id            BIGSERIAL PRIMARY KEY,
				title         TEXT        NOT NULL,
				content       TEXT        NOT NULL,
				search_vector TSVECTOR    GENERATED ALWAYS AS (
				                  to_tsvector('english', title || ' ' || content)
				              ) STORED,
				created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
			)`,
		},
		{
			"create runbooks full-text index",
			`CREATE INDEX IF NOT EXISTS runbooks_fts_idx
			     ON runbooks USING GIN (search_vector)`,
		},
		{
			"create feedback table",
			`CREATE TABLE IF NOT EXISTS feedback (
				id                BIGSERIAL   PRIMARY KEY,
				alert_fingerprint TEXT        NOT NULL,
				report_json       JSONB       NOT NULL,
				correct           BOOLEAN,
				reviewed          BOOLEAN     NOT NULL DEFAULT FALSE,
				created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
			)`,
		},
		{
			"create deployments table",
			`CREATE TABLE IF NOT EXISTS deployments (
				id             BIGSERIAL   PRIMARY KEY,
				service        TEXT        NOT NULL,
				version        TEXT        NOT NULL,
				deployed_at    TIMESTAMPTZ NOT NULL,
				commit_sha     TEXT,
				commit_message TEXT
			)`,
		},
		{
			"create deployments index",
			`CREATE INDEX IF NOT EXISTS deployments_service_time_idx
			     ON deployments (service, deployed_at DESC)`,
		},
		{
			"create incidents table",
			`CREATE TABLE IF NOT EXISTS incidents (
				id                  BIGSERIAL   PRIMARY KEY,
				fingerprint         TEXT        NOT NULL,
				source              TEXT        NOT NULL DEFAULT '',
				service             TEXT        NOT NULL DEFAULT '',
				alert_name          TEXT        NOT NULL DEFAULT '',
				severity            TEXT        NOT NULL DEFAULT '',
				description         TEXT        NOT NULL DEFAULT '',
				labels              JSONB,
				starts_at           TIMESTAMPTZ,
				status              TEXT        NOT NULL DEFAULT 'open',
				owner               TEXT,
				result              JSONB,
				confidence          TEXT,
				root_cause          TEXT,
				model               TEXT,
				iterations          INT         NOT NULL DEFAULT 0,
				tokens              INT         NOT NULL DEFAULT 0,
				investigation_ms    BIGINT      NOT NULL DEFAULT 0,
				slack_ts            TEXT,
				investigation_error TEXT,
				feedback_correct    BOOLEAN,
				created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
				updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
			)`,
		},
		{
			"create incidents created_at index",
			`CREATE INDEX IF NOT EXISTS incidents_created_at_idx
			     ON incidents (created_at DESC)`,
		},
		{
			"create incidents status index",
			`CREATE INDEX IF NOT EXISTS incidents_status_idx
			     ON incidents (status)`,
		},
		{
			"create incidents severity index",
			`CREATE INDEX IF NOT EXISTS incidents_severity_idx
			     ON incidents (severity)`,
		},
		{
			"create incidents service index",
			`CREATE INDEX IF NOT EXISTS incidents_service_idx
			     ON incidents (service)`,
		},
		{
			"create incidents fingerprint index",
			`CREATE INDEX IF NOT EXISTS incidents_fingerprint_idx
			     ON incidents (fingerprint)`,
		},
		{
			"create incident_notes table",
			`CREATE TABLE IF NOT EXISTS incident_notes (
				id          BIGSERIAL   PRIMARY KEY,
				incident_id BIGINT      NOT NULL REFERENCES incidents(id) ON DELETE CASCADE,
				author      TEXT        NOT NULL DEFAULT '',
				body        TEXT        NOT NULL,
				created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
			)`,
		},
		{
			"create incident_notes index",
			`CREATE INDEX IF NOT EXISTS incident_notes_incident_idx
			     ON incident_notes (incident_id, created_at)`,
		},
	}

	for _, step := range steps {
		slog.Debug("running migration", "step", step.name)
		if _, err := db.ExecContext(ctx, step.sql); err != nil {
			return fmt.Errorf("migration %q: %w", step.name, err)
		}
	}

	slog.Info("migrations complete", "steps", len(steps))
	return nil
}
