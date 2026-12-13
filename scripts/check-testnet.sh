#!/bin/sh
set -eu
umask 077

die() {
    printf '%s\n' "$*" >&2
    exit 1
}

[ "$#" -eq 1 ] || die "Usage: check-testnet.sh STEP"
step=$1
sender_key=/wallet/sender.key
work=/wallet/.smoke
sender=$(bcctl address --key "$sender_key")
if [ "$step" = four ]; then
    mkdir "$work"
    bcctl keygen --out "$work/recipient.key" >/dev/null
fi
recipient=$(bcctl address --key "$work/recipient.key")

expect() {
    [ "$1" = "$2" ] || die "$3: expected $1, got $2"
}

ctl() (
    node=$1
    shift
    bcctl --rpc "http://$node:26657" --timeout 10s "$@"
)

rpc() (
    response=$(wget -q -Y off -T 3 -O - "http://$1:26657/$2")
    printf '%s\n' "$response" | jq -ce '.result'
)

check_history() (
    node=$1
    count=$2
    for filter in "transfer.sender = '$sender'" "transfer.recipient = '$recipient'"; do
        payload=$(jq -cn --arg query "$filter" \
            '{jsonrpc:"2.0", id:1, method:"tx_search", params:{$query}}')
        response=$(wget -q -Y off -T 3 -O - --header 'Content-Type: application/json' \
            --post-data "$payload" "http://$node:26657") || exit 1
        printf '%s\n' "$response" | jq -e --argjson count "$count" \
            '.result | (.total_count | tonumber) == $count and all(.txs[]; (.tx_result.code // 0) == 0)' \
            >/dev/null || exit 1
    done
)

record_reward() (
    block=$(rpc node0 "block?height=$1")
    printf '%s\n' "$block" | jq -er '.block.header.proposer_address' >> "$work/rewarded-proposers"
)

check_rewards() (
    genesis=$(rpc node0 genesis)
    payouts=$(printf '%s\n' "$genesis" | jq -cer '.genesis.app_state.rewards.payouts[]')
    for node do
        printf '%s\n' "$payouts" | while IFS= read -r payout; do
            validator=$(printf '%s\n' "$payout" | jq -er '.validator')
            address=$(printf '%s\n' "$payout" | jq -er '.address')
            expected=$(jq -Rn --arg validator "$validator" --rawfile rewarded "$work/rewarded-proposers" \
                '[($rewarded | split("\n")[]) | select(. == $validator)] | length')
            balance=$(ctl "$node" balance "$address")
            expect "$expected/0" "$(field balance "$balance")/$(field nonce "$balance")" "$node reward balance/nonce for $validator"
        done
    done
)

field() (
    line=" $2"
    case "$line" in
        *" $1="*)
            value=${line#*" $1="}
            printf '%s\n' "${value%%[[:space:]]*}"
            ;;
        *) die "Missing $1 in: $2" ;;
    esac
)

wait_for() {
    attempts=0
    until "$@" >/dev/null 2>&1; do
        attempts=$((attempts + 1))
        [ "$attempts" -lt 90 ] || die "Timed out waiting for $*"
        sleep 1
    done
}

reached_height() (
    target=$1
    shift
    for node do
        status=$(rpc "$node" status) || return 1
        printf '%s\n' "$status" | jq -e --argjson target "$target" \
            '.sync_info | (.latest_block_height | tonumber) >= $target and .catching_up == false' ||
            return 1
    done
)

block_identity() (
    block=$(rpc "$1" "block?height=$2")
    results=$(rpc "$1" "block_results?height=$2")
    hash=$(printf '%s\n' "$block" | jq -er '.block_id.hash | select(length == 64)')
    app_hash=$(printf '%s\n' "$results" | jq -er '.app_hash | select(length == 44)')
    printf '%s %s\n' "$hash" "$app_hash"
)

check_chain() (
    height=$1
    shift
    wait_for reached_height "$((height + 1))" "$@"
    reference=$(block_identity "$1" "$height")
    shift
    for node do
        actual=$(block_identity "$node" "$height")
        expect "$reference" "$actual" "block hash and AppHash on $node at height $height"
    done
)

check_balances() (
    expected_sender=$1
    expected_recipient=$2
    expected_nonce=$3
    shift 3
    for node do
        from=$(ctl "$node" balance "$sender")
        to=$(ctl "$node" balance "$recipient")
        expect "$expected_sender/$expected_nonce" "$(field balance "$from")/$(field nonce "$from")" "$node sender balance/nonce"
        expect "$expected_recipient/0" "$(field balance "$to")/$(field nonce "$to")" "$node recipient balance/nonce"
    done
)

