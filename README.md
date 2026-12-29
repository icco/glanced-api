# glanced-api

Sync API for [Glanced](https://github.com/icco/glanced), a digital take on Analog task cards. It stores Today, Next, and Someday cards in Postgres and syncs them with the Android app using last-write-wins push and cursor pull.

## Run

```bash
docker run -p 8080:8080 -e DATABASE_URL=postgres://... ghcr.io/icco/glanced-api:main
```

Create an account at `/signup`, or from the command line (the password is read from stdin):

```bash
printf '%s\n' 'correct horse battery staple' | docker run -i -e DATABASE_URL=postgres://... ghcr.io/icco/glanced-api:main /app/bin/glanced-api user create --email ada@example.com
```

## Configuration

| Variable | Default | Purpose |
| --- | --- | --- |
| `DATABASE_URL` | none | Postgres connection string |
| `PORT` | `8080` | HTTP listen port |
| `BASE_URL` | none | Public HTTPS address, such as `https://glanced.example.com`. Turns on the MCP endpoint |

## API

- Web pages: `/signup`, `/login`, and `/account` (change password, sign out devices, delete account)
- `POST /v1/auth/login` `{email, password}` returns `{token}`
- `POST /v1/auth/logout`
- `GET /v1/account` returns `{email, sessions}`, each session `{id, user_agent, created_at, current}`
- `POST /v1/account/password` `{current, new}`
- `DELETE /v1/account/sessions/{id}` signs out one session
- `POST /v1/account/delete` `{password}` deletes the account and its cards
- `POST /v1/sync/push` `{device_id, cards, lines}` returns `{accepted}`
- `GET /v1/sync/pull?cursor=N&limit=M` returns `{cards, lines, cursor, more}`
- `GET /v1/board?date=YYYY-MM-DD` returns `{today, next, someday, carry_over}`
- `GET /v1/archive?before=YYYY-MM-DD&limit=N` returns `{cards, more}`
- `GET /v1/cards/{id}` returns `{card, lines}`
- `POST /v1/cards/{id}/lines` `{text, position?}` returns the new line
- `PUT /v1/cards/{id}/signal` `{card_signal}` returns the card
- `PATCH /v1/lines/{id}` `{text?, signal?}` returns the line
- `POST /v1/lines/{id}/move` `{card_id}` returns the line
- `DELETE /v1/lines/{id}`
- `POST /v1/carry-over` `{from_card_id, to_date, line_ids}` returns `{lines}`

Authenticated routes take `Authorization: Bearer <token>`. The card and account routes serve [glanced-web](https://github.com/icco/glanced-web). Card routes return `{error}` with 400, 404, or 409; account routes return 403 for a wrong password.

## MCP

With `BASE_URL` set, `BASE_URL/mcp` is a remote [MCP](https://modelcontextprotocol.io) server for reading and changing cards. Add that URL as a custom connector in Claude or Gemini, or as a remote server in a local client such as OpenCode, then sign in with your Glanced account and approve it. Connected apps are listed with your devices on the account page, where signing one out disconnects it.

A proxy in front must send `/mcp`, `/oauth/*`, and `/.well-known/oauth-*` to this server.

## Develop

```bash
task test
```

Tests start an embedded Postgres, so no database or Docker is needed.
