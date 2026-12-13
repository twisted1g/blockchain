#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
bcctl=${BCCTL:-"$root/bcctl"}
command -v "$bcctl" >/dev/null || { echo "Build bcctl first or set BCCTL" >&2; exit 1; }

work=$(mktemp -d)
project=$(printf 'blockchain-smoke-%s' "${work##*.}" | tr '[:upper:]' '[:lower:]')
compose=(docker compose -f "$root/compose.yaml" -p "$project")

cleanup() {
    local status=$?
    trap - EXIT
    if (( status != 0 )); then
        "${compose[@]}" logs --tail=25 >&2 || true
    fi
    "${compose[@]}" down --volumes --rmi all || status=1
    rm -rf -- "$work"
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

export BC_RPC_PORT_0='' BC_RPC_PORT_1='' BC_RPC_PORT_2='' BC_RPC_PORT_3=''
BC_GENESIS_ADDRESS=$("$bcctl" keygen --out "$work/sender.key")
export BC_GENESIS_ADDRESS
sender=$BC_GENESIS_ADDRESS
recipient=$("$bcctl" keygen --out "$work/recipient.key")

endpoints=()
refresh_endpoints() {
    local node address
    for node in "$@"; do
        address=$("${compose[@]}" port "node$node" 26657)
        endpoints[node]="http://$address"
    done
}

rpc() {
    local node=$1
    curl --silent --show-error --noproxy '*' --max-time 3 "${endpoints[node]}/$2" | jq -ce '.result'
}

ctl() {
    local node=$1
    shift
    "$bcctl" --rpc "${endpoints[node]}" --timeout 10s "$@"
}

field() {
    local key=$1 output=$2 part
    local -a parts
    read -ra parts <<< "$output"
    for part in "${parts[@]}"; do
        if [[ $part == "$key="* ]]; then
            printf '%s\n' "${part#*=}"
            return
        fi
    done
    return 1
}

expect() {
    if [[ $1 != "$2" ]]; then
        printf '%s: expected %s, got %s\n' "$3" "$1" "$2" >&2
        exit 1
    fi
}

wait_for() {
    local deadline=$((SECONDS + 90))
    until "$@" >/dev/null 2>&1; do
        if (( SECONDS >= deadline )); then
            echo "Timed out waiting for $*" >&2
            exit 1
        fi
        sleep 1
    done
}

reached_height() {
    local target=$1 node
    shift
    for node in "$@"; do
        rpc "$node" status | jq -e --argjson target "$target" \
            '.sync_info | (.latest_block_height | tonumber) >= $target and (.catching_up | not)' \
            >/dev/null || return 1
    done
}

height() {
    rpc "$1" status | jq -er '.sync_info.latest_block_height'
}

signed_vote() {
    "${compose[@]}" exec -T "node$1" cat /node/home/data/priv_validator_state.json |
        jq -e '(.height | tonumber) > 0 and .step >= 2'
}

check_chain() {
    local h=$1 node block app reference_block reference_app
    shift
    wait_for reached_height "$((h + 1))" "$@"
    reference_block=$(rpc "$1" "block?height=$h" | jq -er '.block_id.hash | select(length == 64)')
    reference_app=$(rpc "$1" "block_results?height=$h" | jq -er '.app_hash | select(length == 44)')
    for node in "${@:2}"; do
        block=$(rpc "$node" "block?height=$h" | jq -er '.block_id.hash')
        app=$(rpc "$node" "block_results?height=$h" | jq -er '.app_hash')
        expect "$reference_block" "$block" "node$node block hash at height $h"
        expect "$reference_app" "$app" "node$node AppHash at height $h"
    done
}

check_balances() {
    local balance=$1 received=$2 nonce=$3 node from to
    shift 3
    for node in "$@"; do
        from=$(ctl "$node" balance "$sender")
        to=$(ctl "$node" balance "$recipient")
        expect "$balance/$nonce" "$(field balance "$from")/$(field nonce "$from")" "node$node sender balance/nonce"
        expect "$received/0" "$(field balance "$to")/$(field nonce "$to")" "node$node recipient balance/nonce"
    done
}

transfer() {
    ctl 0 transfer --key "$work/sender.key" --to "$recipient" --amount "$1"
}

echo "Starting four validators"
"${compose[@]}" up -d --build
refresh_endpoints 0 1 2 3
wait_for reached_height 2 0 1 2 3
rpc 0 validators | jq -e '.validators | length == 4 and all(.[]; .voting_power == "1")' >/dev/null
for node in 0 1 2 3; do
    wait_for signed_vote "$node"
done
check_balances 100 0 0 0 1 2 3

first=$(transfer 10)
expect confirmed "$(field status "$first")" "transfer with four validators"
first_hash=$(field hash "$first")
first_height=$(field height "$first")
check_chain "$first_height" 0 1 2 3
check_balances 90 10 1 0 1 2 3
expect "$first" "$(ctl 0 tx "$first_hash")" "transaction lookup"
echo "Four validators agree on block and AppHash at height $first_height. Balances are 90/10."

"${compose[@]}" stop node3
second=$(transfer 5)
expect confirmed "$(field status "$second")" "transfer with three validators"
check_chain "$(field height "$second")" 0 1 2
check_balances 85 15 2 0 1 2
echo "Three validators confirmed a new transfer. Balances are 85/15."

"${compose[@]}" stop node2
sleep 2
height0=$(height 0)
height1=$(height 1)
if pending=$(ctl 0 --timeout 5s transfer --key "$work/sender.key" --to "$recipient" --amount 1); then
    echo "A transfer confirmed with only two validators" >&2
    exit 1
fi
expect unknown "$(field status "$pending")" "transfer without quorum"
pending_hash=$(field hash "$pending")
expect "$height0" "$(height 0)" "node0 height without quorum"
expect "$height1" "$(height 1)" "node1 height without quorum"
check_balances 85 15 2 0 1
echo "Two validators stopped producing blocks at height $height0."

"${compose[@]}" start node2
refresh_endpoints 2
wait_for reached_height "$((height0 + 1))" 0 1 2
wait_for ctl 0 tx "$pending_hash"
resumed=$(ctl 0 tx "$pending_hash")
expect confirmed "$(field status "$resumed")" "transfer after quorum recovery"
resumed_height=$(field height "$resumed")
check_chain "$resumed_height" 0 1 2

"${compose[@]}" start node3
refresh_endpoints 3
check_chain "$resumed_height" 0 1 2 3
check_balances 84 16 3 0 1 2 3
expect "$resumed" "$(ctl 3 tx "$pending_hash")" "transaction on the recovered validator"
echo "Quorum recovered at height $resumed_height. Both returning validators caught up."

payload=$(rpc 0 "tx?hash=0x$first_hash" | jq -ce '{jsonrpc:"2.0", id:1, method:"broadcast_tx_sync", params:{tx:.tx}}')
replay=$(curl --silent --show-error --noproxy '*' --max-time 3 -H 'Content-Type: application/json' \
    --data "$payload" "${endpoints[3]}" | jq -er '.result.code')
expect 6 "$replay" "CheckTx code for replayed nonce"
echo "The original signed transaction was rejected when replayed."

"${compose[@]}" down
unset BC_GENESIS_ADDRESS
"${compose[@]}" up -d --no-build
refresh_endpoints 0 1 2 3
check_chain "$resumed_height" 0 1 2 3
check_balances 84 16 3 0 1 2 3
expect "$first" "$(ctl 0 tx "$first_hash")" "transaction after network restart"
echo "All four validators preserved the balances, nonces and history after restart."
