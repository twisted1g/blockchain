# CometBFT

Сохранённый запуск прежнего движка. Штатный `compose.yaml` использует PoS.
Для подключения `bcapi` к CometBFT без Docker укажите `--backend cometbft`.
В веб-интерфейсе этого тестнета доступны кошелёк для переводов и обозреватель.
Стейкинг и карта сети требуют PoS. [Функции HTTP API](API.md).

## Запуск

Из корня репозитория выполните команды с Docker и Docker Compose.

```sh
docker compose -f compose.cometbft.yaml up --build --wait
docker compose -f compose.cometbft.yaml run --rm cli status
```

При первом запуске Compose создаёт общий `genesis.json` и ключи узлов. По умолчанию 100 единиц начисляются тестовому кошельку, чей ключ хранится в томе `wallet` по пути `/wallet/sender.key`. Чтобы начислить этот баланс своему кошельку, перед первым запуском задайте его публичный адрес в `BC_GENESIS_ADDRESS`.

Отдельно genesis выделяет две единицы на награды. За блок с хотя бы одним успешным переводом предложивший его валидатор получает одну единицу, пока в резерве есть средства. Ключ кошелька для выплат хранится по пути `/node/home/config/reward.key` в контейнере валидатора.

CLI подключается к `node0` по внутренней сети Compose. На хосте RPC слушает `127.0.0.1` на портах `26657`, `26667`, `26677` и `26687` для узлов с `node0` по `node3`. Порты можно задать через `BC_RPC_PORT_0`–`BC_RPC_PORT_3`.

HTTP API доступен по адресу `http://127.0.0.1:8080/api/v1`. Он предоставляет статус, баланс, отправку подписанных транзакций, блоки и историю адреса. Порт задаётся через `BC_API_PORT`, разрешённые браузерные origins — через `BC_API_CORS_ORIGINS`. [Контракт и примеры](API.md).

Веб-кошелёк и обозреватель доступны по адресу `http://localhost:3000`. Создайте кошелёк в браузере, скопируйте адрес и пополните его переводом с `/wallet/sender.key` через CLI. Ключ сохраняется в браузере и используется для подписи переводов. Порт задаётся через `BC_WEB_PORT`. [Запуск, хранение ключа и проверки интерфейса](../web/README.md).

```sh
curl http://127.0.0.1:8080/api/v1/status
curl 'http://127.0.0.1:8080/api/v1/blocks?limit=2'
```

## Первый перевод

Команды ниже используют автоматически созданный кошелёк. Для повторного запуска примера получите адрес существующего получателя командой `address --key /wallet/recipient.key` вместо `keygen`.

```sh
sender=$(docker compose -f compose.cometbft.yaml run --rm -T cli address --key /wallet/sender.key)
recipient=$(docker compose -f compose.cometbft.yaml run --rm -T cli keygen --out /wallet/recipient.key)
docker compose -f compose.cometbft.yaml run --rm cli transfer --key /wallet/sender.key --to "$recipient" --amount 10
docker compose -f compose.cometbft.yaml run --rm cli balance "$sender"
docker compose -f compose.cometbft.yaml run --rm cli --rpc http://node1:26657 balance "$recipient"
```

После первого перевода у отправителя 90 единиц и `nonce=1`, у получателя 10 единиц. Команда `transfer` выводит хеш. Подставьте его вместо `HASH` для просмотра результата и высоты блока.

```sh
docker compose -f compose.cometbft.yaml run --rm cli tx HASH
```

Если `transfer` вывел `status=unknown`, результат подтверждения ещё неизвестен. Проверьте хеш через `tx` перед повторной отправкой.

Для поиска исходящих переводов по адресу запросите индекс CometBFT. Для входящих используйте `transfer.recipient` и адрес получателя.

```sh
curl --get --data-urlencode "query=\"transfer.sender = '$sender'\"" \
  http://127.0.0.1:26657/tx_search
```

## Остановка и сброс

`docker compose -f compose.cometbft.yaml down` останавливает сеть и сохраняет тома. `docker compose -f compose.cometbft.yaml up --wait` продолжает работу с теми же данными. Для запуска с чистого состояния используйте `docker compose -f compose.cometbft.yaml down --volumes`. Эта команда удаляет цепочку и ключи проекта Compose.

