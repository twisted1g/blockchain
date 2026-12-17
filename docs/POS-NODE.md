# Запуск собственного PoS-тестнета

`bcposnode` запускает собственный BFT/PoS-движок, libp2p и операторский HTTP RPC.
`bcposctl` создаёт кошельки и подписывает переводы и операции стейкинга локально.
Штатный `compose.yaml` запускает PoS с HTTP API и веб-кошельком; `compose.pos.yaml`
оставляет только узлы и операторские инструменты. Нужен Go 1.27.5,
команды выполняются из корня репозитория.

## Четыре валидатора

Создайте новый каталог тестнета:

```powershell
go run ./cmd/bcposnode init-testnet --out pos-testnet
```

Команда создаёт общий `genesis.json` и четыре каталога `node0`–`node3`.
В каждом находятся копия genesis, `config.json`, отдельные ключи кошелька,
голосования и сетевого подключения. Каталог должен быть новым: существующие
файлы и ключи не перезаписываются. Chain ID по умолчанию генерируется случайно.
Каждый валидатор получает 1000 заблокированного стейка и 10000 ликвидных единиц;
резерв наград равен 2. Его можно задать через `--reserve`.

Запустите команды в четырёх терминалах:

```powershell
go run ./cmd/bcposnode start --home pos-testnet/node0
go run ./cmd/bcposnode start --home pos-testnet/node1
go run ./cmd/bcposnode start --home pos-testnet/node2
go run ./cmd/bcposnode start --home pos-testnet/node3
```

По умолчанию P2P использует TCP-порты 27656–27659, операторский RPC слушает
`127.0.0.1:8081`–`127.0.0.1:8084`. Начальные порты задаются при генерации через
`--p2p-port` и `--rpc-port`. `start --listen` и `--rpc-listen` позволяют
переопределить адреса конкретного узла. Время раундов и задержка создания блока
настраиваются в `config.json`. Узлы создают и пустые блоки.

```powershell
go run ./cmd/bcposctl status
go run ./cmd/bcposctl validators
go run ./cmd/bcposctl --rpc http://127.0.0.1:8082 status
```

В `status` доступны высота, AppHash, текущий раунд/шаг, Peer ID и адреса узла.
В `validators` поле `active_stake` относится к подтверждённому состоянию,
а `voting_power` — к голосованию на указанной `effective_height`.

## Перевод и доказательство включения

В PowerShell:

```powershell
$recipient = go run ./cmd/bcposctl keygen --out recipient.key
go run ./cmd/bcposctl transfer --key pos-testnet/node0/wallet.key --to $recipient --amount 10
go run ./cmd/bcposctl balance $recipient
go run ./cmd/bcposctl history $recipient
```

Повторно получить адрес существующего кошелька можно через
`address --key recipient.key`. Ключи формата v2 совместимы с `bcctl`.
Команда `transfer` ждёт подтверждения и печатает хеш и высоту. Если результат
`unknown`, запросите `tx HASH` перед повторной отправкой.

```powershell
go run ./cmd/bcposctl tx HASH
go run ./cmd/bcposctl block HEIGHT
go run ./cmd/bcposctl proof HEIGHT INDEX
```

`INDEX` начинается с нуля и присутствует в ответе `tx`. Команда `proof` проверяет
включение исходных байтов в корень заголовка, полученного от RPC-узла. Результат
исполнения транзакции проверяется отдельно; доказательство возможно и для
неуспешной транзакции. Проверка не заменяет доверие к заголовку RPC-узла.

## Стейкинг

Дополнительный взнос существующего валидатора:

```powershell
go run ./cmd/bcposctl bond --key pos-testnet/node0/wallet.key --validator-key pos-testnet/node0/validator.key --amount 100
go run ./cmd/bcposctl validators
```

Взнос сразу списывается с ликвидного баланса. Новый вес активируется в начале
высоты `h+2`, где `h` — высота включения операции. До активации следующая операция
этого ключа отклоняется. Переводы и стейкинг используют один nonce кошелька.

```powershell
go run ./cmd/bcposctl unbond --key pos-testnet/node0/wallet.key --validator-key pos-testnet/node0/validator.key --amount 100
```

Частичный вывод оставляет не меньше 100 единиц; для полного выхода указывается
весь активный стейк. Через два блока вес уменьшается и средства автоматически
возвращаются кошельку. Для `unbond` достаточно ключа кошелька: вместо файла
валидатора можно передать его открытый ключ через `--validator-public HEX`.

## Подключение нового узла

Возьмите один адрес из `status.addresses` стартового узла, включая `/p2p/PeerID`:

```powershell
go run ./cmd/bcposnode init --home pos-extra --genesis pos-testnet/genesis.json --bootstrap /ip4/127.0.0.1/tcp/27656/p2p/PEER_ID
go run ./cmd/bcposnode start --home pos-extra
```

Новый узел использует P2P-порт 27756 и RPC `127.0.0.1:8091`. Он проверяет историю
от доверенного genesis и начинает без права голоса. Получите адрес
`address --key pos-extra/wallet.key`, переведите ему средства и выполните:

