package web

import (
	"fmt"
	"strings"
	"time"
)

// severityClass maps an alert severity to a CSS badge class.
func severityClass(sev string) string {
	switch strings.ToLower(sev) {
	case "critical", "page", "fatal":
		return "sev-critical"
	case "warning", "warn":
		return "sev-warning"
	default:
		return "sev-info"
	}
}

// confidenceClass maps LLM confidence to a CSS badge class.
func confidenceClass(c string) string {
	switch strings.ToLower(c) {
	case "high":
		return "conf-high"
	case "medium":
		return "conf-medium"
	case "low":
		return "conf-low"
	default:
		return "conf-none"
	}
}

// statusClass maps incident lifecycle status to a CSS badge class.
func statusClass(s string) string {
	switch strings.ToLower(s) {
	case "resolved":
		return "st-resolved"
	case "acknowledged":
		return "st-ack"
	default:
		return "st-open"
	}
}

// humanDuration renders a millisecond duration as "820ms" or "12.4s".
func humanDuration(ms int64) string {
	if ms <= 0 {
		return "—"
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%.1fs", float64(ms)/1000)
}

// humanAgo renders a rough "time since" string.
func humanAgo(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// barPct returns a width percentage (0–100) for a bar chart value.
func barPct(v, max int) int {
	if max <= 0 {
		return 0
	}
	p := v * 100 / max
	if p < 2 && v > 0 {
		return 2 // keep tiny bars visible
	}
	return p
}
