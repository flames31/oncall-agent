package web

import (
	"bytes"
	"testing"
	"time"

	"github.com/flames31/oncall-agent/internal/llm"
	"github.com/flames31/oncall-agent/internal/store"
)

// TestTemplatesRender ensures every page and partial parses and executes with
// representative data — catching template syntax / field errors at test time
// rather than at runtime in production.
func TestTemplatesRender(t *testing.T) {
	s := New(nil, nil) // New only parses templates; nil deps are fine here.

	correct := true
	inc := &store.Incident{
		ID: 1, Fingerprint: "abc123", Service: "checkout", AlertName: "HighErrorRate",
		Severity: "critical", Status: "open", Confidence: "high", RootCause: "bad deploy",
		Model: "llama", Iterations: 4, Tokens: 2100, InvestigationMS: 1234,
		StartsAt: time.Now(), CreatedAt: time.Now(), FeedbackCorrect: &correct,
		Result: &llm.InvestigationResult{
			RootCause: "bad deploy", Confidence: "high",
			Evidence:           []string{"error spike after v2"},
			RecommendedActions: []string{"rollback"},
			SimilarIncidents:   []string{"INC-42"},
		},
	}
	notes := []store.Note{{ID: 1, IncidentID: 1, Author: "eng", Body: "looking", CreatedAt: time.Now()}}
	stats := &store.Stats{
		Total: 3, Open: 1, Resolved: 2, AvgInvestigationMS: 1500,
		Severity:    []store.Count{{Label: "critical", Count: 2}, {Label: "warning", Count: 1}},
		Confidence:  []store.Count{{Label: "high", Count: 3}},
		TopServices: []store.Count{{Label: "checkout", Count: 3}},
		Daily:       []store.Count{{Label: "Jan 01", Count: 3}},
	}

	cases := []struct {
		page, tmpl string
		data       any
	}{
		{"dashboard", "layout", dashboardVM{Nav: "dashboard", Stats: stats, Recent: []store.Incident{*inc}}},
		{"dashboard", "dashboard_recent", dashboardVM{Recent: []store.Incident{*inc}}},
		{"incidents", "layout", listVM{Nav: "incidents", Incidents: []store.Incident{*inc}, Total: 1, Page: 1, Pages: 1}},
		{"incidents", "incident_rows", listVM{Incidents: []store.Incident{*inc}, Total: 1, Page: 2, Pages: 3, Filter: store.IncidentFilter{Status: "open"}}},
		{"incident", "layout", detailVM{Nav: "incidents", Incident: inc, Notes: notes}},
		{"incident", "incident_detail", detailVM{Incident: inc, Flash: "done"}},
		{"incident", "incident_notes", detailVM{Incident: inc, Notes: notes}},
	}

	for _, c := range cases {
		var buf bytes.Buffer
		tmpl, ok := s.pages[c.page]
		if !ok {
			t.Fatalf("page %q not found", c.page)
		}
		if err := tmpl.ExecuteTemplate(&buf, c.tmpl, c.data); err != nil {
			t.Errorf("render %s/%s: %v", c.page, c.tmpl, err)
			continue
		}
		if buf.Len() == 0 {
			t.Errorf("render %s/%s produced empty output", c.page, c.tmpl)
		}
	}
}
