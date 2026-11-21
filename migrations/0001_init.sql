-- Secure Statement Delivery initial schema.

CREATE EXTENSION IF NOT EXISTS "pgcrypto";

CREATE TABLE IF NOT EXISTS users (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email              TEXT NOT NULL CHECK (char_length(email) BETWEEN 3 AND 254),
    password_hash      TEXT NOT NULL,
    full_name          TEXT NOT NULL CHECK (char_length(full_name) BETWEEN 1 AND 200),
    email_verified     BOOLEAN NOT NULL DEFAULT FALSE,
    failed_login_count INTEGER NOT NULL DEFAULT 0 CHECK (failed_login_count >= 0),
    locked_until       TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    modified_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Case-insensitive uniqueness: Foo@x.com and foo@x.com are the same account.
CREATE UNIQUE INDEX IF NOT EXISTS idx_users_email_lower ON users(lower(email));

CREATE TABLE IF NOT EXISTS accounts (
    id                    UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id               UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    account_number        TEXT NOT NULL UNIQUE CHECK (account_number ~ '^[0-9]{6,20}$'),
    account_type       TEXT NOT NULL CHECK (account_type IN ('current', 'savings', 'credit')),
    currency              CHAR(3) NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    status                TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'dormant', 'closed')),
    opened_at             DATE NOT NULL,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- Target for composite foreign keys, so a child row's user_id must match the account owner.
    UNIQUE (id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_accounts_user ON accounts(user_id);

-- Mock transaction ledger, populated by the seed script.
CREATE TABLE IF NOT EXISTS transactions (
    id            BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    account_id    UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    posted_at     TIMESTAMPTZ NOT NULL,
    description   TEXT NOT NULL,
    reference     TEXT,
    amount        NUMERIC(18,2) NOT NULL CHECK (amount <> 0), -- negative = debit, positive = credit
    balance_after NUMERIC(18,2) NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Statement generation reads one account's period in keyset-paginated batches:
--   WHERE account_id = $1 AND (posted_at, id) > ($2, $3) AND posted_at < $4 ORDER BY posted_at, id LIMIT 1000
CREATE INDEX IF NOT EXISTS idx_transactions_account_posted ON transactions(account_id, posted_at, id);

CREATE TABLE IF NOT EXISTS refresh_tokens (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash BYTEA NOT NULL UNIQUE, -- SHA-256 of the opaque token; the raw token is never stored
    family_id  UUID NOT NULL,         -- all rotations of one login share a family; reuse revokes the family
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (expires_at > created_at)
);

CREATE INDEX IF NOT EXISTS idx_refresh_tokens_family ON refresh_tokens(family_id);
CREATE INDEX IF NOT EXISTS idx_refresh_tokens_user_active ON refresh_tokens(user_id) WHERE revoked_at IS NULL;

CREATE TABLE IF NOT EXISTS statements (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id      UUID NOT NULL,
    user_id         UUID NOT NULL,
    start_date      DATE NOT NULL,
    end_date        DATE NOT NULL, -- inclusive; the range may be at most 3 years (enforced by the API)
    status          TEXT NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending', 'processing', 'ready', 'failed', 'expired')),
    s3_key          TEXT,
    file_size       BIGINT CHECK (file_size >= 0),
    idempotency_key TEXT CHECK (char_length(idempotency_key) BETWEEN 1 AND 255),
    error_message   TEXT,
    attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0), -- retry count for the in-process worker
    -- Highest transaction ID the PDF could include. A newer transaction in the period (or before it,
    -- which changes the opening balance) means the PDF is stale and must not be reused.
    source_max_transaction_id BIGINT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at      TIMESTAMPTZ, -- set when a worker claims it; used to recover stuck 'processing' rows
    completed_at    TIMESTAMPTZ,
    expires_at      TIMESTAMPTZ,
    deleted_at      TIMESTAMPTZ,
    -- The statement's owner must be the account's owner, enforced by the database.
    FOREIGN KEY (account_id, user_id) REFERENCES accounts(id, user_id) ON DELETE RESTRICT,
    CHECK (end_date >= start_date),
    -- A live ready statement has a file. Once deleted, s3_key is cleared after the S3 object is removed.
    CHECK (status <> 'ready' OR deleted_at IS NOT NULL OR (s3_key IS NOT NULL AND file_size IS NOT NULL))
);

-- Main list: a customer's statements, newest first, cursor on (created_at, id).
CREATE INDEX IF NOT EXISTS idx_statements_user_created ON statements(user_id, created_at DESC, id DESC)
    WHERE deleted_at IS NULL;

-- Per-account list.
CREATE INDEX IF NOT EXISTS idx_statements_account_created ON statements(account_id, created_at DESC, id DESC)
    WHERE deleted_at IS NULL;

-- Cache lookup and de-duplication: at most one live (in-flight or ready) statement per account
-- and date range. A concurrent identical
-- request hits this index and the API returns the existing row instead of queuing a second job.
CREATE UNIQUE INDEX IF NOT EXISTS idx_statements_account_range_live ON statements(account_id, start_date, end_date)
    WHERE deleted_at IS NULL AND status IN ('pending', 'processing', 'ready');

-- Idempotency-Key is scoped to the customer.
CREATE UNIQUE INDEX IF NOT EXISTS idx_statements_user_idempotency ON statements(user_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL;

-- Worker recovery: re-queue pending rows and reclaim stale processing rows.
CREATE INDEX IF NOT EXISTS idx_statements_unfinished ON statements(status, created_at)
    WHERE status IN ('pending', 'processing');

-- Expiry sweep for ready statements past their retention.
CREATE INDEX IF NOT EXISTS idx_statements_ready_expiry ON statements(expires_at)
    WHERE status = 'ready' AND deleted_at IS NULL;

-- Retry S3 deletion for soft-deleted statements whose object is still present.
CREATE INDEX IF NOT EXISTS idx_statements_pending_object_delete ON statements(deleted_at)
    WHERE deleted_at IS NOT NULL AND s3_key IS NOT NULL;

-- Append-only record of every presigned download link issued; powers GET /statements/{id}/downloads.
CREATE TABLE IF NOT EXISTS download_audit (
    id              BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    statement_id    UUID NOT NULL REFERENCES statements(id) ON DELETE RESTRICT,
    account_id      UUID NOT NULL,
    user_id         UUID NOT NULL,
    issued_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    link_expires_at TIMESTAMPTZ NOT NULL,
    requester_ip    INET,
    user_agent      TEXT CHECK (char_length(user_agent) <= 512),
    FOREIGN KEY (account_id, user_id) REFERENCES accounts(id, user_id) ON DELETE RESTRICT,
    CHECK (link_expires_at > issued_at)
);

CREATE INDEX IF NOT EXISTS idx_download_audit_statement ON download_audit(statement_id, issued_at DESC);
CREATE INDEX IF NOT EXISTS idx_download_audit_user ON download_audit(user_id, issued_at DESC);

-- Security-relevant events; powers GET /users/me/activity.
CREATE TABLE IF NOT EXISTS security_events (
    id         BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    event_type TEXT NOT NULL CHECK (event_type IN (
                   'login_succeeded', 'login_failed', 'account_locked', 'logout',
                   'password_changed', 'refresh_token_reuse', 'download_link_issued',
                   'statement_deleted')),
    ip_address INET,
    user_agent TEXT CHECK (char_length(user_agent) <= 512),
    metadata   JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_security_events_user ON security_events(user_id, created_at DESC);
