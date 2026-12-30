# Personal Finance Management System — Backend

Ultra-low-RAM Go (Chi) + PostgreSQL backend implementing **Phase 1** of the Personal Finance Management System:

- Email/Password authentication with **Argon2id** hashing (low-memory OWASP profile).
- Short-lived **JWT Access Tokens** (default 2 days / 2880 min) + rotating **HttpOnly Refresh Tokens** (with JSON body fallback for cross-origin browsers) and reuse detection.
- Single-use **Password Reset** flow (`ConsoleMailer` by default, optional SMTP).
- Strict per-user data isolation.
- Batch delta synchronization endpoint (`POST /api/v1/sync`) using record-level **Last-Write-Wins (LWW)** and server-assigned `server_updated_at` cursors to prevent clock-skew bugs.
- Embedded SQL migrations executed automatically on startup.

## Local Development

1. Start PostgreSQL 16:
   ```bash
   docker compose up -d postgres
   ```
2. Copy `.env.example` to `.env` (or export variables) and run the server:
   ```bash
   go run ./cmd/server
   ```
3. Run tests (requires PostgreSQL running):
   ```bash
   go test -v ./...
   ```

## API Endpoints

| Method | Path | Auth | Description |
| :--- | :--- | :--- | :--- |
| `GET` | `/health` | No | Service & PostgreSQL healthcheck |
| `POST` | `/api/v1/auth/register` | No | Register user, issue Access JWT + Refresh token (cookie + body) |
| `POST` | `/api/v1/auth/login` | No | Authenticate user, issue Access JWT + Refresh token (cookie + body) |
| `POST` | `/api/v1/auth/refresh` | Cookie / Body | Rotate Refresh Token & issue new Access JWT |
| `POST` | `/api/v1/auth/logout` | Cookie / Body | Revoke Refresh Token & clear cookie |
| `POST` | `/api/v1/auth/password-reset/request` | No | Request single-use reset token (15 min) |
| `POST` | `/api/v1/auth/password-reset/confirm` | No | Reset password & revoke active sessions |
| `GET` | `/api/v1/auth/me` | Bearer | Get authenticated user profile |
| `PATCH` | `/api/v1/auth/me` | Bearer | Update authenticated user base currency |
| `POST` | `/api/v1/sync` | Bearer | Batch delta `push` (LWW) + `pull` since `last_synced_at` |

## Deploying on Railway

1. Create a new Railway project and add a **PostgreSQL** plugin service.
2. Add a new service from this GitHub repository (`adhes14/personal-finance-backend`). Railway automatically detects `Dockerfile` and `railway.toml`.
3. Configure environment variables on the backend service:

```env
DATABASE_URL=${{Postgres.DATABASE_URL}}
JWT_SECRET=<generate-with-openssl-rand-base64-48>
CORS_ALLOWED_ORIGINS=https://<your-site>.netlify.app
COOKIE_SECURE=true
COOKIE_SAMESITE=none
APP_PUBLIC_URL=https://<your-site>.netlify.app
```

> **Note:** `COOKIE_SAMESITE=none` and `COOKIE_SECURE=true` are required when the frontend is hosted on Netlify (`https://<your-site>.netlify.app`) and calls the Railway API cross-origin. Do not include a trailing slash in `CORS_ALLOWED_ORIGINS`.

Migrations run automatically on container startup and `/health` is used for Railway healthchecks.