```powershell
go run ./cmd/bcposctl --rpc http://127.0.0.1:8091 bond --key pos-extra/wallet.key --validator-key pos-extra/validator.key --amount 100
```

После активации ключ участвует в голосовании и выборе автора. Достаточно одного
доступного стартового узла: проверенные подписанные сообщения ретранслируются.

## Хранение и перезапуск

Узел сохраняет `chain.sqlite` и журнал `consensus.sqlite` в своём каталоге.
Остановка через Ctrl+C и последующий `start --home` продолжают ту же цепочку;
сохраняются Peer ID, голосование и блокировки. После разрыва связи узел повторно
подключается к стартовым адресам и догоняет подтверждённую историю. Новый тестнет
создаётся в новом каталоге с новыми ключами и genesis.

Список соседей и адреса Identify хранятся в памяти. TLS 1.3 проверяет сетевые
ключи, затем протокол сверяет версию и network_id. Подписи голосования проверяются
по составу соответствующей высоты. Файлы ключей создаются с режимом 0600.

## Операторский RPC

Операторский RPC отделён от [HTTP API кошелька](API.md). `bcapi --backend pos`
подключает веб-кошелёк и обозреватель к PoS; это штатный режим Compose.
Операторский RPC предоставляет:

| Метод | Путь |
| --- | --- |
| GET | `/healthz`, `/status`, `/validators` |
| GET | `/diagnostics` |
| GET | `/accounts/{address}`, `/accounts/{address}/transactions` |
| GET | `/accounts/{address}/transfers?direction=sender&snapshot=HEIGHT&offset=0&limit=20` |
| POST | `/transactions`, тело `{"bytes":"BASE64_SIGNED_BYTES"}` |
| GET | `/transactions/{hash}`, `/blocks/{height}` |
| GET | `/blocks/{height}/proof/{index}` |

Суммы, nonce и высоты передаются строками. История поддерживает `limit`,
`snapshot`, `before_height` и `before_index`. Приём транзакции возвращает
`pending`, результат блока — `confirmed` или `failed`, отказ при приёме —
`rejected`. Приватные ключи RPC не получает. Запросы с браузерным Origin запрещены.

`GET /diagnostics` возвращает снимок одного узла. В нём есть идентификатор
сети, Peer ID, активные пиры, подтверждённая вершина, высота голосования, раунд,
шаг консенсуса и вес голосов за текущее предложение. `bcapi` опрашивает этот
маршрут на каждом настроенном узле и строит общую карту.
[Контракт карты сети](API.md#карта-сети-pos)

## Проверки

```powershell
go test ./...
go vet ./...
go test ./internal/posnode -run TestFourNodesGossipJoinStakeAndRestart -count=1
go test ./internal/posnode -run '^$' -fuzz FuzzReadPacket -fuzztime=5s -parallel=2
```

Сетевой тест запускает настоящие libp2p-узлы на случайных loopback-портах в
временных каталогах. Проверяются переводы, присоединение пятого узла через
одного соседа, необходимый для кворума новый стейк, полный выход и перезапуск.
CLI-тест проверяет создание кошелька, перевод, доказательство, bond и unbond.

## Отдельный Docker-тестнет

```powershell
docker compose -f compose.pos.yaml up --build --wait
docker compose -f compose.pos.yaml --profile tools run --rm cli status
docker compose -f compose.pos.yaml --profile tools run --rm cli address --key /owner/home/wallet.key
```

Четыре узла используют собственный BFT; RPC доступны на `127.0.0.1:8081`–`8084`.
Порты меняются через `BC_POS_RPC_PORT_0`–`BC_POS_RPC_PORT_3`.
Проект `blockchain-pos` имеет отдельные тома и сеть. Каждый контейнер узла
получает только свой home; шаблоны genesis и ключей хранит том bootstrap.
Повторная инициализация проверяет неизменность ключей и конфигурации, а при
потере тома узла требует восстановить его. `down` сохраняет данные;
`down --volumes` удаляет всю историю и ключи этого тестнета.

Автоматическая приёмка запускается из PowerShell:

```powershell
./scripts/smoke-pos.ps1
```

Сценарий создаёт случайный отдельный Compose-проект со свободными портами,
а затем удаляет его контейнеры, тома и локальный образ. Проверяет:

- переводы, исчерпание резерва наград и совпадение балансов/nonce с ABCI-приложением CometBFT на тех же переводах и авторах;
- равные веса: работу трёх из четырёх, остановку двух и восстановление;
- неравные веса: bond, остановку при потере тяжёлого валидатора и возврат кворума;
- полный выход, догоняющую синхронизацию и повторный bond;
- идемпотентную отправку тех же байтов и отклонение новой подписи со старым nonce;
- совпадение блоков и AppHash на одной высоте, корректное доказательство и отказ для изменённой транзакции;
- остановку двух узлов и аварийное завершение остальных после незавершённых голосов; восстановление журналов, Peer ID, состояния и истории всей сети.

Сервис `check` монтирует операторские ключи только для приёмки. Он не нужен
для работы сети. `/status` содержит резерв и постоянную общую эмиссию в полях
`reserve` и `supply` (десятичные строки).
