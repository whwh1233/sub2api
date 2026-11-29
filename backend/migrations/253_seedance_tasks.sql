-- Seedance hold-and-settle billing: durable task rows so a background poller can
-- settle or refund balance holds even when clients never poll task status.
CREATE TABLE IF NOT EXISTS seedance_tasks (
    id                 BIGSERIAL PRIMARY KEY,
    task_key           VARCHAR(255) NOT NULL,
    hold_id            VARCHAR(64)  NOT NULL,
    user_id            BIGINT       NOT NULL,
    api_key_id         BIGINT       NOT NULL,
    group_id           BIGINT,
    account_id         BIGINT       NOT NULL,
    model              VARCHAR(255) NOT NULL DEFAULT '',
    upstream_model     VARCHAR(255) NOT NULL DEFAULT '',
    original_model     VARCHAR(255) NOT NULL DEFAULT '',
    request_resolution VARCHAR(16)  NOT NULL DEFAULT '',
    request_duration   INTEGER      NOT NULL DEFAULT 0,
    has_video_input    BOOLEAN      NOT NULL DEFAULT FALSE,
    hold_amount        DECIMAL(20,8) NOT NULL DEFAULT 0,
    hold_billing_model VARCHAR(255) NOT NULL DEFAULT '',
    hold_tokens        INTEGER      NOT NULL DEFAULT 0,
    status             VARCHAR(16)  NOT NULL DEFAULT 'pending',
    attempts           INTEGER      NOT NULL DEFAULT 0,
    not_found_count    INTEGER      NOT NULL DEFAULT 0,
    price_fail_count   INTEGER      NOT NULL DEFAULT 0,
    success_observed   BOOLEAN      NOT NULL DEFAULT FALSE,
    success_tokens     INTEGER      NOT NULL DEFAULT 0,
    success_resolution VARCHAR(16)  NOT NULL DEFAULT '',
    success_observed_at TIMESTAMPTZ,
    next_poll_at       TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    last_error         TEXT         NOT NULL DEFAULT '',
    actual_cost        DECIMAL(20,10),
    created_at         TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    settled_at         TIMESTAMPTZ,
    CONSTRAINT seedance_tasks_status_check CHECK (status IN ('reserving', 'pending', 'settled', 'released', 'expired', 'stuck'))
);

CREATE UNIQUE INDEX IF NOT EXISTS seedance_tasks_task_key_uniq ON seedance_tasks (task_key);
CREATE UNIQUE INDEX IF NOT EXISTS seedance_tasks_hold_id_uniq ON seedance_tasks (hold_id);
CREATE INDEX IF NOT EXISTS seedance_tasks_open_due_idx ON seedance_tasks (next_poll_at) WHERE status IN ('reserving', 'pending');
CREATE INDEX IF NOT EXISTS seedance_tasks_user_created_idx ON seedance_tasks (user_id, created_at DESC);

COMMENT ON TABLE seedance_tasks IS
    'Balance-billed Seedance tasks. The row is inserted as reserving in the same transaction as the frozen hold (task_key = reserving:<hold_id>), becomes pending once upstream accepts, and the poller settles (bill actual, refund hold), captures (bill the hold) or releases (refund hold); stuck = needs manual review';
