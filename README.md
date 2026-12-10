# Учебный блокчейн

Проект по разработке локального блокчейна на Go и CometBFT. Цель — запустить четыре валидатора на одном компьютере и проводить переводы через веб-кошелёк.

[План разработки](PLAN.md) · [Функции](FEATURES.md)

## Запуск четырёх валидаторов

Для первого запуска с Docker Compose соберите `bcctl` и создайте два ключа. Сеть выдаст первому адресу 100 тестовых единиц через общий `genesis.json`. У каждого из четырёх валидаторов свой ключ голосования, ключ P2P и том с данными.

```sh
GOTOOLCHAIN=auto go build ./cmd/bcctl
mkdir -p .bcctl
BC_GENESIS_ADDRESS=$(./bcctl keygen --out .bcctl/testnet-sender.key)
export BC_GENESIS_ADDRESS
recipient=$(./bcctl keygen --out .bcctl/testnet-recipient.key)
docker compose up -d --build
```

RPC узлов `node0`–`node3` доступен на `127.0.0.1` через порты `26657`, `26667`, `26677` и `26687` соответственно. Связь между валидаторами идёт по сети Compose. Когда `./bcctl status` покажет высоту больше нуля, отправьте перевод и прочитайте баланс на другом узле.

```sh
./bcctl transfer --key .bcctl/testnet-sender.key --to "$recipient" --amount 10
./bcctl balance "$BC_GENESIS_ADDRESS"
./bcctl --rpc http://127.0.0.1:26667 balance "$recipient"
```

Ожидаемые балансы — 90 у отправителя и 10 у получателя. `docker compose down` останавливает сеть и сохраняет тома. Для повторного запуска выполните `docker compose up -d`. Адрес начального счёта уже записан в genesis, поэтому `BC_GENESIS_ADDRESS` при повторном запуске можно не задавать.

### Приёмка сети

Сценарий использует Bash, Docker Compose, `curl`, `jq` и собранный `bcctl`. Он создаёт отдельный проект Compose с временными RPC-портами и удаляет его контейнеры, тома и образ после проверки.

```sh
bash scripts/smoke-testnet.sh
```

Сценарий сверяет хеш блока и `AppHash` на одной высоте, подтверждает переводы при четырёх и трёх узлах и проверяет остановку блоков при двух узлах. После возврата к кворуму ожидающий перевод подтверждается, отставшие валидаторы догоняют цепочку, а повторная отправка исходной подписанной транзакции отклоняется. После общего перезапуска ожидаются балансы 84 и 16, `nonce` 3 у отправителя и исходная история транзакций.

## Запуск одного узла

Соберите `bcnode` и `bcctl`, затем инициализируйте каталог узла. Для системного Go в Fedora 43 переменная `GOTOOLCHAIN=auto` разрешает загрузить версию компилятора из `go.mod`.

```sh
GOTOOLCHAIN=auto go build ./cmd/bcnode
GOTOOLCHAIN=auto go build ./cmd/bcctl
./bcnode init --home .bcnode
```

### Начальные балансы

Перед первым запуском создайте два ключа и внесите адрес отправителя с балансом 100 в `app_state.accounts` файла `.bcnode/config/genesis.json`. Следующие команды используют `jq`. Для новой сети выберите свежий каталог узла, если `.bcnode` уже запускался.

```sh
mkdir -p .bcctl
sender=$(./bcctl keygen --out .bcctl/sender.key)
recipient=$(./bcctl keygen --out .bcctl/recipient.key)

genesis=.bcnode/config/genesis.json
jq --arg address "$sender" '.app_state = {accounts: [{address: $address, balance: 100}]}' \
  "$genesis" > "$genesis.tmp" && mv "$genesis.tmp" "$genesis"
```

Запустите узел в другом терминале.

```sh
./bcnode start --home .bcnode --p2p.laddr tcp://127.0.0.1:26656
```

У каждого счёта в genesis 32-байтный адрес в hex, целый неотрицательный баланс и начальный `nonce` 0. Для новой сети с пустыми счетами задайте `"app_state": {"accounts": []}`. Прежний genesis без `app_state` сохраняет совместимость с цепочкой пустых блоков. `bcctl keygen` создаёт файл ключа с правами `0600` и печатает адрес.

### Перевод и проверка

Вернитесь в терминал, где задали `sender` и `recipient`.

```sh
./bcctl status
./bcctl balance "$sender"
./bcctl balance "$recipient"
./bcctl transfer --key .bcctl/sender.key --to "$recipient" --amount 10
./bcctl balance "$sender"
./bcctl balance "$recipient"
./bcctl tx HASH
```

Вместо `HASH` подставьте хеш из вывода `transfer`. После подтверждения отправитель увидит баланс 90 и `nonce=1`, а получатель — баланс 10 и `nonce=0`. При истечении времени ожидания `transfer` печатает хеш со статусом `unknown`. Позже результат можно получить через `bcctl tx`. Для другого RPC используйте `--rpc URL`.

Остановите узел через `Ctrl+C` и снова выполните `start` с тем же `--home`. Снова запросите оба баланса и транзакцию по хешу. Счета, текущая высота и `AppHash` хранятся в `.bcnode/data/application.sqlite`, транзакции по хешу ищутся в индексе CometBFT `kv`, включённом по умолчанию.
