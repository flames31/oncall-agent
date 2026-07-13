// Package web serves the incident dashboard: a server-rendered html/template
// + htmx UI mounted on the agent's existing :8080 mux. No build step, no auth.
package web

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/flames31/oncall-agent/internal/investigation"
	"github.com/flames31/oncall-agent/internal/store"
	"github.com/flames31/oncall-agent/internal/webhook"
)

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed static/*
var staticFS embed.FS

// Server renders the dashboard and handles incident actions.
type Server struct {
	db    *store.DB
	pool  *investigation.Pool
	pages map[string]*template.Template
}

// New parses the embedded templates and returns a ready Server.
func New(db *store.DB, pool *investigation.Pool) *Server {
	funcs := template.FuncMap{
		"severityClass":   severityClass,
		"confidenceClass": confidenceClass,
		"statusClass":     statusClass,
		"dur":             humanDuration,
		"ago":             humanAgo,
		"ts":              func(t time.Time) string { return t.UTC().Format("Jan 02, 15:04 UTC") },
		"barPct":          barPct,
		"isTrue":          func(b *bool) bool { return b != nil && *b },
		"isFalse":         func(b *bool) bool { return b != nil && !*b },
		"plus1":           func(n int) int { return n + 1 },
		"minus1":          func(n int) int { return n - 1 },
	}

	// Each full page is parsed with the shared layout and any partials it uses.
	// Partials carry unique {{define}} names, so they can also be rendered
	// standalone for htmx swaps via ExecuteTemplate.
	pageFiles := map[string][]string{
		"dashboard": {"templates/layout.html", "templates/dashboard.html"},
		"incidents": {"templates/layout.html", "templates/incidents.html", "templates/_rows.html"},
		"incident":  {"templates/layout.html", "templates/incident.html", "templates/_detail.html"},
	}

	pages := make(map[string]*template.Template, len(pageFiles))
	for name, files := range pageFiles {
		pages[name] = template.Must(
			template.New(name).Funcs(funcs).ParseFS(templatesFS, files...),
		)
	}

	return &Server{db: db, pool: pool, pages: pages}
}

// Register mounts all dashboard routes on the given mux.
func (s *Server) Register(mux *http.ServeMux) {
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(static))))

	mux.HandleFunc("GET /", s.handleDashboard)
	mux.HandleFunc("GET /incidents", s.handleList)
	mux.HandleFunc("GET /incidents/{id}", s.handleDetail)
	mux.HandleFunc("POST /incidents/{id}/status", s.handleStatus)
	mux.HandleFunc("POST /incidents/{id}/feedback", s.handleFeedback)
	mux.HandleFunc("POST /incidents/{id}/notes", s.handleNote)
	mux.HandleFunc("POST /incidents/{id}/rerun", s.handleRerun)
}

// ─── Page handlers ───────────────────────────────────────────────────────────

type dashboardVM struct {
	Nav    string
	Stats  *store.Stats
	Recent []store.Incident
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	// "GET /" matches everything; 404 anything that isn't the root.
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	ctx := r.Context()
	stats, err := s.db.IncidentStats(ctx)
	if err != nil {
		s.fail(w, "loading stats", err)
		return
	}
	recent, _, err := s.db.ListIncidents(ctx, store.IncidentFilter{Limit: 8})
	if err != nil {
		s.fail(w, "loading recent incidents", err)
		return
	}

	vm := dashboardVM{Nav: "dashboard", Stats: stats, Recent: recent}
	if isHTMX(r) {
		s.render(w, "dashboard", "dashboard_recent", vm)
		return
	}
	s.render(w, "dashboard", "layout", vm)
}

type listVM struct {
	Nav       string
	Incidents []store.Incident
	Filter    store.IncidentFilter
	Total     int
	Page      int
	Pages     int
}

const pageSize = 25

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	filter := store.IncidentFilter{
		Status:   q.Get("status"),
		Severity: q.Get("severity"),
		Service:  q.Get("service"),
		Query:    strings.TrimSpace(q.Get("q")),
		Limit:    pageSize,
		Offset:   (page - 1) * pageSize,
	}

	incidents, total, err := s.db.ListIncidents(r.Context(), filter)
	if err != nil {
		s.fail(w, "listing incidents", err)
		return
	}

	pages := (total + pageSize - 1) / pageSize
	vm := listVM{
		Nav:       "incidents",
		Incidents: incidents,
		Filter:    filter,
		Total:     total,
		Page:      page,
		Pages:     pages,
	}

	// The filter form and pagination swap only the table body via htmx.
	if isHTMX(r) {
		s.render(w, "incidents", "incident_rows", vm)
		return
	}
	s.render(w, "incidents", "layout", vm)
}

type detailVM struct {
	Nav      string
	Incident *store.Incident
	Notes    []store.Note
	Flash    string
}

func (s *Server) handleDetail(w http.ResponseWriter, r *http.Request) {
	inc := s.loadIncident(w, r)
	if inc == nil {
		return
	}
	notes, err := s.db.ListNotes(r.Context(), inc.ID)
	if err != nil {
		s.fail(w, "loading notes", err)
		return
	}
	s.render(w, "incident", "layout", detailVM{Nav: "incidents", Incident: inc, Notes: notes})
}

// ─── Action handlers ─────────────────────────────────────────────────────────

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	inc := s.loadIncident(w, r)
	if inc == nil {
		return
	}
	status := r.FormValue("status")
	owner := strings.TrimSpace(r.FormValue("owner"))
	switch status {
	case "open", "acknowledged", "resolved":
	default:
		http.Error(w, "invalid status", http.StatusBadRequest)
		return
	}
	if err := s.db.SetIncidentStatus(r.Context(), inc.ID, status, owner); err != nil {
		s.fail(w, "updating status", err)
		return
	}
	s.renderDetailPartial(w, r, inc.ID, fmt.Sprintf("Status set to %s.", status))
}

func (s *Server) handleFeedback(w http.ResponseWriter, r *http.Request) {
	inc := s.loadIncident(w, r)
	if inc == nil {
		return
	}
	correct := r.FormValue("correct") == "true"
	if err := s.db.SetIncidentFeedbackByID(r.Context(), inc.ID, correct); err != nil {
		s.fail(w, "saving feedback", err)
		return
	}

	flash := "Marked incorrect — thanks for the feedback."
	if correct {
		flash = "Marked correct — added to the runbook knowledge base."
		title := fmt.Sprintf("Confirmed: %s on %s", inc.Fingerprint, time.Now().Format("2006-01-02"))
		content := fmt.Sprintf("Alert fingerprint %s confirmed correct via dashboard on %s.\nRoot cause: %s",
			inc.Fingerprint, time.Now().UTC().Format(time.RFC3339), inc.RootCause)
		if err := s.db.UpsertRunbook(r.Context(), title, content); err != nil {
			slog.Warn("runbook upsert failed", "error", err)
		}
	}
	s.renderDetailPartial(w, r, inc.ID, flash)
}

func (s *Server) handleNote(w http.ResponseWriter, r *http.Request) {
	id := parseID(r)
	body := strings.TrimSpace(r.FormValue("body"))
	if body == "" {
		http.Error(w, "empty note", http.StatusBadRequest)
		return
	}
	author := strings.TrimSpace(r.FormValue("author"))
	if author == "" {
		author = "engineer"
	}
	if err := s.db.AddNote(r.Context(), id, author, body); err != nil {
		s.fail(w, "adding note", err)
		return
	}
	s.renderNotesPartial(w, id, "Note added.")
}

func (s *Server) handleRerun(w http.ResponseWriter, r *http.Request) {
	inc := s.loadIncident(w, r)
	if inc == nil {
		return
	}
	alert := webhook.Alert{
		Fingerprint: inc.Fingerprint,
		Source:      inc.Source,
		ServiceName: inc.Service,
		AlertName:   inc.AlertName,
		Severity:    inc.Severity,
		Description: inc.Description,
		StartsAt:    inc.StartsAt,
		Labels:      inc.Labels,
	}

	flash := "Re-investigation queued — it will appear as a new incident."
	if !s.pool.Submit(alert) {
		flash = "Could not queue: the worker pool is full. Try again shortly."
	} else {
		_ = s.db.AddNote(r.Context(), inc.ID, "system", "Re-investigation queued from the dashboard.")
	}
	s.renderDetailPartial(w, r, inc.ID, flash)
}

// ─── Rendering helpers ───────────────────────────────────────────────────────

func (s *Server) render(w http.ResponseWriter, page, tmpl string, data any) {
	t, ok := s.pages[page]
	if !ok {
		s.fail(w, "unknown page", fmt.Errorf("%s", page))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, tmpl, data); err != nil {
		slog.Error("template render failed", "page", page, "tmpl", tmpl, "error", err)
	}
}

// renderDetailPartial re-renders the incident detail card (for htmx swaps).
func (s *Server) renderDetailPartial(w http.ResponseWriter, r *http.Request, id int64, flash string) {
	inc, err := s.db.GetIncident(r.Context(), id)
	if err != nil {
		s.fail(w, "reloading incident", err)
		return
	}
	s.render(w, "incident", "incident_detail", detailVM{Incident: inc, Flash: flash})
}

// renderNotesPartial re-renders just the notes block.
func (s *Server) renderNotesPartial(w http.ResponseWriter, id int64, flash string) {
	notes, err := s.db.ListNotes(context.Background(), id)
	if err != nil {
		s.fail(w, "reloading notes", err)
		return
	}
	s.render(w, "incident", "incident_notes", detailVM{Incident: &store.Incident{ID: id}, Notes: notes, Flash: flash})
}

// loadIncident fetches the {id} path incident or writes an error response.
func (s *Server) loadIncident(w http.ResponseWriter, r *http.Request) *store.Incident {
	id := parseID(r)
	if id == 0 {
		http.Error(w, "bad id", http.StatusBadRequest)
		return nil
	}
	inc, err := s.db.GetIncident(r.Context(), id)
	if err != nil {
		http.Error(w, "incident not found", http.StatusNotFound)
		return nil
	}
	return inc
}

func (s *Server) fail(w http.ResponseWriter, what string, err error) {
	slog.Error("dashboard error", "what", what, "error", err)
	http.Error(w, "internal error: "+what, http.StatusInternalServerError)
}

// ─── Small helpers ───────────────────────────────────────────────────────────

func parseID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func isHTMX(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true"
}
