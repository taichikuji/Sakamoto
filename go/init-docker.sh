#!/usr/bin/env bash
set +x
set -euo pipefail

fail() { printf '%s\n' "$*" >&2; exit 1; }

(( $# <= 1 )) || fail "Usage: bash go/init-docker.sh [test.wav|test.opusframes]"
docker compose version >/dev/null 2>&1 || fail "Docker Compose v2 is required."
context="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
dotenv="$context/../.env"
unset TOKEN
if [[ -n ${SAKAMOTO_GO_TOKEN:-} ]]; then
    export TOKEN="$SAKAMOTO_GO_TOKEN"
    unset SAKAMOTO_GO_TOKEN
    [[ -f $dotenv ]] || dotenv=/dev/null
fi
[[ -r $dotenv ]] || fail "Put your separate dev bot TOKEN in the repository .env."

guild=()
if [[ -n ${SAKAMOTO_GO_GUILD_ID:-} ]]; then
    guild=(--env SAKAMOTO_GO_GUILD_ID)
fi

mount=()
integrations=()
if [[ -n ${SAKAMOTO_GO_STEAM_TOKEN:-} ]]; then
    export SAKAMOTO_GO_STEAM_TOKEN
    integrations=(-f "$context/compose.steam.yml")
fi
export SAKAMOTO_GO_DOCKER_TARGET="${SAKAMOTO_GO_DOCKER_TARGET:-text}"
case $SAKAMOTO_GO_DOCKER_TARGET in text|voice|candidate) ;; *) fail "Use text, voice or candidate." ;; esac
if (( $# == 1 )); then
    export SAKAMOTO_GO_DOCKER_TARGET=voice
    [[ -f $1 && -r $1 ]] || fail "Use a readable test clip."
    case $1 in
        *.wav|*.opusframes) extension=${1##*.} ;;
        *) fail "Use a .wav or .opusframes test clip." ;;
    esac
    clip="$(realpath -- "$1")"
    [[ $clip != *:* && $clip != *$'\n'* && $clip != *$'\r'* ]] || fail "Unsupported characters in clip path."
    mount=(--volume "$clip:/test-audio.$extension:ro")
fi

exec docker compose --project-name sakamoto-go-migration --env-file "$dotenv" -f "$context/compose.yml" \
    "${integrations[@]}" \
    run --rm --build --no-deps -T --name sakamoto-go-migration "${mount[@]}" "${guild[@]}" bot
