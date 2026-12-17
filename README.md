# marketService

REST API for a small online shop: users with email verification, JWT authentication with refresh
tokens, orders and an admin panel. Built with Go's standard `net/http` router and PostgreSQL.

## Features

- **Sign-up with email verification** — a 6-digit OTP is sent over SMTP; the account is created only
  after the code is confirmed. Resend is limited to once per 2 minutes, 3 wrong attempts reset the code.
- **JWT auth** — 15-minute access token + 30-day refresh token. Refresh tokens are random, stored in
  the database only as SHA-256 hashes, and rotated on every refresh. Logout revokes the token.
- **Passwords** — bcrypt; password change requires the old password.
- **Orders** — create, list, get, cancel; status flow `new → in_progress → done` (admin) or
  `new → canceled` (owner).
- **Admin** — list users and orders, change user roles, view login history.
- **Login history** — IP and User-Agent of each login.
- Soft delete of accounts, graceful shutdown, structured logging with zap.

## Tech stack

Go · net/http (Go 1.22+ routing) · PostgreSQL (pgx) · JWT · bcrypt · SMTP · zap · GitHub Actions

## Run locally

Requirements: Go and PostgreSQL.

```bash
cp config/config.env.example config/config.env   # then fill in the values
go run ./cmd/app
```

Tables are created automatically on start.

## API

| Method | Path | Access |
| --- | --- | --- |
| POST | `/auth/register` | public — sends OTP to email |
| POST | `/auth/verify` | public — confirms OTP, creates the user |
| POST | `/auth/login` | public |
| POST | `/auth/refresh` | public (refresh token in body) |
| POST | `/auth/logout` | user |
| GET / PUT / DELETE | `/users/me` | user |
| PUT | `/users/change-password` | user |
| GET | `/users/login-history` | user |
| POST / GET | `/orders` | user |
| GET / PUT / DELETE | `/orders/{id}` | owner (PUT: owner or admin) |
| GET | `/admin/users`, `/admin/orders`, `/admin/login-history` | admin |
| PUT | `/admin/users/{id}/role` | admin |

Protected endpoints need the header `Authorization: Bearer <access_token>`.

### Example

```bash
curl -X POST localhost:8080/auth/register \
  -d '{"name":"Ali","email":"ali@example.com","phone":"+992900000000","password":"secret123"}'

curl -X POST localhost:8080/auth/verify -d '{"email":"ali@example.com","code":"123456"}'

curl -X POST localhost:8080/auth/login -d '{"email":"ali@example.com","password":"secret123"}'
# -> {"access_token":"...","refresh_token":"...","expires_at":"..."}

curl -X POST localhost:8080/orders -H "Authorization: Bearer <access_token>" \
  -d '{"product":"Keyboard","price":250}'
```

## Project structure

```
cmd/app            entry point, wiring, graceful shutdown
router             routes
internal/handlers  HTTP handlers, auth/admin middleware, error mapping
internal/service   business logic (users, OTP, tokens, orders)
internal/repository PostgreSQL queries and table creation
internal/infrastructure/security  bcrypt, JWT, OTP, token hashing
pkg                cache, mail (SMTP), logger, errors
```

## Tests

```bash
go test ./...
```
