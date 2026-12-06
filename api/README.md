# gRPC API

Контракт: `c:/goprojects/yp-shorter/api/shortener.proto`, пакет Go
`github.com/korzhev/yp-shorter/api` (имя пакета `shortenerpb`).
Сгенерированные клиент и сервер включены в репозиторий.

## Запуск и конфигурация

```sh
cd c:/goprojects/yp-shorter
go run ./cmd/shortener -a :8080 -grpc-address :9090 -ts development-secret
```

gRPC по умолчанию отключён. Чтобы запустить его рядом с HTTP и использовать
общее хранилище, задайте отдельный адрес через `-grpc-address`,
`GRPC_SERVER_ADDRESS` или `grpc_server_address` в JSON. Приоритет настроек
уменьшается от переменных окружения к флагам, JSON и значениям по умолчанию.

Остальные настройки общие: `BASE_URL`, параметры генерации ID, хранилище,
JWT (`TOKEN_SECRET`, `TOKEN_EXP_MINUTES`), уровень логирования, аудит.
`-s` / `ENABLE_HTTPS` включает TLS также для gRPC с теми же
`TLS_CERT_FILE` и `TLS_KEY_FILE`. Профайлер работает на отдельном HTTP-сервере.
`TRUSTED_SUBNET` и `TRUSTED_PROXY_SUBNET` относятся к HTTP-маршруту внутренней статистики.
При остановке gRPC даёт активным RPC до 5 секунд на завершение и затем
принудительно закрывает оставшиеся соединения. HTTP дожидается активных запросов.

## Авторизация

Передавайте metadata `authorization: Bearer <JWT>` (также принимается JWT
без префикса). Подходит JWT из HTTP-cookie `Auth`.
Если metadata отсутствует, сервер создаёт нового пользователя и возвращает
`authorization: Bearer <JWT>` в response headers. Сохраните его для следующих
запросов, иначе каждый запрос создаст отдельного пользователя.
Пустой, повреждённый, просроченный токен или несколько значений приводят к
`Unauthenticated`.

## Методы

| RPC | HTTP-аналог | Результат |
| --- | --- | --- |
| `shortener.ShortenerService/ShortenURL` | `POST /api/shorten` | `result`: полная короткая HTTP-ссылка |
| `shortener.ShortenerService/ExpandURL` | `GET /<id>` | `result`: исходный URL, без редиректа |
| `shortener.ShortenerService/ListUserURLs` | `GET /api/user/url` (также `/api/user/urls`) | `url`: список ссылок текущего пользователя |

Повторное сокращение возвращает существующую ссылку с кодом `OK`;
HTTP сохраняет свой код `409`. Пустой список возвращается с `OK` (HTTP: `204`).
Пустые URL/ID: `InvalidArgument`; отсутствующий ID: `NotFound`;
удалённая ссылка, возвращённая хранилищем: `FailedPrecondition`;
остальные ошибки хранилища: `Internal` без внутренних подробностей.
Как и ранее, memory/file-хранилище считает удалённые ссылки недоступными
(`NotFound`), PostgreSQL возвращает признак удаления (`FailedPrecondition`).

Пример с установленным `grpcurl` (reflection не требуется):

```sh
grpcurl -plaintext -import-path c:/goprojects/yp-shorter/api -proto shortener.proto -H "authorization: Bearer $TOKEN" -d '{"url":"https://example.com"}' localhost:9090 shortener.ShortenerService/ShortenURL
grpcurl -plaintext -import-path c:/goprojects/yp-shorter/api -proto shortener.proto -H "authorization: Bearer $TOKEN" -d '{"id":"abc123"}' localhost:9090 shortener.ShortenerService/ExpandURL
grpcurl -plaintext -import-path c:/goprojects/yp-shorter/api -proto shortener.proto -H "authorization: Bearer $TOKEN" -d '{}' localhost:9090 shortener.ShortenerService/ListUserURLs
```

## Повторная генерация

Нужен `protoc` с установленными стандартными `.proto` (включая
`google/protobuf/empty.proto`), а Go-плагины должны быть в `PATH`:

```sh
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.1
cd c:/goprojects/yp-shorter
protoc -I . --go_out=. --go_opt=paths=source_relative --go-grpc_out=. --go-grpc_opt=paths=source_relative api/shortener.proto
```

Если стандартные `.proto` установлены отдельно, добавьте соответствующий `-I`.
