# Testing

TaskMaster has three kinds of automated checks. They all run on every push (see `.github/workflows/ci.yml`).

| Kind | What it proves | Needs a database? |
|---|---|---|
| **Unit tests** | Pure rules: permissions, who gets notified, shortcut and filter logic, column reordering | No |
| **Integration tests** (`backend/internal/integration`) | The real SQL behaves: numbering under concurrency, moves, soft delete, columns, comments, activity feed, notifications, search | Yes |
| **Lint, type-check, build** | The code is consistent and compiles | No |

## Running the backend tests

Without a database, the integration tests are skipped and everything else runs:

```powershell
cd backend
go test ./...
```

To run the integration tests too, create a separate test database once, then point the tests at it:

```powershell
docker exec taskmaster-db psql -U taskmaster -d postgres -c "CREATE DATABASE taskmaster_test;"

cd backend
$env:TEST_DATABASE_URL = "postgres://taskmaster:taskmaster_dev_pw@localhost:5432/taskmaster_test?sslmode=disable"
go test ./... -count=1
```

**The integration tests erase everything in their database.** For that reason they refuse to run unless the
database name ends in `_test`. The schema is rebuilt from `backend/migrations` before the tests, so they always
test the tables the app really uses.

The CI pipeline also passes `-race` (Go's data-race detector). It needs a C compiler, which is awkward on
Windows, so it is only run in CI.

## Running the frontend checks

```powershell
cd frontend
npm ci
npm run lint
npm run build
```

## What CI runs

1. **Backend:** `gofmt` (formatting), `go mod tidy -diff`, `go vet`, build, and `go test -race` against a real
   PostgreSQL 16 started by the workflow.
2. **Frontend:** `npm ci`, lint, then the type-check and production build.
3. **Security (separate workflow, also weekly):** `govulncheck` for Go and `npm audit` for the packages that ship
   to browsers.

## Before you push

```powershell
cd backend
gofmt -l .          # should print nothing; fix with: gofmt -w .
go mod tidy         # then check git diff for go.mod and go.sum
go vet ./...
go test ./...
cd ../frontend
npm run lint
npm run build
```