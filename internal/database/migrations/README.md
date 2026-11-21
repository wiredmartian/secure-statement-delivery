# Migrations

Plain SQL files named `NNNN_description.sql`, applied in filename order by `database.Migrate`
(`internal/database/migrate.go`). They are embedded into the binary, and the API applies any pending
ones on startup, before it starts serving.

Each applied file is recorded by name in the `schema_migrations` table and never runs again.

## Adding a migration

1. Create the next file, e.g. `0002_add_statement_notes.sql`. Keep the four-digit prefix so the
   files sort correctly.
2. Restart the API (or deploy). The new file is applied once.

## Rules

- **Never edit or rename a file that has been applied anywhere shared.** Applied files are tracked by
  name only, so an edited file will not run again. Add a new migration instead.
- Each file runs in a single transaction together with its `schema_migrations` row: it either
  applies completely or not at all. So it must not contain statements that cannot run inside a
  transaction, such as `CREATE INDEX CONCURRENTLY` or `VACUUM`.
- There are no down migrations. To undo a change, write a new forward migration.
- Concurrent startups (several Fargate tasks) are safe: a Postgres advisory lock makes them migrate
  one at a time, and the later ones find nothing left to do.

## Resetting a local database

```sh
psql "$DATABASE_URL" -c 'DROP SCHEMA public CASCADE; CREATE SCHEMA public;'
```
Then start the API. This deletes all data, so only use it locally.

## Conventions

- UUID primary keys (`gen_random_uuid()`), except high-volume append-only tables, which use `BIGINT` identity.
- Status/type columns are `TEXT` with `CHECK` constraints rather than enum types.
- All timestamps are `TIMESTAMPTZ`.
