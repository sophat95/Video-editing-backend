# Video-editing-backend

Go + Gin API and worker for Creative Agency OS. Layout: `golang-standards/project-layout`.

| Path | Purpose |
|---|---|
| `cmd/api` | HTTP API (`/api/v1/*`, Swagger at `/api/docs`) |
| `cmd/worker` | Background jobs (wave 1: heartbeat only) |
| `cmd/admin` | CLI: `migrate`, `create-owner`, `reset-2fa`, dev-only `seed-dev`, `totp-code`, `reset-password`, `seed-projects` |
| `internal/auth` | CEO login: Argon2id, mandatory TOTP, JWT 15 min, rotating refresh token with reuse detection |
| `internal/health`, `internal/storage` | Health checks, S3 client (MinIO) |
| `internal/platform` | config, db (pgx + goose), redis, logger (slog JSON), middleware, error format |
| `internal/server` | Router wiring + integration tests (`-tags integration`) |
| `migrations/` | goose SQL migrations, embedded and applied at API start |
| `api/openapi.yaml` | Contract; source for `@cao/types` in the frontend |

Run it through `Video-editing-infra` (`docker compose up -d --build`). Tests:

```bash
go test ./...                                                             # unit
docker compose --profile test run --rm backend-test                       # from Video-editing-infra: unit + integration
```

Environment variables: architecture §14 and `Video-editing-infra/.env.example`.
