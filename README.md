# Enduro Live Server

Небольшой WebSocket-сервер для групповых поездок Enduro Navigator. Он не
хранит маршруты и историю: телефоны остаются единственным постоянным
хранилищем, а сервер только пересылает текущие координаты участников.

## Возможности

- временные группы с кодом `ENDURO-XXXX`;
- приглашения и участники защищены подписью HMAC-SHA256;
- автоматическое восстановление комнаты после перезапуска сервера;
- передача позиции, входа/выхода участника и SOS;
- WebSocket keep-alive, ограничения размера сообщений и проверка координат;
- `/health` для Render;
- без PostgreSQL, SQLite и постоянного диска.

## Локальный запуск

Нужен Go 1.24 или новее.

```powershell
$env:ROOM_SIGNING_SECRET = "замените-на-случайную-строку-минимум-32-символа"
go run ./cmd/server
```

Проверка:

```text
GET http://localhost:8080/health
```

## HTTP API

### Создать группу

`POST /api/v1/groups`

```json
{
  "owner_name": "Валера",
  "ttl_hours": 24
}
```

Сервер вернёт код комнаты, срок действия, токен приглашения и учётные данные
владельца. Срок жизни ограничен 1–48 часами.

### Войти в группу

`POST /api/v1/groups/join`

```json
{
  "invite_token": "<токен из ответа создания>",
  "name": "Андрей"
}
```

## WebSocket

Подключение:

```text
GET wss://<server>/api/v1/live
Authorization: Bearer <member.token>
```

Клиент отправляет:

```json
{
  "type": "location_update",
  "lat": 55.7512,
  "lon": 37.6184,
  "speed": 6.5,
  "heading": 132,
  "accuracy": 7,
  "timestamp": 1785160800
}
```

Также поддерживаются:

- `{"type":"ping","timestamp":1785160800}`;
- `{"type":"sos","lat":55.75,"lon":37.61,"message":"Нужна помощь","timestamp":1785160800}`.

Сервер отправляет события `welcome`, `member_joined`, `member_left`,
`location_update`, `sos`, `pong`, `error` и `server_shutdown`.

## Развёртывание на Render

В репозитории есть `render.yaml`. При создании Blueprint/Web Service Render
сам создаст постоянный секрет `ROOM_SIGNING_SECRET`, соберёт сервер и будет
проверять `/health`.

Сервер обязан слушать `0.0.0.0:$PORT`; это уже настроено. Для переноса на VPS
можно использовать тот же исходный код или `Dockerfile`.
