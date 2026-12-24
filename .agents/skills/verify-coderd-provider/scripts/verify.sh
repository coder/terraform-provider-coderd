#!/usr/bin/env bash
# Drives the provider built from this checkout with the real Terraform CLI
# against a throwaway Coder deployment in Docker. See ../SKILL.md.
set -euo pipefail

SKILL_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
REPO=$(git -C "$SKILL_DIR" rev-parse --show-toplevel)
ROOT=${CODERD_VERIFY_ROOT:-${TMPDIR:-/tmp}/coderd-verify}
LABEL=coderd-verify.run
POSTGRES_IMAGE=us-docker.pkg.dev/coder-v2-images-public/public/postgres:17

usage() {
  cat <<'USAGE'
Usage: verify.sh <command>

  up [run-id]                 build the provider, start and seed Coder
  doctor                      read-only: is this run worth driving?
  build                       rebuild the provider into the live run
  dir <name>                  print the config directory <name>, creating it from
                              fixtures/<name>, or a skeleton if there is no fixture
  tf <name> <terraform args>  run terraform in that directory, record evidence
  api <METHOD> <path> [json]  call the Coder API as the admin, record evidence
  ls                          list runs
  down                        remove the containers and scratch, keep evidence/

Environment:
  CODERD_VERIFY_RUN         run to use; needed only when this checkout has several live runs
  CODERD_VERIFY_ROOT        where runs live (default: $TMPDIR/coderd-verify)
  CODER_IMAGE, CODER_VERSION, CODER_EXPERIMENTS, CODER_OAUTH2_PROVIDER_ENABLE,
  CODER_ENTERPRISE_LICENSE
                            read by `up`, same meaning as in integration/
USAGE
}

die() { echo "verify.sh: $*" >&2; exit 1; }

containers() { docker ps -aq --filter "label=$LABEL=$1"; }

