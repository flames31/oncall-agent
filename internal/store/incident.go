package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/flames31/oncall-agent/internal/llm"
	"github.com/flames31/oncall-agent/internal/webhook"
)

// Incident is the durable record of one alert investigation. It combines the
// original alert, the LLM's investigation result, and human lifecycle state
// (status, owner, feedback) so the web dashboard can browse and act on it.
type Incident struct {
	ID          int64
	Fingerprint string
	Source      string
	Service     string
	AlertName   string
	Severity    string
	Description string
	Labels      map[string]string
	StartsAt    time.Time

	Status string // open | acknowledged | resolved
	Owner  string

	Result             *llm.InvestigationResult
	Confidence         string
	RootCause          string
	Model              string
	Iterations         int
	Tokens             int
	InvestigationMS    int64
	SlackTS            string
	InvestigationError string
	FeedbackCorrect    *bool

	CreatedAt time.Time
	UpdatedAt time.Time
}

// Note is a single free-text comment attached to an incident.
type Note struct {
	ID         int64
	IncidentID int64
	Author     string
	Body       string
	CreatedAt  time.Time
}

// IncidentFilter constrains a ListIncidents query. Empty fields are ignored.
type IncidentFilter struct {
	Status   string
	Severity string
	Service  string
	Query    string // free-text match against alert_name / service / root_cause
	Limit    int
	Offset   int
}

// CreateIncident inserts a new incident row at the start of an investigation
// (status "open", no result yet) and returns its id.
func (db *DB) CreateIncident(ctx context.Context, alert webhook.Alert) (int64, error) {
	labels, err := json.Marshal(alert.Labels)
	if err != nil {
		return 0, fmt.Errorf("marshalling labels: %w", err)
	}

	const q = `
		INSERT INTO incidents
			(fingerprint, source, service, alert_name, severity, description, labels, starts_at, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'open')
		RETURNING id
	`
	var id int64
	if err := db.QueryRowContext(ctx, q,
		alert.Fingerprint,
		alert.Source,
		alert.ServiceName,
		alert.AlertName,
		alert.Severity,
		alert.Description,
		labels,
		nullTime(alert.StartsAt),
	).Scan(&id); err != nil {
		return 0, fmt.Errorf("inserting incident: %w", err)
	}
	return id, nil
}

// CompleteIncident records a successful investigation result on an incident.
func (db *DB) CompleteIncident(ctx context.Context, id int64, result *llm.InvestigationResult, investigationMS int64, slackTS string) error {
	data, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("marshalling result: %w", err)
	}

	const q = `
		UPDATE incidents SET
			result           = $1,
			confidence       = $2,
			root_cause       = $3,
			model            = $4,
			iterations       = $5,
			tokens           = $6,
			investigation_ms = $7,
			slack_ts         = $8,
			updated_at       = NOW()
		WHERE id = $9
	`
	if _, err := db.ExecContext(ctx, q,
		data,
		result.Confidence,
		result.RootCause,
		result.ModelUsed,
		result.IterationsUsed,
		result.TokensUsed,
		investigationMS,
		slackTS,
		id,
	); err != nil {
		return fmt.Errorf("completing incident: %w", err)
	}
	return nil
}

// FailIncident records that an investigation failed for an incident.
func (db *DB) FailIncident(ctx context.Context, id int64, errMsg string) error {
	const q = `
		UPDATE incidents SET investigation_error = $1, updated_at = NOW()
		WHERE id = $2
	`
	if _, err := db.ExecContext(ctx, q, errMsg, id); err != nil {
		return fmt.Errorf("failing incident: %w", err)
	}
	return nil
}

// ListIncidents returns a page of incidents matching the filter, newest first,
// along with the total count of matching rows (for pagination).
func (db *DB) ListIncidents(ctx context.Context, f IncidentFilter) ([]Incident, int, error) {
	where := " WHERE 1=1"
	args := []any{}
	add := func(clause string, val any) {
		args = append(args, val)
		where += fmt.Sprintf(" AND %s $%d", clause, len(args))
	}

	if f.Status != "" {
		add("status =", f.Status)
	}
	if f.Severity != "" {
		add("severity =", f.Severity)
	}
	if f.Service != "" {
		add("service =", f.Service)
	}
	if f.Query != "" {
		args = append(args, "%"+f.Query+"%")
		where += fmt.Sprintf(
			" AND (alert_name ILIKE $%d OR service ILIKE $%d OR root_cause ILIKE $%d)",
			len(args), len(args), len(args),
		)
	}

	var total int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM incidents"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("counting incidents: %w", err)
	}

	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	args = append(args, limit)
	limitClause := fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args))
	args = append(args, f.Offset)
	limitClause += fmt.Sprintf(" OFFSET $%d", len(args))

	rows, err := db.QueryContext(ctx, incidentSelect+where+limitClause, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("listing incidents: %w", err)
	}
	defer rows.Close()

	var out []Incident
	for rows.Next() {
		inc, err := scanIncident(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, inc)
	}
	return out, total, rows.Err()
}

