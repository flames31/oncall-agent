#!/usr/bin/env bash
#
# stack.sh — manage the on-call agent demo stack.
#
# The compose file lives in deploy/ and uses paths relative to it
# (../.env, ../config.yaml), so this script always runs compose from there.
#
# Usage:  ./stack.sh <command> [args]
# Run    ./stack.sh help   for the full list.

set -euo pipefail

# ── Resolve paths ─────────────────────────────────────────────────────────
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEPLOY="$ROOT/deploy"
COMPOSE=(docker compose)
DEMO_URL="http://localhost:9001"
AGENT_URL="http://localhost:8080"

# ── Pretty output ─────────────────────────────────────────────────────────
if [ -t 1 ]; then
  C_B="\033[1m"; C_G="\033[32m"; C_Y="\033[33m"; C_R="\033[31m"; C_0="\033[0m"
else
  C_B=""; C_G=""; C_Y=""; C_R=""; C_0=""
fi
say()  { printf "${C_B}▸ %s${C_0}\n" "$*"; }
ok()   { printf "${C_G}✓ %s${C_0}\n" "$*"; }
warn() { printf "${C_Y}! %s${C_0}\n" "$*"; }
die()  { printf "${C_R}✗ %s${C_0}\n" "$*" >&2; exit 1; }

compose() { ( cd "$DEPLOY" && "${COMPOSE[@]}" "$@" ); }

require_docker() {
  docker info >/dev/null 2>&1 || die "Docker daemon is not running. Start Docker Desktop and retry."
}

# Wait until the agent reports it is serving (nice feedback on 'up').
wait_for_agent() {
  say "waiting for the agent to be ready…"
  for _ in $(seq 1 45); do
    if curl -fsS "$AGENT_URL/healthz" >/dev/null 2>&1; then
      ok "agent healthy — dashboard at ${AGENT_URL}"
      return 0
    fi
    if compose logs agent 2>/dev/null | grep -q "groq ping failed"; then
      warn "agent failed its Groq check — see: ./stack.sh logs agent"
      return 1
    fi
    sleep 2
  done
  warn "timed out waiting for the agent — check ./stack.sh logs agent"
  return 1
}

usage() {
  cat <<EOF
$(printf "${C_B}on-call agent — stack manager${C_0}")

  ./stack.sh <command> [args]

$(printf "${C_B}Lifecycle${C_0}")
  up            Build (if needed) and start every service in the background
  down          Stop and remove all containers (data volumes are kept)
  stop          Stop containers without removing them
  start         Start previously-stopped containers
  restart [svc] Restart everything, or just one service (e.g. restart agent)
  rebuild [svc] Rebuild images and restart (default: agent + demo-service)
  nuke          Stop everything AND delete data volumes (full reset)

$(printf "${C_B}Inspect${C_0}")
  status        Show container status
  logs [svc]    Follow logs (all services, or one)
  psql          Open a psql shell on the incidents database

$(printf "${C_B}Demo helpers${C_0}")
  seed          Seed the runbook knowledge base (run once)
  break         Break the demo service (triggers an alert in ~90s)
  fix           Restore the demo service to healthy
  open          Print the useful URLs (dashboard, Grafana, Prometheus)

  help          Show this message
EOF
}

# ── Commands ──────────────────────────────────────────────────────────────
cmd="${1:-help}"; shift || true

case "$cmd" in
  up)
    require_docker
    say "starting the stack (building images as needed)…"
    compose up -d --build
    ok "containers started"
    wait_for_agent || true
    echo
    say "URLs:"
    echo "   dashboard   ${AGENT_URL}"
    echo "   grafana     http://localhost:3000"
    echo "   prometheus  http://localhost:9090"
    ;;

  down)
    require_docker
    say "stopping and removing containers (volumes kept)…"
    compose down
    ok "stack down"
    ;;

  stop)   require_docker; say "stopping containers…"; compose stop; ok "stopped" ;;
  start)  require_docker; say "starting containers…"; compose start; ok "started"; wait_for_agent || true ;;

  restart)
    require_docker
    if [ $# -gt 0 ]; then say "restarting $*…"; compose restart "$@"; else say "restarting all…"; compose restart; fi
    ok "restarted"
    if [ $# -eq 0 ] || printf '%s\n' "$@" | grep -qx agent; then wait_for_agent || true; fi
    ;;

  rebuild)
    require_docker
    targets=("$@"); [ ${#targets[@]} -eq 0 ] && targets=(agent demo-service)
    say "rebuilding: ${targets[*]}…"
    compose up -d --build "${targets[@]}"
    ok "rebuilt ${targets[*]}"
    wait_for_agent || true
    ;;

  nuke)
    require_docker
    warn "this deletes ALL data volumes (postgres, prometheus, loki, grafana)."
    printf "type 'yes' to confirm: "; read -r ans
    [ "$ans" = "yes" ] || die "aborted"
    compose down -v
    ok "stack and volumes removed"
    ;;

  status|ps) require_docker; compose ps ;;
  logs)      require_docker; compose logs -f "$@" ;;
  psql)      require_docker; compose exec postgres psql -U oncall ;;

  seed)
    say "seeding runbooks…"
    ( cd "$ROOT" && go run scripts/seed_runbooks.go )
    ok "runbooks seeded"
    ;;

  break) curl -fsS "$DEMO_URL/break" >/dev/null && warn "demo-service broken — an alert should fire in ~90s" ;;
  fix)   curl -fsS "$DEMO_URL/fix"   >/dev/null && ok "demo-service restored" ;;

  open)
    echo "dashboard   ${AGENT_URL}"
    echo "grafana     http://localhost:3000"
    echo "prometheus  http://localhost:9090"
    echo "alertmgr    http://localhost:9093"
    ;;

  help|-h|--help) usage ;;
  *) warn "unknown command: $cmd"; echo; usage; exit 1 ;;
esac
