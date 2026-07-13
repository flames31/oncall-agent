//go:build integration

// Integration smoke test for the incident store + dashboard handlers against a
// real Postgres. Run with:
//
//	ONCALL_TEST_DSN='postgres://oncall:oncall@localhost:5433/oncall?sslmode=disable' \
//	    go test -tags integration ./internal/web/ -run TestDashboardEndToEnd -v
package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/flames31/oncall-agent/internal/investigation"
	"github.com/flames31/oncall-agent/internal/llm"
	"github.com/flames31/oncall-agent/internal/store"
	"github.com/flames31/oncall-agent/internal/webhook"
)

func TestDashboardEndToEnd(t *testing.T) {
	dsn := os.Getenv("ONCALL_TEST_DSN")
	if dsn == "" {
		t.Skip("set ONCALL_TEST_DSN to run the integration test")
	}

	db, err := store.New(dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer db.Close()

	ctx := context.Background()
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// ── Store: create → complete a healthy incident ──────────────────────
	alert := webhook.Alert{
		Fingerprint: "fp-e2e-1", Source: "alertmanager", ServiceName: "checkout",
		AlertName: "HighErrorRate", Severity: "critical", Description: "5xx spike",
		StartsAt: time.Now(), Labels: map[string]string{"env": "prod"},
	}
	id, err := db.CreateIncident(ctx, alert)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	result := &llm.InvestigationResult{
		RootCause: "bad deploy v2.1", Confidence: "high",
		Evidence:           []string{"error rate 12% after v2.1"},
		RecommendedActions: []string{"rollback to v2.0"},
		SimilarIncidents:   []string{"INC-42"},
		IterationsUsed:     4, TokensUsed: 2100, ModelUsed: "llama-3.3",
	}
	if err := db.CompleteIncident(ctx, id, result, 1234, "170000.001"); err != nil {
		t.Fatalf("complete: %v", err)
	}

	// A second, failed incident for stats variety.
	id2, _ := db.CreateIncident(ctx, webhook.Alert{Fingerprint: "fp-e2e-2", ServiceName: "api", Severity: "warning", AlertName: "Latency"})
	if err := db.FailIncident(ctx, id2, "timeout"); err != nil {
		t.Fatalf("fail: %v", err)
	}

	// ── Store reads ──────────────────────────────────────────────────────
	got, err := db.GetIncident(ctx, id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.RootCause != "bad deploy v2.1" || got.Result == nil || got.Result.IterationsUsed != 4 {
		t.Fatalf("unexpected incident: %+v", got)
	}
	list, total, err := db.ListIncidents(ctx, store.IncidentFilter{Severity: "critical"})
	if err != nil || total < 1 || len(list) < 1 {
		t.Fatalf("list critical: total=%d err=%v", total, err)
	}
	if _, err := db.IncidentStats(ctx); err != nil {
		t.Fatalf("stats: %v", err)
	}

	// ── HTTP: serve the dashboard ────────────────────────────────────────
	pool := investigation.NewPool(1, investigation.WorkerConfig{DB: db}) // not Start()ed
	mux := http.NewServeMux()
	New(db, pool).Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	mustGet(t, srv.URL+"/", "Dashboard")
	mustGet(t, srv.URL+"/incidents", "HighErrorRate")
	mustGet(t, srv.URL+"/incidents/"+itoa(id), "bad deploy v2.1")

	// Actions
	mustPost(t, srv.URL+"/incidents/"+itoa(id)+"/status", url.Values{"status": {"acknowledged"}, "owner": {"alice"}}, "acknowledged")
	mustPost(t, srv.URL+"/incidents/"+itoa(id)+"/feedback", url.Values{"correct": {"true"}}, "runbook")
	mustPost(t, srv.URL+"/incidents/"+itoa(id)+"/notes", url.Values{"author": {"bob"}, "body": {"investigating now"}}, "investigating now")
	mustPost(t, srv.URL+"/incidents/"+itoa(id)+"/rerun", url.Values{}, "queued")

	// Verify persistence of the actions.
	after, _ := db.GetIncident(ctx, id)
	if after.Status != "acknowledged" || after.Owner != "alice" || after.FeedbackCorrect == nil || !*after.FeedbackCorrect {
		t.Fatalf("actions not persisted: status=%s owner=%s fb=%v", after.Status, after.Owner, after.FeedbackCorrect)
	}
	notes, _ := db.ListNotes(ctx, id)
	if len(notes) < 2 { // the manual note + the system re-run note
		t.Fatalf("expected >=2 notes, got %d", len(notes))
	}
	t.Logf("OK — incident %d acknowledged by %s, %d notes, feedback=%v", id, after.Owner, len(notes), *after.FeedbackCorrect)

	// Optionally dump rendered HTML for visual inspection.
	if dir := os.Getenv("ONCALL_DUMP_DIR"); dir != "" {
		dump := func(name, u string) {
			resp, _ := http.Get(u)
			defer resp.Body.Close()
			_ = os.WriteFile(dir+"/"+name, []byte(readAll(resp)), 0o644)
		}
		dump("dashboard.html", srv.URL+"/")
		dump("incidents.html", srv.URL+"/incidents")
		dump("incident.html", srv.URL+"/incidents/"+itoa(id))
		t.Logf("dumped HTML to %s", dir)
	}
}

func mustGet(t *testing.T, u, want string) {
	t.Helper()
	resp, err := http.Get(u)
	if err != nil {
		t.Fatalf("GET %s: %v", u, err)
	}
	defer resp.Body.Close()
	body := readAll(resp)
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s: status %d\n%s", u, resp.StatusCode, body)
	}
	if !strings.Contains(body, want) {
		t.Fatalf("GET %s: body missing %q", u, want)
	}
}

func mustPost(t *testing.T, u string, form url.Values, want string) {
	t.Helper()
	resp, err := http.PostForm(u, form)
	if err != nil {
		t.Fatalf("POST %s: %v", u, err)
	}
	defer resp.Body.Close()
	body := readAll(resp)
	if resp.StatusCode != 200 {
		t.Fatalf("POST %s: status %d\n%s", u, resp.StatusCode, body)
	}
	if want != "" && !strings.Contains(body, want) {
		t.Fatalf("POST %s: body missing %q\n%s", u, want, body)
	}
}

func readAll(resp *http.Response) string {
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}