// GetIncident fetches a single incident by id.
func (db *DB) GetIncident(ctx context.Context, id int64) (*Incident, error) {
	row := db.QueryRowContext(ctx, incidentSelect+" WHERE id = $1", id)
	inc, err := scanIncident(row)
	if err == sql.ErrNoRows {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("getting incident: %w", err)
	}
	return &inc, nil
}

// SetIncidentStatus updates the lifecycle status and (if non-empty) owner.
func (db *DB) SetIncidentStatus(ctx context.Context, id int64, status, owner string) error {
	const q = `
		UPDATE incidents SET
			status     = $1,
			owner      = COALESCE(NULLIF($2, ''), owner),
			updated_at = NOW()
		WHERE id = $3
	`
	if _, err := db.ExecContext(ctx, q, status, owner, id); err != nil {
		return fmt.Errorf("setting incident status: %w", err)
	}
	return nil
}

// SetIncidentFeedbackByID marks a specific incident correct/incorrect. Used by
// the dashboard, which always acts on the exact incident being viewed.
func (db *DB) SetIncidentFeedbackByID(ctx context.Context, id int64, correct bool) error {
	const q = `UPDATE incidents SET feedback_correct = $1, updated_at = NOW() WHERE id = $2`
	if _, err := db.ExecContext(ctx, q, correct, id); err != nil {
		return fmt.Errorf("setting incident feedback: %w", err)
	}
	return nil
}

// SetIncidentFeedback marks the newest incident for a fingerprint as
// correct/incorrect. Used by the Slack action handler, which only knows the
// alert fingerprint (not a specific incident row).
func (db *DB) SetIncidentFeedback(ctx context.Context, fingerprint string, correct bool) error {
	const q = `
		UPDATE incidents SET feedback_correct = $1, updated_at = NOW()
		WHERE id = (
			SELECT id FROM incidents WHERE fingerprint = $2
			ORDER BY created_at DESC LIMIT 1
		)
	`
	if _, err := db.ExecContext(ctx, q, correct, fingerprint); err != nil {
		return fmt.Errorf("setting incident feedback: %w", err)
	}
	return nil
}

// AddNote inserts a comment on an incident.
func (db *DB) AddNote(ctx context.Context, incidentID int64, author, body string) error {
	const q = `
		INSERT INTO incident_notes (incident_id, author, body)
		VALUES ($1, $2, $3)
	`
	if _, err := db.ExecContext(ctx, q, incidentID, author, body); err != nil {
		return fmt.Errorf("adding note: %w", err)
	}
	return nil
}

