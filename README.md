# Agent On Call

An autonomous incident response agent written in Go. When an alert fires via Alertmanager or PagerDuty, the agent investigates — querying Prometheus, Loki, deployment history, Kubernetes, and a runbook store, then posts a structured root-cause report to Slack. Typical time from alert to report: under 90 seconds.

## How it works

The agent runs a ReAct loop (Reason → Act → Observe) for each alert. An LLM receives the alert details and decides which tools to call and in what order. Each tool result is appended to the conversation and the model reasons over all accumulated evidence before producing a final structured answer.

Tools available to the LLM:
- `query_prometheus` — error rate, p99 latency, CPU, pod restarts
- `get_recent_deployments` — deploys in the last 2 hours, flagged if within 30 min of alert
- `query_loki` — top error patterns by frequency with a log sample
- `get_pod_status` — running/crashed pods, OOMKill, CrashLoopBackOff
- `search_runbooks` — full-text search over past incident runbooks

The output is a Slack Block Kit message with a confidence badge (High / Medium / Low), root cause, supporting evidence, and remediation steps. A threaded follow-up carries the raw data. Two feedback buttons let on-call engineers confirm or reject the finding — confirmed root causes are written back into the runbook store so future investigations benefit from them.

## Stack

| Component | Technology |

| Language | Go 1.22 |
| LLM | Groq API — `openai/gpt-oss-120b` (any tool-use-capable Groq model) |
| Webhook sources | Alertmanager, PagerDuty V3 |
| Metrics | Prometheus HTTP API |
| Logs | Loki (LogQL) |
| Deployments | PostgreSQL |
| Kubernetes | client-go |
| Runbook search | PostgreSQL full-text search (tsvector + GIN index) |
| Notifications | Slack Block Kit |
| Agent metrics | Prometheus + Grafana |

## Quick start

**Prerequisites:** Go 1.22+, Docker, Docker Compose, a [Groq API key](https://console.groq.com), a Slack bot token.

```bash
git clone https://github.com/flames31/oncall-agent
cd oncall-agent
cp .env.example .env
# Edit .env — add GROQ_API_KEY and SLACK_BOT_TOKEN

./stack.sh up        # build + start the whole stack, wait until the agent is ready
./stack.sh seed      # seed the runbook knowledge base (run once)

./stack.sh break     # break the demo service — an alert fires in ~90s
#                      a report arrives in #incidents and on the dashboard
./stack.sh fix       # restore the demo service
```

Incident dashboard: http://localhost:8080 · Grafana (ops metrics): http://localhost:3000

> **Note on timing:** after `break`, an incident takes ~90s–2m to appear —
> Prometheus scrape (15s) + the rule's `for: 1m` + Alertmanager `group_wait` +
> the investigation itself. To re-investigate without waiting for a new alert
> (a still-firing alert won't re-send for an hour), use the **Re-run** button on
> the incident — it enqueues a fresh investigation as a new incident.

---

## Managing the stack

`./stack.sh` wraps Docker Compose (which must run from `deploy/`) with a few conveniences —
it waits for the agent to become healthy and prints the URLs. Common commands:

| Command | Does |
|---|---|
| `./stack.sh up` | Build (if needed) and start every service |
| `./stack.sh down` | Stop and remove containers (data volumes kept) |
| `./stack.sh restart [svc]` | Restart everything, or one service (e.g. `restart agent`) |
| `./stack.sh rebuild [svc]` | Rebuild images and restart (default: `agent` + `demo-service`) |
| `./stack.sh logs [svc]` | Follow logs (all, or one service) |
| `./stack.sh status` | Show container status |
| `./stack.sh psql` | Open a psql shell on the incidents database |
| `./stack.sh seed` · `break` · `fix` | Seed runbooks / drive the demo service |
| `./stack.sh nuke` | Full reset — also deletes data volumes (asks to confirm) |
| `./stack.sh help` | Full command list |

---

## Incident dashboard

A built-in web UI (served by the agent itself on `:8080`, no separate service or build step)
for browsing and acting on incidents. Every investigation is now persisted to the `incidents`
table, so the dashboard shows live and historical incidents — not just the ephemeral Slack posts.

- **Dashboard** (`/`) — summary cards (open / acknowledged / resolved, avg investigation time)
  and breakdowns by severity, confidence, top services, and the last 7 days. Auto-refreshes.
- **Incidents** (`/incidents`) — filterable, paginated list (status / severity / service / search).
- **Incident detail** (`/incidents/{id}`) — the full root-cause report (evidence, recommended
  actions, similar incidents) plus actions:
  - **Acknowledge / Resolve / Reopen** and assign an owner.
  - **Rate** the report ✅ Correct / ❌ Incorrect (a "Correct" rating is written back to the
    runbook store — the same learning loop the Slack buttons feed).
  - **Notes** — free-text comments for context and handoff.
  - **Re-run** — enqueue a fresh investigation (recorded as a new incident, preserving history).

Every action gives immediate feedback: a top load bar, per-button spinners, and a toast
confirmation. The UI is server-rendered Go `html/template` + [htmx](https://htmx.org) with
assets embedded in the binary via `go:embed`. It has no authentication — run it on a
trusted/internal network (like the existing `/metrics` and Grafana).

## Configuration

Secrets are loaded from `.env` via `${VAR}` expansion in `config.yaml`. Notable settings:

| Key | Default | Description |

| `groq_model` | `openai/gpt-oss-120b` | Any Groq model with tool-use support (must support function calling) |
| `worker_count` | `5` | Parallel investigation workers |
| `dedup_window_seconds` | `30` | Drops duplicate alerts within this window |
| `max_llm_iterations` | `5` | Max tool calls per investigation |
| `investigation_timeout_seconds` | `45` | Hard deadline per investigation |

## Endpoints

| Endpoint | Description |

| `POST /webhook` | Alertmanager or PagerDuty V3 webhook |
| `POST /slack/actions` | Slack button click payloads |
| `GET /healthz` | Health check — returns `ok` |
| `GET /metrics` | Prometheus metrics for the agent itself |
| `GET /` · `/incidents` · `/incidents/{id}` | Incident dashboard UI (+ `POST` actions for status, feedback, notes, re-run) |

## Project layout

```
cmd/agent/          entry point
cmd/demo-service/   breakable HTTP service used in the demo
internal/
  config/           YAML config loader
  webhook/          Alertmanager and PagerDuty parsers
  investigation/    worker pool, orchestrator, deduplicator, Prometheus metrics
  tools/            one file per data source (Prometheus, Loki, k8s, deployments, runbooks)
  llm/              Groq client, tool definitions, ReAct loop, dispatcher
  report/           Slack Block Kit builder and feedback parser
  store/            PostgreSQL migrations, incident + feedback writes, runbook upserts
  web/              incident dashboard — html/template + htmx UI, embedded assets
deploy/             Docker Compose stack, Prometheus rules, Grafana dashboard
scripts/            runbook seeding script
```
