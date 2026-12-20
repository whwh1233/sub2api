-- IQ Test (智商测试): admin-only periodic SVG quality check for ora-studio-private (gpt-6.3-astra).

CREATE TABLE IF NOT EXISTS iq_test_config (
    id               INTEGER PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    enabled          BOOLEAN      NOT NULL DEFAULT FALSE,
    group_id         BIGINT       NOT NULL DEFAULT 60,
    group_name       VARCHAR(120) NOT NULL DEFAULT 'ora-studio-private',
    model            VARCHAR(120) NOT NULL DEFAULT 'gpt-6.3-astra',
    prompt           TEXT         NOT NULL DEFAULT '创建一个 html 内容是 svg 绘制一个鹈鹕骑自行车的 2D 动画',
    interval_seconds INTEGER      NOT NULL DEFAULT 1800 CHECK (interval_seconds >= 60 AND interval_seconds <= 86400),
    updated_at       TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

INSERT INTO iq_test_config (id, enabled, group_id, group_name, model, prompt, interval_seconds)
VALUES (1, FALSE, 60, 'ora-studio-private', 'gpt-6.3-astra', '创建一个 html 内容是 svg 绘制一个鹈鹕骑自行车的 2D 动画', 1800)
ON CONFLICT (id) DO NOTHING;

CREATE TABLE IF NOT EXISTS iq_test_runs (
    id             BIGSERIAL    PRIMARY KEY,
    group_id       BIGINT       NOT NULL DEFAULT 0,
    group_name     VARCHAR(120) NOT NULL DEFAULT '',
    account_id     BIGINT       NOT NULL DEFAULT 0,
    account_name   VARCHAR(200) NOT NULL DEFAULT '',
    model          VARCHAR(120) NOT NULL,
    response_model VARCHAR(120) NOT NULL DEFAULT '',
    prompt         TEXT         NOT NULL,
    status         VARCHAR(20)  NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'success', 'failed')),
    duration_ms    BIGINT       NOT NULL DEFAULT 0,
    raw_output     TEXT         NOT NULL DEFAULT '',
    extracted_html TEXT         NOT NULL DEFAULT '',
    extracted_svg  TEXT         NOT NULL DEFAULT '',
    has_svg        BOOLEAN      NOT NULL DEFAULT FALSE,
    has_animation  BOOLEAN      NOT NULL DEFAULT FALSE,
    error_message  TEXT         NOT NULL DEFAULT '',
    trigger_source VARCHAR(20)  NOT NULL DEFAULT 'scheduled' CHECK (trigger_source IN ('scheduled', 'manual')),
    created_at     TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    completed_at   TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS iq_test_runs_created_at_idx ON iq_test_runs (created_at DESC);
CREATE INDEX IF NOT EXISTS iq_test_runs_status_created_idx ON iq_test_runs (status, created_at DESC);
