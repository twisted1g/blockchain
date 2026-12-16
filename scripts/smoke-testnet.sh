#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
compose=(docker compose -f compose.cometbft.yaml -p "blockchain-smoke-$BASHPID-$RANDOM")
export BC_GENESIS_ADDRESS='' BC_RPC_PORT_0='' BC_RPC_PORT_1='' BC_RPC_PORT_2='' BC_RPC_PORT_3='' BC_API_PORT='' BC_WEB_PORT=''

cleanup() {
    local status=$?
    trap - EXIT
    if (( status != 0 )); then
        "${compose[@]}" logs --tail=25 >&2 || true
    fi
    "${compose[@]}" --profile tools down --volumes --rmi all || status=1
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

check() {
    "${compose[@]}" run --rm --no-deps -T --entrypoint sh cli /usr/local/bin/check-testnet.sh "$1"
}

"${compose[@]}" up --build --wait --wait-timeout 120
check four

"${compose[@]}" stop node3
check three

"${compose[@]}" stop node2
check two

"${compose[@]}" start node2
check quorum

"${compose[@]}" start node3
check recovered

"${compose[@]}" down
"${compose[@]}" up --no-build --wait --wait-timeout 120
check restarted

"${compose[@]}" run --build --rm --no-deps -T \
    -e BC_API_SMOKE_MODE=send -e BC_API_URL=http://api:8080 \
    test go test ./... -count=1 -v
"${compose[@]}" down
"${compose[@]}" up --no-build --wait --wait-timeout 120
"${compose[@]}" run --rm --no-deps -T \
    -e BC_API_SMOKE_MODE=verify -e BC_API_URL=http://api:8080 \
    test go test ./internal/httpapi -run '^TestTestnetAPI$' -count=1 -v
