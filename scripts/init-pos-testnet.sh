#!/bin/sh
set -eu
umask 077

bootstrap=/bootstrap/testnet
if [ ! -d "$bootstrap" ]; then
    if [ -e /bootstrap/ready ]; then
        echo 'Missing PoS bootstrap; restore its volume.' >&2
        exit 1
    fi
    staging=$(mktemp -d /bootstrap/.init.XXXXXX)
    trap 'rm -rf -- "$staging"' EXIT
    bcposnode init-testnet --out "$staging/testnet" --validators 4 \
        --hosts node0,node1,node2,node3 --p2p-port 27656 --rpc-port 8080 --reserve 2
    mv "$staging/testnet" "$bootstrap"
fi

install_node() (
    node=$1
    home="/nodes/$node/home"
    if [ -d "$home" ]; then
        for file in genesis.json config.json wallet.key validator.key network.key; do
            cmp "$bootstrap/$node/$file" "$home/$file"
        done
        return
    fi
    if [ -e /bootstrap/ready ]; then
        echo "Missing $node home; restore its volume before starting." >&2
        exit 1
    fi
    staging=$(mktemp -d "/nodes/$node/.init.XXXXXX")
    trap 'rm -rf -- "$staging"' EXIT
    cp -R "$bootstrap/$node/." "$staging/"
    mv "$staging" "$home"
)

for node in node0 node1 node2 node3; do
    install_node "$node"
done

install_wallet() (
    template="$bootstrap/node0/wallet.key"
    if [ ! -e /wallet/sender.key ]; then
        staging=$(mktemp -d /wallet/.init.XXXXXX)
        trap 'rm -rf -- "$staging"' EXIT
        cp "$template" "$staging/sender.key"
        # Publish without replacing a key created by another initializer.
        ln "$staging/sender.key" /wallet/sender.key || cmp "$template" /wallet/sender.key
    fi
    cmp "$template" /wallet/sender.key
)
install_wallet
touch /bootstrap/ready
