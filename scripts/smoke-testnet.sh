#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
compose=(docker compose -p "blockchain-smoke-$BASHPID-$RANDOM")
export BC_GENESIS_ADDRESS='' BC_RPC_PORT_0='' BC_RPC_PORT_1='' BC_RPC_PORT_2='' BC_RPC_PORT_3=''

cleanup() {
    local status=$?
    trap - EXIT
    if (( status != 0 )); then
        "${compose[@]}" logs --tail=25 >&2 || true
    fi
    "${compose[@]}" down --volumes --rmi all || status=1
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

"${compose[@]}" start --wait --wait-timeout 120 node2
check quorum

"${compose[@]}" start --wait --wait-timeout 120 node3
check recovered

"${compose[@]}" down
"${compose[@]}" up --no-build --wait --wait-timeout 120
check restarted
