-- Customers can no longer delete statements, and the statement list endpoints
-- are gone. PDFs are removed from S3 by the bucket's lifecycle rule.

-- Statements deleted before this migration become expired, dated no later
-- than their deletion.
UPDATE statements
SET status = 'expired', expires_at = LEAST(expires_at, deleted_at)
WHERE deleted_at IS NOT NULL;

-- Dropping the column also drops every index and CHECK that mentions it:
-- idx_statements_user_created, idx_statements_account_created,
-- idx_statements_account_range_live, idx_statements_ready_expiry,
-- idx_statements_pending_object_delete and the "ready has a file" check.
ALTER TABLE statements DROP COLUMN deleted_at;

-- At most one live (in-flight or ready) statement per account and date range.
CREATE UNIQUE INDEX idx_statements_account_range_live ON statements(account_id, start_date, end_date)
    WHERE status IN ('pending', 'processing', 'ready');

-- Per-customer hourly request limit.
CREATE INDEX idx_statements_user_created ON statements(user_id, created_at);

-- Expiry sweep for ready statements past their retention.
CREATE INDEX idx_statements_ready_expiry ON statements(expires_at)
    WHERE status = 'ready';

ALTER TABLE statements ADD CONSTRAINT statements_ready_has_file
    CHECK (status <> 'ready' OR (s3_key IS NOT NULL AND file_size IS NOT NULL));
