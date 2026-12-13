#!/bin/sh
set -eu
umask 077

nodes="node0 node1 node2 node3"
address=${BC_GENESIS_ADDRESS:-}
staging=
trap 'if [ -n "$staging" ]; then rm -rf -- "$staging"; fi' EXIT

if [ ! -d /bootstrap/testnet ]; then
    if ! jq -ne --arg address "$address" \
        '$address | length == 64 and (test("[^0-9a-fA-F]") | not)' >/dev/null; then
        echo "Set BC_GENESIS_ADDRESS to the address of the funded wallet" >&2
        exit 1
    fi
    staging=$(mktemp -d /bootstrap/.init.XXXXXX)
    bcnode testnet --home "$staging/comet" --o "$staging/testnet" --v 4
    jq --arg address "$address" \
        '.app_state = {accounts: [{address: ($address | ascii_downcase), balance: 100}]}' \
        "$staging/testnet/node0/config/genesis.json" > "$staging/genesis.json"
    for node in $nodes; do
        cp "$staging/genesis.json" "$staging/testnet/$node/config/genesis.json"
    done
    mv "$staging/testnet" /bootstrap/testnet
    rm -rf -- "$staging"
    staging=
fi

if [ -n "$address" ] && ! jq -e --arg address "$address" \
    '.app_state.accounts[0].address == ($address | ascii_downcase)' \
    /bootstrap/testnet/node0/config/genesis.json >/dev/null; then
    echo "BC_GENESIS_ADDRESS differs from the existing testnet genesis" >&2
    exit 1
fi

for node in $nodes; do
    source="/bootstrap/testnet/$node"
    destination="/nodes/$node/home"
    if [ -d "$destination" ]; then
        cmp "$source/config/genesis.json" "$destination/config/genesis.json"
        cmp "$source/config/priv_validator_key.json" "$destination/config/priv_validator_key.json"
        cmp "$source/config/node_key.json" "$destination/config/node_key.json"
    elif [ -e /bootstrap/ready ]; then
        echo "Missing $node home for an initialized testnet. Restore its volume before starting." >&2
        exit 1
    else
        staging=$(mktemp -d "/nodes/$node/.init.XXXXXX")
        cp -R "$source/." "$staging/"
        mv "$staging" "$destination"
        staging=
    fi
done

touch /bootstrap/ready
