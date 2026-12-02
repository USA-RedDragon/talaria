#!/bin/sh
# aio-smoke.sh IMAGE: runs the all-in-one image once with throwaway volumes and checks that Hermes (the agent
# gateway) answers its health check, the hub answers /healthz through the front on the published port, the
# first-run setup is offered and the container's own health check turns healthy, then runs hack/smoke.py: a chat that runs a command and takes an attached file. Removes the container and its
# volumes on exit, also on failure. CI runs it on the image that a pull request builds; run it by hand on any tag:
#   hack/aio-smoke.sh ghcr.io/usa-reddragon/talaria-aio:latest
set -eu
[ $# -eq 1 ] || { echo "usage: $0 IMAGE" >&2; exit 2; }
image=$1
name=talaria-aio-smoke-$$
port=${AIO_SMOKE_PORT:-18080}
deadline=${AIO_SMOKE_SECONDS:-300}
rc=0
cleanup() {
  if [ "$rc" != 0 ]; then docker logs --tail 80 "$name" 2>&1 || true; fi
  docker rm -f -v "$name" > /dev/null 2>&1 || true
  docker volume rm -f "$name-data" "$name-hermes" > /dev/null 2>&1 || true
}
trap 'rc=$?; cleanup; exit $rc' EXIT
docker run -d --name "$name" -p "127.0.0.1:$port:8080" \
  -e TALARIA_PUBLIC_URL="http://127.0.0.1:$port" -e TALARIA_DEMO=true \
  -v "$name-hermes:/opt/data" -v "$name-data:/talaria" "$image" > /dev/null
start=$(date +%s)
# wait_for DESCRIPTION COMMAND...: retries the command until it succeeds, the container stops or the deadline passes
wait_for() {
  desc=$1
  shift
  until "$@" > /dev/null 2>&1; do
    [ "$(($(date +%s) - start))" -lt "$deadline" ] || { echo "FAIL: $desc (after ${deadline}s)" >&2; return 1; }
    [ "$(docker inspect -f '{{.State.Running}}' "$name")" = true ] || { echo "FAIL: the container stopped ($desc)" >&2; return 1; }
    sleep 3
  done
  echo "ok: $desc"
}
setup_page() { curl -fsSL "http://127.0.0.1:$port/" | grep -qi 'setup'; }
healthy() { [ "$(docker inspect -f '{{.State.Health.Status}}' "$name")" = healthy ]; }
wait_for "Hermes gateway health (127.0.0.1:9120/api/health)" docker exec "$name" curl -fsS http://127.0.0.1:9120/api/health
wait_for "hub /healthz through the front, on the published port" curl -fsS "http://127.0.0.1:$port/healthz"
wait_for "the first-run setup page is served" setup_page
wait_for "the container's health check is healthy" healthy
docker exec -u hermes "$name" hermes config set model.provider custom:talaria-demo > /dev/null
docker exec -u hermes "$name" hermes config set model.default talaria-demo > /dev/null
# no one is there to approve the command the demo model runs
docker exec -u hermes "$name" hermes config set approvals.mode off > /dev/null
# A chat with the demo model: a command in the sandbox, and an attached file saved there with no setting
python3 "$(dirname "$0")/smoke.py" "http://127.0.0.1:$port" smoke "smoke-test-password-12"
