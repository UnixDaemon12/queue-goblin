#!/bin/bash
# Deploy the adjacent Compose stack. Docker and its Compose plugin must already
# be installed. This helper never installs prerequisites or changes host settings.
set -euo pipefail
export LC_ALL=C

fail() { printf '%s\n' "$1" >&2; exit 1; }
dry_run=false
case "$#" in
  0) ;;
  1) [[ "$1" == --dry-run ]] || fail 'Usage: deploy.sh [--dry-run]'; dry_run=true ;;
  *) fail 'Usage: deploy.sh [--dry-run]' ;;
esac

# rename-compat: begin
# GLUARR_IMAGE_REF, the name from before the rename to Queue Goblin, works
# until 1.2; GLUARR_IMAGE_DIGEST was retired before it.
[[ -z ${GLUARR_IMAGE_DIGEST+x} ]] || fail 'GLUARR_IMAGE_DIGEST is no longer supported. Use QUEUE_GOBLIN_IMAGE_REF=@sha256:<64 lowercase hex characters> instead.'
# So do the stack variables GLUARR_ALLOW_HTTP and GLUARR_TRUSTED_PROXIES.
for rest in IMAGE_REF ALLOW_HTTP TRUSTED_PROXIES; do
  old_name=GLUARR_$rest new_name=QUEUE_GOBLIN_$rest
  if [[ -n ${!old_name:-} ]]; then
    [[ -z ${!new_name:-} || ${!new_name} == "${!old_name}" ]] || fail "$new_name and $old_name are both set, to different values. Keep only $new_name."
    printf -v "$new_name" '%s' "${!old_name}"
    export "${new_name?}"
    printf 'Notice: %s works until 1.2; rename it to %s.\n' "$old_name" "$new_name" >&2
  fi
done
# rename-compat: end
[[ -z ${QUEUE_GOBLIN_IMAGE_DIGEST+x} ]] || fail 'QUEUE_GOBLIN_IMAGE_DIGEST is no longer supported. Use QUEUE_GOBLIN_IMAGE_REF=@sha256:<64 lowercase hex characters> instead.'
QUEUE_GOBLIN_IMAGE_REF=${QUEUE_GOBLIN_IMAGE_REF:-:latest}
[[ ${#QUEUE_GOBLIN_IMAGE_REF} -le 128 ]] || fail 'Invalid QUEUE_GOBLIN_IMAGE_REF.'
[[ $QUEUE_GOBLIN_IMAGE_REF == :latest || $QUEUE_GOBLIN_IMAGE_REF =~ ^:(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$ || $QUEUE_GOBLIN_IMAGE_REF =~ ^@sha256:[0-9a-f]{64}$ ]] || fail 'Use QUEUE_GOBLIN_IMAGE_REF=:latest, :major.minor.patch[-prerelease], or @sha256:<64 lowercase hex characters>.'
export QUEUE_GOBLIN_IMAGE_REF
here=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
stack="$here/stack.yaml"
[[ -f "$stack" && -r "$stack" ]] || fail 'Place deploy.sh beside a readable stack.yaml.'

if "$dry_run"; then
  printf '%s\n' 'Dry run: no Docker calls or changes.' \
    "Image: ghcr.io/unixdaemon12/queue-goblin$QUEUE_GOBLIN_IMAGE_REF" \
    "Stack: $stack" \
    'Plan: on Linux, validate Compose project queue-goblin, pull queue-goblin, then run up -d --no-deps --pull never queue-goblin.' \
    'Compose uses --env-file /dev/null; no .env file is loaded.'
  # rename-compat: begin
  printf '%s\n' 'A stack deployed before the rename keeps Compose project gluarr and its volumes; its old container is replaced, and up runs with --remove-orphans, which removes any other service in project gluarr that stack.yaml does not name.'
  # rename-compat: end
  exit 0
fi
[[ $(uname -s) == Linux ]] || fail 'Deployment requires Linux. Use --dry-run to inspect the plan elsewhere.'
command -v docker >/dev/null 2>&1 || fail 'Install Docker and its Compose plugin before deploying.'
# Do not inherit alternate Compose files, profiles, project names or env files.
unset COMPOSE_FILE COMPOSE_PROJECT_NAME COMPOSE_PROFILES COMPOSE_ENV_FILES
unset COMPOSE_REMOVE_ORPHANS COMPOSE_IGNORE_ORPHANS
project=queue-goblin
extra=()
# rename-compat: begin
# A stack this script deployed before the rename to Queue Goblin keeps its
# data in Compose project gluarr's volumes (gluarr_gluarr-data). Keep that
# project, so the volumes stay in use, and replace its old gluarr container.
old_data=false new_data=false
docker volume inspect gluarr_gluarr-data >/dev/null 2>&1 && old_data=true
docker volume inspect queue-goblin_gluarr-data >/dev/null 2>&1 && new_data=true
if "$old_data" && "$new_data"; then
  fail 'Both gluarr_gluarr-data (from before the rename) and queue-goblin_gluarr-data exist, so which one holds your data is not clear. Keep the pair that holds your settings (gluarr_gluarr-data with gluarr_gluarr-keys, or queue-goblin_gluarr-data with queue-goblin_gluarr-keys), remove the other pair after a backup, then run this again; nothing was changed.'
fi
if "$old_data"; then
  project=gluarr
  extra=(--remove-orphans)
  printf '%s\n' 'Notice: keeping Compose project gluarr, whose volumes hold the data from before the rename; its old container is replaced, and --remove-orphans removes any other service in that project.' >&2
fi
# rename-compat: end
compose=(docker compose --project-name "$project" --project-directory "$here" --env-file /dev/null --file "$stack")
"${compose[@]}" config --quiet
"${compose[@]}" pull queue-goblin
"${compose[@]}" up -d --no-deps --pull never ${extra[@]+"${extra[@]}"} queue-goblin