// ListNotes returns all notes for an incident, oldest first.
func (db *DB) ListNotes(ctx context.Context, incidentID int64) ([]Note, error) {
	const q = `
		SELECT id, incident_id, author, body, created_at
		FROM incident_notes
		WHERE incident_id = $1
		ORDER BY created_at ASC
	`
	rows, err := db.QueryContext(ctx, q, incidentID)
	if err != nil {
		return nil, fmt.Errorf("listing notes: %w", err)
	}
	defer rows.Close()

	var out []Note
	for rows.Next() {
		var n Note
		if err := rows.Scan(&n.ID, &n.IncidentID, &n.Author, &n.Body, &n.CreatedAt); err != nil {
			return nil, fmt.Errorf("scanning note: %w", err)
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// ─── Stats ───────────────────────────────────────────────────────────────────

// Count is a single label/value pair used for stat breakdowns and charts.
type Count struct {
	Label string
	Count int
}

// Stats is the aggregate data shown on the dashboard.
type Stats struct {
	Total              int
	Open               int
	Acknowledged       int
	Resolved           int
	AvgInvestigationMS int64
	Severity           []Count // critical / warning / info ...
	Confidence         []Count // high / medium / low
	TopServices        []Count
	Daily              []Count // last 7 days, oldest first
}

// IncidentStats computes the dashboard aggregates.
func (db *DB) IncidentStats(ctx context.Context) (*Stats, error) {
	s := &Stats{}

	statusCounts, err := db.groupCount(ctx, "SELECT status, COUNT(*) FROM incidents GROUP BY status")
	if err != nil {
		return nil, err
	}
	for _, c := range statusCounts {
		s.Total += c.Count
		switch c.Label {
		case "open":
			s.Open = c.Count
		case "acknowledged":
			s.Acknowledged = c.Count
		case "resolved":
			s.Resolved = c.Count
		}
	}

	if s.Severity, err = db.groupCount(ctx,
		"SELECT severity, COUNT(*) FROM incidents WHERE severity <> '' GROUP BY severity ORDER BY COUNT(*) DESC"); err != nil {
		return nil, err
	}
	if s.Confidence, err = db.groupCount(ctx,
		"SELECT confidence, COUNT(*) FROM incidents WHERE confidence IS NOT NULL GROUP BY confidence ORDER BY COUNT(*) DESC"); err != nil {
		return nil, err
	}
	if s.TopServices, err = db.groupCount(ctx,
		"SELECT service, COUNT(*) FROM incidents WHERE service <> '' GROUP BY service ORDER BY COUNT(*) DESC LIMIT 5"); err != nil {
		return nil, err
	}

	if err := db.QueryRowContext(ctx,
		"SELECT COALESCE(AVG(investigation_ms), 0)::bigint FROM incidents WHERE investigation_ms > 0",
	).Scan(&s.AvgInvestigationMS); err != nil {
		return nil, fmt.Errorf("avg investigation: %w", err)
	}

	const dailyQ = `
		SELECT to_char(date_trunc('day', created_at), 'Mon DD'), COUNT(*)
		FROM incidents
		WHERE created_at > NOW() - INTERVAL '7 days'
		GROUP BY date_trunc('day', created_at)
		ORDER BY date_trunc('day', created_at) ASC
	`
	if s.Daily, err = db.groupCount(ctx, dailyQ); err != nil {
		return nil, err
	}

	return s, nil
}

// groupCount runs a two-column (label, count) grouped query.
func (db *DB) groupCount(ctx context.Context, query string, args ...any) ([]Count, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("group count: %w", err)
	}
	defer rows.Close()

	var out []Count
	for rows.Next() {
		var c Count
		if err := rows.Scan(&c.Label, &c.Count); err != nil {
			return nil, fmt.Errorf("scanning count: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ─── Scanning helpers ────────────────────────────────────────────────────────

const incidentSelect = `
	SELECT id, fingerprint, source, service, alert_name, severity, description,
	       labels, starts_at, status, owner, result, confidence, root_cause,
	       model, iterations, tokens, investigation_ms, slack_ts,
	       investigation_error, feedback_correct, created_at, updated_at
	FROM incidents
`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanIncident(row rowScanner) (Incident, error) {
	var (
		inc         Incident
		labelsRaw   []byte
		resultRaw   []byte
		startsAt    sql.NullTime
		owner       sql.NullString
		confidence  sql.NullString
		rootCause   sql.NullString
		model       sql.NullString
		slackTS     sql.NullString
		investError sql.NullString
		feedback    sql.NullBool
	)

	if err := row.Scan(
		&inc.ID, &inc.Fingerprint, &inc.Source, &inc.Service, &inc.AlertName,
		&inc.Severity, &inc.Description, &labelsRaw, &startsAt, &inc.Status,
		&owner, &resultRaw, &confidence, &rootCause, &model, &inc.Iterations,
		&inc.Tokens, &inc.InvestigationMS, &slackTS, &investError, &feedback,
		&inc.CreatedAt, &inc.UpdatedAt,
	); err != nil {
		return inc, err
	}

	if len(labelsRaw) > 0 {
		_ = json.Unmarshal(labelsRaw, &inc.Labels)
	}
	if len(resultRaw) > 0 {
		var res llm.InvestigationResult
		if err := json.Unmarshal(resultRaw, &res); err == nil {
			inc.Result = &res
		}
	}
	if startsAt.Valid {
		inc.StartsAt = startsAt.Time
	}
	inc.Owner = owner.String
	inc.Confidence = confidence.String
	inc.RootCause = rootCause.String
	inc.Model = model.String
	inc.SlackTS = slackTS.String
	inc.InvestigationError = investError.String
	if feedback.Valid {
		v := feedback.Bool
		inc.FeedbackCorrect = &v
	}

	// The result JSON drops iterations/tokens/model (json:"-"); backfill from
	// the denormalized columns so the detail view has them.
	if inc.Result != nil {
		inc.Result.IterationsUsed = inc.Iterations
		inc.Result.TokensUsed = inc.Tokens
		inc.Result.ModelUsed = inc.Model
	}

	return inc, nil
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}
