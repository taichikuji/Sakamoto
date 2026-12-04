#!/usr/bin/env bash
set +x
set -euo pipefail

fail() { printf '%s\n' "$*" >&2; exit 1; }

(( $# <= 1 )) || fail "Usage: bash go/init-docker.sh [test.opusframes]"
command -v docker >/dev/null || fail "Docker is required."
context="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
mount=()
if (( $# == 1 )); then
    [[ -f $1 && -r $1 && $1 == *.opusframes ]] || fail "Use a readable .opusframes test clip."
    clip="$(realpath -- "$1")"
    [[ $clip != *[,\"]* && $clip != *$'\n'* && $clip != *$'\r'* ]] || fail "Unsupported characters in clip path."
    mount=(--mount "type=bind,source=$clip,target=/test-audio.opusframes,readonly")
fi

if [[ -z ${SAKAMOTO_GO_GUILD_ID:-} ]]; then
    [[ -t 0 ]] || fail "Set SAKAMOTO_GO_GUILD_ID to your test server ID."
    read -rp "Test server ID: " SAKAMOTO_GO_GUILD_ID
fi
id=$SAKAMOTO_GO_GUILD_ID
[[ $id =~ ^[1-9][0-9]{0,19}$ ]] && { (( ${#id} < 20 )) || [[ $id < 18446744073709551616 ]]; } ||
    fail "Enter a valid Discord test server ID."

[[ -n ${SAKAMOTO_GO_TOKEN:-} || -t 0 ]] || fail "Set SAKAMOTO_GO_TOKEN to your separate dev bot token."

# Build without passing the developer token to the Docker build process.
image=sakamoto-go-smoke
env -u SAKAMOTO_GO_TOKEN docker build -t "$image" "$context"
if [[ -z ${SAKAMOTO_GO_TOKEN:-} ]]; then
    read -rsp "Dev bot token (not production): " SAKAMOTO_GO_TOKEN
    printf '\n'
fi
[[ -n ${SAKAMOTO_GO_TOKEN//[[:space:]]/} && $SAKAMOTO_GO_TOKEN != *$'\n'* && $SAKAMOTO_GO_TOKEN != *$'\r'* ]] || fail "A separate dev bot token is required."
export SAKAMOTO_GO_GUILD_ID
# Send the token over stdin, not in Docker's inspectable container config.
exec env -u SAKAMOTO_GO_TOKEN docker run --rm -i --name "$image" --env SAKAMOTO_GO_GUILD_ID "${mount[@]}" "$image" --token-stdin <<<"$SAKAMOTO_GO_TOKEN"
