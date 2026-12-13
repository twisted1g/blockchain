# Учебный блокчейн

Четыре валидатора [CometBFT](https://github.com/cometbft/cometbft) подтверждают переводы в локальной сети. Приложение на Go хранит состояние счетов в SQLite. Кошельки и переводы доступны через `bcctl`.

## Запуск

Из корня репозитория выполните команды с Docker и Docker Compose.

```sh
docker compose up --build --wait
docker compose run --rm cli status
```

При первом запуске создаются общий `genesis.json`, ключи каждого узла и тестовый кошелёк с балансом 100 единиц. Ключ кошелька хранится в томе `wallet` по пути `/wallet/sender.key`.

CLI подключается к `node0` по внутренней сети Compose. На хосте RPC слушает `127.0.0.1` на портах `26657`, `26667`, `26677` и `26687` для узлов с `node0` по `node3`. Порты можно задать через `BC_RPC_PORT_0`–`BC_RPC_PORT_3`.

Если кошелёк уже есть, перед первым запуском задайте `BC_GENESIS_ADDRESS` с его публичным адресом. Начальный баланс будет зачислен на этот адрес.

## Первый перевод

Команды ниже используют автоматически созданный кошелёк. Для повторного запуска примера получите адрес существующего получателя командой `address --key /wallet/recipient.key` вместо `keygen`.

```sh
sender=$(docker compose run --rm -T cli address --key /wallet/sender.key)
recipient=$(docker compose run --rm -T cli keygen --out /wallet/recipient.key)
docker compose run --rm cli transfer --key /wallet/sender.key --to "$recipient" --amount 10
docker compose run --rm cli balance "$sender"
docker compose run --rm cli --rpc http://node1:26657 balance "$recipient"
```

После первого перевода у отправителя 90 единиц и `nonce=1`, у получателя 10 единиц. Команда `transfer` выводит хеш. Подставьте его вместо `HASH` для просмотра результата и высоты блока.

```sh
docker compose run --rm cli tx HASH
```

Если `transfer` вывел `status=unknown`, результат подтверждения ещё неизвестен. Проверьте хеш через `tx` перед повторной отправкой.

## Остановка и сброс

`docker compose down` останавливает сеть и сохраняет тома. `docker compose up --wait` продолжает работу с теми же данными. Для запуска с чистого состояния используйте `docker compose down --volumes`. Эта команда удаляет цепочку и ключи проекта Compose.

## Проверки

```sh
docker compose run --build --rm -T test
bash scripts/smoke-testnet.sh
```

Команда `test` запускает Go-тесты. Сетевой сценарий создаёт отдельный проект Compose с временными портами и томами. Он проверяет переводы, совпадение хешей, остановку блоков при потере кворума, синхронизацию, отклонение повторной транзакции и сохранение данных после перезапуска.

[Функции](FEATURES.md) · [Устройство сети и протокол](PLAN.md) · [Задачи](TASKS.md)