# Sets RUN_ID and RUN: the named run, or the only live run of this checkout.
resolve_run() {
  local ids=() f
  if [ -n "${CODERD_VERIFY_RUN:-}" ]; then
    ids=("$CODERD_VERIFY_RUN")
  else
    for f in "$ROOT"/*/run.json; do
      [ -e "$f" ] || continue
      if [ "$(jq -r 'select(.torn_down_at == null) | .repo' "$f")" = "$REPO" ]; then
        ids+=("$(basename "$(dirname "$f")")")
      fi
    done
  fi
  [ ${#ids[@]} -gt 0 ] || die "no live run for $REPO; start one with: verify.sh up"
  [ ${#ids[@]} -eq 1 ] || die "several live runs (${ids[*]}); set CODERD_VERIFY_RUN"
  RUN_ID=${ids[0]}
  RUN=$ROOT/$RUN_ID
  [ -e "$RUN/run.json" ] || die "no run $RUN_ID in $ROOT"
}

build_provider() {
  (cd "$REPO" && CGO_ENABLED=0 go build -o "$RUN/bin/terraform-provider-coderd" .)
}

# request METHOD PATH: JSON body on stdin, response on stdout, non-zero on HTTP >= 400.
request() {
  local auth=()
  [ -e "$RUN/secret/header" ] && auth=(-H "@$RUN/secret/header")
  # Bash before 4.4 (macOS ships 3.2) calls a plain "${auth[@]}" unbound when empty.
  curl -sS --fail-with-body --max-time 60 -X "$1" ${auth[@]+"${auth[@]}"} \
    -H 'Content-Type: application/json' --data-binary @- "$(jq -r .url "$RUN/run.json")$2"
}

# wait_for SECONDS DESCRIPTION COMMAND...
wait_for() {
  local deadline=$((SECONDS + $1)) what=$2
  shift 2
  until "$@" >/dev/null 2>&1; do
    [ $SECONDS -lt $deadline ] || die "timed out waiting for $what"
    sleep 1
  done
}

provisioner_ready() {
  request GET /api/v2/organizations/default/provisionerdaemons </dev/null |
    jq -e 'any(.[]; .status == "idle" or .status == "busy")'
}

teardown() {
  local ids
  ids=$(containers "$RUN_ID")
  if [ -n "$ids" ]; then
    docker logs "coderd-verify-$RUN_ID-coder" >"$RUN/evidence/coder.log" 2>&1 || true
    # shellcheck disable=SC2086
    docker rm -fv $ids >/dev/null
  fi
  docker network ls -q --filter "label=$LABEL=$RUN_ID" | xargs -r docker network rm >/dev/null
  rm -rf "${RUN:?}"/{secret,bin,work,terraform.tfrc}
  if [ -e "$RUN/run.json" ]; then
    jq --arg t "$(date -u +%FT%TZ)" '.torn_down_at = $t' "$RUN/run.json" >"$RUN/run.json.tmp"
    mv "$RUN/run.json.tmp" "$RUN/run.json"
  fi
  # A launch that failed before it recorded anything leaves nothing to keep.
  if rmdir "$RUN/evidence" "$RUN" 2>/dev/null; then return; fi
  echo "evidence kept: $RUN/evidence ($(find "$RUN/evidence" -type f | wc -l) files)"
}

cmd_up() {
  local tool image port response
  for tool in docker terraform go curl jq git; do
    command -v "$tool" >/dev/null || die "$tool is not on PATH"
  done
  RUN_ID=${1:-$(date +%Y%m%d-%H%M%S)-$$}
  [[ $RUN_ID =~ ^[a-z0-9][a-z0-9-]*$ ]] || die "run id must match [a-z0-9-]+"
  RUN=$ROOT/$RUN_ID
  [ ! -e "$RUN" ] || die "$RUN already exists; pick another run id"
  image=${CODER_IMAGE:-ghcr.io/coder/coder}:${CODER_VERSION:-latest}

  umask 077
  mkdir -p "$RUN"/{bin,work,secret,evidence}
  trap 'echo "verify.sh: up failed, cleaning up" >&2; teardown' EXIT

  echo "building the provider from $REPO"
  build_provider
  cat >"$RUN/terraform.tfrc" <<TFRC
provider_installation {
  dev_overrides {
    "coder/coderd" = "$RUN/bin"
  }
  direct {}
}
TFRC

  echo "starting $image"
  docker pull -q "$POSTGRES_IMAGE" >/dev/null
  docker pull -q "$image" >/dev/null
  docker network create --label "$LABEL=$RUN_ID" "coderd-verify-$RUN_ID" >/dev/null
  docker run -d --name "coderd-verify-$RUN_ID-postgres" --label "$LABEL=$RUN_ID" \
    --network "coderd-verify-$RUN_ID" --network-alias postgres \
    -e POSTGRES_PASSWORD=postgres "$POSTGRES_IMAGE" >/dev/null
  # Same settings as StartCoder in integration/integration.go.
  docker run -d --name "coderd-verify-$RUN_ID-coder" --label "$LABEL=$RUN_ID" \
    --network "coderd-verify-$RUN_ID" -p 127.0.0.1::3000 \
    -e CODER_HTTP_ADDRESS=0.0.0.0:3000 \
    -e CODER_ACCESS_URL=http://localhost:3000 \
    -e CODER_TELEMETRY_ENABLE=false \
    -e CODER_DANGEROUS_DISABLE_RATE_LIMITS=true \
    -e CODER_EXPERIMENTS="${CODER_EXPERIMENTS:-}" \
    -e CODER_OAUTH2_PROVIDER_ENABLE="${CODER_OAUTH2_PROVIDER_ENABLE:-false}" \
    -e CODER_PG_CONNECTION_URL='postgres://postgres:postgres@postgres:5432/postgres?sslmode=disable' \
    "$image" >/dev/null
  port=$(docker port "coderd-verify-$RUN_ID-coder" 3000/tcp)
  jq -n --arg repo "$REPO" --arg image "$image" --arg url "http://$port" \
    --arg commit "$(git -C "$REPO" describe --always --dirty --abbrev=12)" \
    --arg terraform "$(terraform version -json | jq -r .terraform_version)" \
    '{repo: $repo, commit: $commit, image: $image, terraform: $terraform, url: $url}' >"$RUN/run.json"

  wait_for 120 "Coder to answer" request GET /api/v2/buildinfo </dev/null
  request GET /api/v2/buildinfo </dev/null |
    jq --slurpfile run "$RUN/run.json" '$run[0] + {coder: .version}' >"$RUN/run.json.tmp"
  mv "$RUN/run.json.tmp" "$RUN/run.json"
  jq -n '{email: "admin@coder.com", username: "admin", password: "InsecurePassw0rd!", trial: false}' |
    request POST /api/v2/users/first >/dev/null
  jq -n '{email: "admin@coder.com", password: "InsecurePassw0rd!"}' |
    request POST /api/v2/users/login | jq -j .session_token >"$RUN/secret/token"
  { printf 'Coder-Session-Token: '; cat "$RUN/secret/token"; } >"$RUN/secret/header"
  if [ -n "${CODER_ENTERPRISE_LICENSE:-}" ]; then
    response=$(jq -n '{license: env.CODER_ENTERPRISE_LICENSE}' | request POST /api/v2/licenses) ||
      die "Coder refused CODER_ENTERPRISE_LICENSE: $(jq -r '[.message, .detail] | map(values) | join(" ")' <<<"$response")"
  fi
  wait_for 60 "a provisioner daemon" provisioner_ready

  cmd_doctor
  trap - EXIT
  echo "run $RUN_ID is up"
}

cmd_doctor() {
  local failed=0 url
  url=$(jq -r .url "$RUN/run.json")
  check() { # check DESCRIPTION COMMAND...
    local what=$1
    shift
    if "$@" >/dev/null 2>&1; then echo "ok    $what"; else echo "FAIL  $what"; failed=1; fi
  }
  running() { [ "$(docker inspect -f '{{.State.Running}}' "coderd-verify-$RUN_ID-$1")" = true ]; }
  owns_port() { [ "http://$(docker port "coderd-verify-$RUN_ID-coder" 3000/tcp)" = "$url" ]; }
  is_admin() { request GET /api/v2/users/me </dev/null | jq -e '.username == "admin"'; }
  is_fresh() {
    [ -x "$RUN/bin/terraform-provider-coderd" ] &&
      [ -z "$(cd "$REPO" && find main.go go.mod go.sum internal -newer "$RUN/bin/terraform-provider-coderd")" ]
  }
  echo "run       $RUN_ID ($RUN)"
  echo "coder     $url $(request GET /api/v2/buildinfo </dev/null 2>/dev/null | jq -r .version)"
  echo "terraform $(jq -r .terraform "$RUN/run.json")"
  echo "license   $(request GET /api/v2/entitlements </dev/null 2>/dev/null |
    jq -r 'if .has_license | not then "no (licensed features are off)"
      elif .features.multiple_organizations.enabled then "Premium"
      else "Enterprise (organizations, custom roles and service accounts are off)" end')"
  check "postgres container is running" running postgres
  check "coder container is running" running coder
  check "$url belongs to this run" owns_port
  check "admin session is valid" is_admin
  check "a provisioner daemon is online" provisioner_ready
  check "provider binary is newer than the source (else: verify.sh build)" is_fresh
  return $failed
}

# Sets DIR to the config directory called $1.
config_dir() {
  [[ ${1:-} =~ ^[a-z0-9][a-z0-9-]*$ ]] || die "config name must match [a-z0-9-]+"
  DIR=$RUN/work/$1
  [ ! -d "$DIR" ] || return 0
  if [ -d "$SKILL_DIR/fixtures/$1" ]; then
    cp -R "$SKILL_DIR/fixtures/$1" "$DIR"
  else
    mkdir "$DIR"
    cat >"$DIR/main.tf" <<'TF'
terraform {
  required_providers {
    coderd = {
      source = "coder/coderd"
    }
  }
}
TF
  fi
}

# record NAME SHOWN_COMMAND COMMAND...: run, show and save stdout, stderr and exit code.
record() {
  local name=$1 shown=$2 file code=0
  shift 2
  file=$(printf '%s/evidence/%03d-%s.txt' "$RUN" \
    $(($(find "$RUN/evidence" -name '[0-9]*.txt' | wc -l) + 1)) "$name")
  "$@" >"$file.out" 2>"$file.err" || code=$?
  {
    printf '$ %s\n--- stdout\n' "$shown"
    cat "$file.out"
    printf '\n--- stderr\n'
    cat "$file.err"
    printf '\n--- exit code: %s\n' "$code"
  } | sed 's/\x1b\[[0-9;]*m//g' >"$file"
  rm "$file.out" "$file.err"
  # The file keeps Terraform's banner that names our binary; the screen skips it.
  sed '/development overrides are in effect/,/^╵/d' "$file"
  echo "--- evidence: $file"
  return $code
}

cmd_tf() {
  local name=${1:-}
  config_dir "$name"
  shift
  [ $# -gt 0 ] || die "usage: verify.sh tf <name> <terraform args>"
  # A clean environment: a CODER_* or TF_* variable of the host must never
  # redirect an apply to a real deployment.
  record "tf-$name-$1" "terraform$(printf ' %q' "$@")" env -i PATH="$PATH" HOME="$HOME" \
    CHECKPOINT_DISABLE=1 TF_INPUT=0 TF_CLI_CONFIG_FILE="$RUN/terraform.tfrc" \
    CODER_URL="$(jq -r .url "$RUN/run.json")" CODER_SESSION_TOKEN="$(cat "$RUN/secret/token")" \
    terraform -chdir="$DIR" "$@"
}

cmd_api() {
  [ $# -ge 2 ] || die "usage: verify.sh api <METHOD> <path> [json]"
  [[ $2 == /api/* ]] || die "path must start with /api/"
  call() { printf '%s' "${3:-}" | request "$1" "$2" | jq .; }
  record "api-$1" "$1 $2${3:+ $3}" call "$@"
}

cmd_ls() {
  local f
  for f in "$ROOT"/*/run.json; do
    [ -e "$f" ] || continue
    jq -r --arg id "$(basename "$(dirname "$f")")" \
      '[$id, (if .torn_down_at then "down" else "live" end), .image, .repo] | @tsv' "$f"
  done
}

command=${1:-}
[ $# -eq 0 ] || shift
case $command in
  up) cmd_up "$@" ;;
  ls) cmd_ls ;;
  doctor) resolve_run; cmd_doctor ;;
  build) resolve_run; build_provider ;;
  dir) resolve_run; config_dir "$@"; echo "$DIR" ;;
  tf) resolve_run; cmd_tf "$@" ;;
  api) resolve_run; cmd_api "$@" ;;
  down) resolve_run; teardown ;;
  *) usage; [ "$command" = help ] || exit 2 ;;
esac
