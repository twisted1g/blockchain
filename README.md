# BananaChain

Локальный тестнет учебного блокчейна с четырьмя PoS-валидаторами, HTTP API и веб-кошельком.

## Запуск

Установите Docker с Docker Compose v2.20 или новее. Из корня репозитория выполните:

```sh
docker compose up --build --wait
docker compose run --rm cli status
```

- Веб-кошелёк и обозреватель доступны по адресу `http://localhost:3000`.
- Статус сети через HTTP API доступен по адресу `http://127.0.0.1:8080/api/v1/status`.

Для остановки с сохранением данных выполните `docker compose down`.