Для v2 требуются новый genesis, пустые тома и новые ключи кошельков. Если тестнет предыдущей версии уже создан, остановите его командой `docker compose -f compose.cometbft.yaml down` и запустите `docker compose -f compose.cometbft.yaml -p blockchain-v2 up --build --wait`. Для последующих команд этого тестнета используйте тот же `-p blockchain-v2`. Старые тома сохраняются. Для одновременной работы двух тестнетов задайте разные порты RPC, API и веб-интерфейса.

## Приложение ABCI

`bcnode` запускает CometBFT v0.40.1 и приложение ABCI в одном процессе.
Кошелёк и запросы к RPC доступны через `bcctl`.

`InitChain` загружает из genesis поле `app_state`. Внутри него
`protocol_version` равно `2`. Массив `accounts` задаёт уникальные адреса
с неотрицательными балансами и нулевым начальным nonce. Объект `rewards`
задаёт неотрицательный `reserve` и массив `payouts`. Каждая запись выплаты
связывает адрес валидатора `validator` (20 байтов) и адрес кошелька `address`
(32 байта). Оба адреса записываются в hex. Сумма балансов и резерва помещается
в `int64`.

1. `CheckTx` проверяет перевод по последнему подтверждённому состоянию.
2. `FinalizeBlock` последовательно исполняет переводы и при наличии успешного
   перевода и положительного резерва начисляет автору одну единицу.
   Успешный перевод выдаёт событие `transfer` с индексируемыми атрибутами
   `sender` и `recipient`.
3. `Commit` одной транзакцией SQLite сохраняет изменения счетов, резерв,
   высоту и `AppHash`. Первый commit также сохраняет начальные счета и
   адреса выплат. Приложение обновляет подтверждённый снимок после успешной записи.

`Info` возвращает подтверждённую высоту и хеш состояния. Запрос ABCI
`/balance` принимает 32 байта адреса и возвращает баланс и nonce на последней
подтверждённой высоте. Для неизвестного адреса оба значения равны нулю.
Запросы к старым высотам и запросы доказательств отклоняются.

```text
AppHash = SHA3-256("blockchain:rewards:v2" || 0x00 || accounts_hash[32]
                  || reserve:i64 || payout_record*)
payout_record = validator_hex[40] || wallet_address[32]
```

В `reserve` используется big-endian. Записи выплат сортируются по
40-символьному адресу валидатора в нижнем регистре. В обоих движках
`accounts_hash` вычисляется одинаково. При сверке исполнения PoS и CometBFT
сопоставляются результаты переводов, балансы, nonce и выплаты при одинаковом
порядке операций и соответствующих авторах блоков.

[Приложение ABCI](../internal/app/application.go) · [Награды и AppHash](../internal/app/rewards.go) · [Хеш счетов](TECHNICAL-DESIGN.md#двоичный-блок-и-вычисление-apphash)

## Проверки

### Без контейнеров

Из корня репозитория с Go 1.27.5 и Node.js 22.18 или новее в поддерживаемой ветке Node.js:

```sh
go test ./...
go vet ./...
npm --prefix web ci
npm --prefix web test
npm --prefix web run build
```

Браузерные сценарии с имитацией API запускаются отдельно. [Инструкция для Playwright](../web/README.md#проверки).

### С локальным тестнетом

```sh
docker compose -f compose.cometbft.yaml run --build --rm -T test
bash scripts/smoke-testnet.sh
```

Команда `test` запускает Go-тесты. Сетевой сценарий создаёт отдельный проект Compose с временными портами и томами. Он проверяет переводы, награды и исчерпание резерва, индексирование адресов, совпадение хешей, остановку блоков при потере кворума, синхронизацию, отклонение повторной транзакции и сохранение данных после перезапуска. Затем отправляет перевод через HTTP API и проверяет его блок, балансы и историю обеих сторон до и после ещё одного перезапуска.

[Техническое описание блокчейна](TECHNICAL-DESIGN.md)
