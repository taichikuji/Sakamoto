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

token=${SAKAMOTO_GO_TOKEN:-}
if [[ -z $token && -f $context/../.env ]]; then
    # Read only TOKEN, without executing the dotenv file or passing other secrets.
    token=$(awk '
        /^[[:space:]]*(export[[:space:]]+)?TOKEN[[:space:]]*=/ {
            sub(/^[^=]*=[[:space:]]*/, "")
            sub(/[[:space:]]+#.*/, "")
            sub(/[[:space:]]*$/, "")
            if ($0 ~ /^".*"$/ || $0 ~ /^\047.*\047$/) $0 = substr($0, 2, length($0) - 2)
            token = $0
        }
        END { print token }
    ' "$context/../.env")
fi
[[ $token =~ ^[A-Za-z0-9_.-]+$ && ${#token} -lt 1024 ]] ||
    fail "Set TOKEN in the repository .env to your separate dev bot token."

image=sakamoto-go-smoke
env -u TOKEN -u SAKAMOTO_GO_TOKEN docker build -t "$image" "$context"
# Send the token over stdin, not in Docker's inspectable container config.
exec env -u TOKEN -u SAKAMOTO_GO_TOKEN docker run --rm -i --name "$image" --env SAKAMOTO_GO_GUILD_ID "${mount[@]}" "$image" --token-stdin <<<"$token"