transfer() {
    ctl node0 --timeout "$1" transfer --key "$sender_key" --to "$recipient" --amount "$2"
}

heights() (
    node0=$(rpc node0 status)
    node1=$(rpc node1 status)
    printf '%s\n%s\n' "$node0" "$node1" | jq -er '.sync_info.latest_block_height'
)

check_replay() (
    first=$(rpc node0 "tx?hash=0x$(cat "$work/first-hash")")
    payload=$(printf '%s\n' "$first" | jq -c '{jsonrpc:"2.0", id:1, method:"broadcast_tx_sync", params:{tx:.tx}}')
    response=$(wget -q -Y off -T 3 -O - --header 'Content-Type: application/json' \
        --post-data "$payload" "http://node3:26657")
    printf '%s\n' "$response" | jq -e \
        '.result.code == 6 or ((.error.data // "") | contains("tx already exists in cache"))' >/dev/null ||
        die "Expected the signed transaction to be rejected on replay: $response"
)

case "$step" in
    four)
        wait_for reached_height 2 node0 node1 node2 node3
        validators=$(rpc node0 validators)
        printf '%s\n' "$validators" | jq -e '.validators | length == 4 and all(.[]; .voting_power == "1")' >/dev/null
        check_balances 100 0 0 node0 node1 node2 node3
        touch "$work/rewarded-proposers"
        check_rewards node0 node1 node2 node3

        result=$(transfer 10s 10)
        expect confirmed "$(field status "$result")" "transfer with four validators"
        hash=$(field hash "$result")
        printf '%s\n' "$hash" > "$work/first-hash"
        check_chain "$(field height "$result")" node0 node1 node2 node3
        record_reward "$(field height "$result")"
        check_rewards node0 node1 node2 node3
        check_balances 90 10 1 node0 node1 node2 node3
        expect "$result" "$(ctl node0 tx "$hash")" "transaction lookup"
        wait_for check_history node0 1
        echo "Four validators agree on the block and AppHash. Balances are 90/10."
        ;;
    three)
        result=$(transfer 10s 5)
        expect confirmed "$(field status "$result")" "transfer with three validators"
        check_chain "$(field height "$result")" node0 node1 node2
        record_reward "$(field height "$result")"
        check_rewards node0 node1 node2
        check_balances 85 15 2 node0 node1 node2
        echo "Three validators confirmed a transfer. Balances are 85/15."
        ;;
    two)
        # A block already in flight can finish after the third validator stops.
        sleep 2
        before=$(heights)
        if result=$(transfer 5s 1 2>&1); then
            die "A transfer confirmed with only two validators"
        fi
        expect unknown "$(field status "$result")" "transfer without quorum"
        expect "$before" "$(heights)" "height on both validators without quorum"
        check_balances 85 15 2 node0 node1
        field hash "$result" > "$work/pending-hash"
        echo "Two validators stopped producing blocks."
        ;;
    quorum)
        hash=$(cat "$work/pending-hash")
        wait_for ctl node0 tx "$hash"
        result=$(ctl node0 tx "$hash")
        expect confirmed "$(field status "$result")" "transfer after quorum recovery"
        height=$(field height "$result")
        printf '%s\n' "$height" > "$work/resumed-height"
        check_chain "$height" node0 node1 node2
        echo "The pending transfer confirmed after quorum recovered."
        ;;
    recovered)
        check_chain "$(cat "$work/resumed-height")" node0 node1 node2 node3
        result=$(ctl node3 tx "$(cat "$work/pending-hash")")
        expect confirmed "$(field status "$result")" "transaction on the recovered validator"
        check_replay
        check_balances 84 16 3 node0 node1 node2 node3
        check_rewards node0 node1 node2 node3
        wait_for check_history node3 3
        echo "The fourth validator caught up and rejected the replayed transfer."
        ;;
    restarted)
        check_chain "$(cat "$work/resumed-height")" node0 node1 node2 node3
        check_balances 84 16 3 node0 node1 node2 node3
        check_rewards node0 node1 node2 node3
        for node in node0 node1 node2 node3; do
            result=$(ctl "$node" tx "$(cat "$work/first-hash")")
            expect confirmed "$(field status "$result")" "transaction on $node after restart"
            wait_for check_history "$node" 3
        done
        echo "All four validators preserved balances, nonces and the indexed transaction."
        ;;
    *) die "Unknown test step: $step" ;;
esac
