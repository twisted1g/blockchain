#!/bin/sh
set -eu
umask 077

bootstrap=/bootstrap/testnet
wallet_key=/wallet/sender.key

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

create_wallet() (
    staging=$(mktemp -d /wallet/.init.XXXXXX)
    trap 'rm -rf -- "$staging"' EXIT

    address=$(bcctl keygen --out "$staging/sender.key")
    mv "$staging/sender.key" "$wallet_key"
    printf '%s\n' "$address"
)

funded_address() {
    if [ -n "${BC_GENESIS_ADDRESS:-}" ]; then
        jq -ner --arg address "$BC_GENESIS_ADDRESS" \
            '$address | select(test("^[0-9a-fA-F]{64}$")) | ascii_downcase' ||
            fail "BC_GENESIS_ADDRESS must be a 64-digit hexadecimal address"
    elif [ -f "$wallet_key" ]; then
        bcctl address --key "$wallet_key"
    else
        create_wallet
    fi
}

create_testnet() (
    address=$1
    shift
    staging=$(mktemp -d /bootstrap/.init.XXXXXX)
    trap 'rm -rf -- "$staging"' EXIT

    bcnode testnet --home "$staging/comet" --o "$staging/testnet" --v "$#"
    genesis="$staging/testnet/node0/config/genesis.json"
    payouts="$staging/payouts.jsonl"
    for node do
        config="$staging/testnet/$node/config"
        validator=$(jq -er '.address' "$config/priv_validator_key.json")
        payout=$(bcctl keygen --out "$config/reward.key")
        jq -cn --arg validator "$validator" --arg address "$payout" \
            '{$validator, $address}' >> "$payouts"
    done
    jq --arg address "$address" --slurpfile payouts "$payouts" \
        '.chain_id = ("v2-" + .chain_id) | .app_state = {protocol_version: 2, accounts: [{address: $address, balance: 100}], rewards: {reserve: 2, $payouts}}' \
        "$genesis" > "$staging/genesis.json"
    for node do
        cp "$staging/genesis.json" "$staging/testnet/$node/config/genesis.json"
    done
    mv "$staging/testnet" "$bootstrap"
)

install_node() (
    node=$1
    template="$bootstrap/$node"
    node_home="/nodes/$node/home"
    if [ -d "$node_home" ]; then
        for file in genesis.json priv_validator_key.json node_key.json; do
            cmp "$template/config/$file" "$node_home/config/$file"
        done
        return
    fi

    if [ -e /bootstrap/ready ]; then
        fail "Missing $node home for an initialized testnet. Restore its volume before starting."
    fi
    staging=$(mktemp -d "/nodes/$node/.init.XXXXXX")
    trap 'rm -rf -- "$staging"' EXIT
    cp -R "$template/." "$staging/"
    mv "$staging" "$node_home"
)

set -- node0 node1 node2 node3
if [ ! -d "$bootstrap" ]; then
    address=$(funded_address)
    create_testnet "$address" "$@"
else
    jq -e '.app_state.protocol_version == 2' \
        "$bootstrap/node0/config/genesis.json" >/dev/null ||
        fail "This testnet uses an older protocol. Start v2 with a new Compose project and fresh volumes."
    if [ -n "${BC_GENESIS_ADDRESS:-}" ]; then
        address=$(funded_address)
        jq -e --arg address "$address" '.app_state.accounts[0].address == $address' \
            "$bootstrap/node0/config/genesis.json" >/dev/null ||
            fail "BC_GENESIS_ADDRESS differs from the existing testnet genesis"
    fi
fi

for node do
    install_node "$node"
done
touch /bootstrap/ready
