# Migrations

Plain SQL files applied in filename order (`0001_init.sql`, `0002_...sql`).
Statements use `IF NOT EXISTS`, so re-running a file is safe.

Conventions:
- UUID primary keys (`gen_random_uuid()`), except high-volume append-only
  tables, which use `BIGINT` identity.
- Status/type columns are `TEXT` with `CHECK` constraints rather than enum types.
- All timestamps are `TIMESTAMPTZ`.
