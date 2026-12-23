-- sqlc schema input: TABLE definitions only, mirroring migrations/ (the runtime
-- source of truth). Triggers, RLS policies, roles, and functions live in the
-- migrations and are intentionally excluded here so sqlc's parser stays happy.
-- Keep this in sync with migrations/0001..0149 when table shapes change.

CREATE EXTENSION IF NOT EXISTS citext;

CREATE TABLE account (
    id                uuid PRIMARY KEY,
    email             citext NOT NULL UNIQUE,
    email_verified_at timestamptz,
    password_hash     text,
    display_name      text NOT NULL,
    status            text NOT NULL,
    deleted_at        timestamptz,
    created_at        timestamptz NOT NULL,
    updated_at        timestamptz NOT NULL
);

CREATE TABLE account_passkey (
    id            uuid PRIMARY KEY,
    account_id    uuid NOT NULL REFERENCES account (id) ON DELETE CASCADE,
    credential_id bytea NOT NULL UNIQUE,
    credential    bytea NOT NULL,
    name          text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_used_at  timestamptz
);

CREATE TABLE account_passkey_challenge (
    token_hash text PRIMARY KEY,
    account_id uuid REFERENCES account (id) ON DELETE CASCADE,
    purpose    text NOT NULL CHECK (
        (purpose = 'register' AND account_id IS NOT NULL)
        OR (purpose = 'login' AND account_id IS NULL)
    ),
    session    bytea NOT NULL,
    expires_at timestamptz NOT NULL
);

CREATE TABLE principal (
    id               uuid PRIMARY KEY,
    kind             text NOT NULL,
    account_id       uuid,
    home_business_id uuid,
    tenant_root_id   uuid,
    created_at       timestamptz NOT NULL
);

CREATE TABLE business (
    id             uuid PRIMARY KEY,
    parent_id      uuid,
    tenant_root_id uuid NOT NULL,
    name           text NOT NULL,
    status         text NOT NULL,
    deleted_at     timestamptz,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL
);

CREATE TABLE business_closure (
    ancestor_id    uuid NOT NULL,
    descendant_id  uuid NOT NULL,
    depth          int  NOT NULL,
    tenant_root_id uuid NOT NULL,
    PRIMARY KEY (ancestor_id, descendant_id)
);

CREATE TABLE permission (
    key         text PRIMARY KEY,
    module      text NOT NULL,
    description text NOT NULL
);

CREATE TABLE role (
    id             uuid PRIMARY KEY,
    tenant_root_id uuid,
    key            text NOT NULL,
    name           text NOT NULL,
    is_locked      boolean NOT NULL,
    created_at     timestamptz NOT NULL
);

CREATE TABLE role_permission (
    role_id        uuid NOT NULL,
    permission_key text NOT NULL,
    PRIMARY KEY (role_id, permission_key)
);

CREATE TABLE membership (
    id             uuid PRIMARY KEY,
    principal_id   uuid NOT NULL,
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    role_id        uuid NOT NULL,
    granted_by     uuid,
    granted_at     timestamptz NOT NULL
);

CREATE TABLE invitation (
    id             uuid PRIMARY KEY,
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    email          citext NOT NULL,
    role_id        uuid NOT NULL,
    token_hash     text NOT NULL,
    status         text NOT NULL,
    created_by     uuid,
    expires_at     timestamptz NOT NULL,
    accepted_at    timestamptz,
    created_at     timestamptz NOT NULL
);

CREATE TABLE refresh_token (
    id           uuid PRIMARY KEY,
    principal_id uuid NOT NULL,
    token_hash   text NOT NULL UNIQUE,
    family_id    uuid NOT NULL,
    parent_id    uuid,
    used_at      timestamptz,
    revoked_at   timestamptz,
    expires_at   timestamptz NOT NULL,
    created_at   timestamptz NOT NULL
);

CREATE TABLE email_suppression (
    email      citext PRIMARY KEY,
    reason     text NOT NULL,
    created_at timestamptz NOT NULL
);

CREATE TABLE one_time_token (
    id          uuid PRIMARY KEY,
    account_id  uuid,
    email       citext NOT NULL,
    purpose     text NOT NULL,
    token_hash  text NOT NULL UNIQUE,
    new_email   citext,
    expires_at  timestamptz NOT NULL,
    consumed_at timestamptz,
    created_at  timestamptz NOT NULL
);

CREATE TABLE account_erasure (
    account_id   uuid PRIMARY KEY,
    requested_at timestamptz NOT NULL,
    purge_after  timestamptz NOT NULL,
    purged_at    timestamptz,
    created_at   timestamptz NOT NULL
);

CREATE TABLE audit_entry (
    id                 uuid PRIMARY KEY,
    business_id        uuid,
    tenant_root_id     uuid,
    actor_principal_id uuid,
    action             text NOT NULL,
    target_type        text,
    target_id          uuid,
    inputs             jsonb,
    outputs            jsonb,
    decision           text,
    correlation_id     text,
    old_value          jsonb,
    new_value          jsonb,
    created_at         timestamptz NOT NULL
);

-- ============================================================================
-- Native Support Desk (spec 002) — mirrors migrations/0013..0016.
-- ============================================================================

CREATE TYPE inbound_address_kind     AS ENUM ('system', 'custom');
CREATE TYPE email_domain_mode        AS ENUM ('forward_in', 'subdomain_mx', 'provider_route');
CREATE TYPE email_domain_spf_state   AS ENUM ('unknown', 'pending', 'pass', 'fail');
CREATE TYPE ticket_status            AS ENUM ('new', 'open', 'pending', 'solved', 'closed');
CREATE TYPE ticket_priority          AS ENUM ('low', 'normal', 'high', 'urgent');
CREATE TYPE ticket_message_direction AS ENUM ('inbound', 'outbound', 'note');
CREATE TYPE message_delivery_state   AS ENUM ('pending', 'sent', 'failed');

CREATE TABLE email_domain (
    id                   uuid PRIMARY KEY,
    business_id          uuid NOT NULL,
    tenant_root_id       uuid NOT NULL,
    domain               citext NOT NULL,
    mode                 email_domain_mode NOT NULL,
    verify_token         text NOT NULL,
    verified_at          timestamptz,
    dkim_selector        text,
    dkim_public_key      text,
    dkim_private_key_ref text,
    spf_state            email_domain_spf_state NOT NULL,
    created_at           timestamptz NOT NULL,
    updated_at           timestamptz NOT NULL,
    UNIQUE (tenant_root_id, domain),
    UNIQUE (id, tenant_root_id)
);

CREATE TABLE inbound_address (
    id              uuid PRIMARY KEY,
    business_id     uuid NOT NULL,
    tenant_root_id  uuid NOT NULL,
    address         citext NOT NULL,
    kind            inbound_address_kind NOT NULL,
    email_domain_id uuid,
    created_at      timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL,
    send_as         citext,
    UNIQUE (tenant_root_id, address)
);

CREATE TABLE requester (
    id             uuid PRIMARY KEY,
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    email          citext NOT NULL,
    display_name   text,
    contact_id     uuid,
    first_seen_at  timestamptz NOT NULL,
    last_seen_at   timestamptz NOT NULL,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    UNIQUE (tenant_root_id, email),
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (contact_id, tenant_root_id) REFERENCES contact (id, tenant_root_id)
);

CREATE TABLE ticket (
    id                    uuid PRIMARY KEY,
    business_id           uuid NOT NULL,
    tenant_root_id        uuid NOT NULL,
    requester_id          uuid NOT NULL,
    subject               text NOT NULL,
    status                ticket_status NOT NULL,
    priority              ticket_priority NOT NULL,
    assignee_principal_id uuid,
    reply_token           text NOT NULL,
    last_message_at       timestamptz NOT NULL,
    redacted_at           timestamptz,
    created_at            timestamptz NOT NULL,
    updated_at            timestamptz NOT NULL,
    connector_id          uuid,
    external_id           text,
    external_url          text,
    historical_source     text,
    historical_id         text,
    historical_hash       bytea,
    historical_metadata   jsonb,
    UNIQUE (id, tenant_root_id),
    UNIQUE (tenant_root_id, reply_token),
    CONSTRAINT ticket_connector_external_chk CHECK (connector_id IS NULL OR external_id IS NOT NULL)
);

CREATE TABLE ticket_tag (
    ticket_id      uuid NOT NULL,
    tag            citext NOT NULL,
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    created_at     timestamptz NOT NULL,
    PRIMARY KEY (ticket_id, tag)
);

CREATE TABLE ticket_message (
    id                  uuid PRIMARY KEY,
    ticket_id           uuid NOT NULL,
    business_id         uuid NOT NULL,
    tenant_root_id      uuid NOT NULL,
    direction           ticket_message_direction NOT NULL,
    author_principal_id uuid,
    message_id          text NOT NULL,
    in_reply_to         text,
    "references"        text[] NOT NULL,
    body_text           text,
    body_html           text,
    auth_results        jsonb,
    is_auto_reply       boolean NOT NULL,
    created_at          timestamptz NOT NULL,
    delivery_state      message_delivery_state,
    delivery_error      text,
    source_approval_item_id uuid,
    connector_id        uuid,
    external_id         text,
    dropped_attachments jsonb NOT NULL DEFAULT '[]'::jsonb,
    historical_id       text,
    historical_metadata jsonb,
    UNIQUE (tenant_root_id, message_id),
    UNIQUE (id, tenant_root_id),
    CONSTRAINT ticket_message_connector_external_chk CHECK (connector_id IS NULL OR external_id IS NOT NULL)
);
CREATE UNIQUE INDEX ticket_external_idx ON ticket (connector_id, external_id) WHERE connector_id IS NOT NULL;
CREATE UNIQUE INDEX ticket_message_external_idx ON ticket_message (connector_id, external_id) WHERE connector_id IS NOT NULL;
CREATE UNIQUE INDEX email_domain_verified_global_uq ON email_domain (domain) WHERE verified_at IS NOT NULL;
CREATE UNIQUE INDEX inbound_address_custom_global_uq ON inbound_address (address) WHERE kind = 'custom';
CREATE UNIQUE INDEX ticket_message_source_approval_idx ON ticket_message (source_approval_item_id) WHERE source_approval_item_id IS NOT NULL;

CREATE TABLE attachment (
    id                uuid PRIMARY KEY,
    ticket_message_id uuid NOT NULL,
    business_id       uuid NOT NULL,
    tenant_root_id    uuid NOT NULL,
    blob_key          text NOT NULL,
    filename          text,
    content_type      text NOT NULL,
    size              bigint NOT NULL,
    created_at        timestamptz NOT NULL,
    staff_only        boolean NOT NULL DEFAULT false,
    historical_id     text,
    UNIQUE (tenant_root_id, blob_key)
);

CREATE TABLE outbox (
    id             uuid PRIMARY KEY,
    tenant_root_id uuid NOT NULL,
    topic          text NOT NULL,
    payload        jsonb NOT NULL,
    available_at   timestamptz NOT NULL,
    processed_at   timestamptz,
    attempts       int NOT NULL,
    created_at     timestamptz NOT NULL
);

CREATE TABLE notification (
    id             uuid PRIMARY KEY,
    tenant_root_id uuid NOT NULL,
    principal_id   uuid NOT NULL,
    kind           text NOT NULL,
    ref            jsonb NOT NULL,
    read_at        timestamptz,
    created_at     timestamptz NOT NULL
);

-- ============================================================================
-- Agent runtime (spec 003) — mirrors migrations/0025.
-- ============================================================================

CREATE TYPE ai_provider AS ENUM ('anthropic', 'openai', 'ollama', 'vllm', 'openrouter', 'huggingface', 'openai_codex');

CREATE TABLE ai_provider_credential (
    id              uuid PRIMARY KEY,
    business_id     uuid NOT NULL,
    tenant_root_id  uuid NOT NULL,
    provider        ai_provider NOT NULL,
    sealed_key_ref  text,
    base_url        text,
    default_model   text NOT NULL,
    allow_private_base_url boolean NOT NULL,
    max_concurrent_lanes integer NOT NULL,
    chatgpt_account_id text,
    oauth_refresh_token text,
    oauth_access_expiry timestamptz,
    chatgpt_plan text,
    created_at      timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL,
    UNIQUE (business_id, provider),
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id)
);

CREATE TABLE agent (
    id                   uuid PRIMARY KEY,
    business_id          uuid NOT NULL,
    tenant_root_id       uuid NOT NULL,
    principal_id         uuid NOT NULL,
    name                 text NOT NULL,
    provider             ai_provider NOT NULL,
    model                text NOT NULL,
    system_prompt        text NOT NULL,
    allowed_tools        text[] NOT NULL,
    autonomy_mode        smallint NOT NULL,
    enabled              boolean NOT NULL,
    monthly_budget_cents integer NOT NULL,
    created_at           timestamptz NOT NULL,
    updated_at           timestamptz NOT NULL,
    allowed_mcp_servers  uuid[] NOT NULL,
    retriage_on_reply    boolean NOT NULL,
    web_allowed_domains  text[] NOT NULL,
    UNIQUE (business_id, name),
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (principal_id) REFERENCES principal (id)
);

CREATE TABLE agent_run (
    id             uuid PRIMARY KEY,
    agent_id       uuid NOT NULL,
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    trigger        text NOT NULL,
    target_type    text,
    target_id      uuid,
    status         text NOT NULL,
    tokens_in      integer NOT NULL,
    tokens_out     integer NOT NULL,
    cost_cents     bigint NOT NULL,
    correlation_id text NOT NULL,
    error          text,
    trigger_dedup_key text,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (agent_id, tenant_root_id) REFERENCES agent (id, tenant_root_id),
    CONSTRAINT agent_run_trigger_check CHECK (trigger = ANY (ARRAY['event', 'manual', 'reply', 'code_review']))
);
CREATE UNIQUE INDEX agent_run_trigger_dedup_idx
    ON agent_run (agent_id, trigger_dedup_key)
    WHERE trigger_dedup_key IS NOT NULL;

CREATE TABLE approval_item (
    id                      uuid PRIMARY KEY,
    agent_run_id            uuid NOT NULL,
    business_id             uuid NOT NULL,
    tenant_root_id          uuid NOT NULL,
    tool                    text NOT NULL,
    args                    jsonb NOT NULL,
    effect_class            smallint NOT NULL,
    state                   text NOT NULL,
    decided_by_principal_id uuid,
    decided_at              timestamptz,
    executed_at             timestamptz,
    expires_at              timestamptz NOT NULL,
    error                   text,
    created_at              timestamptz NOT NULL,
    updated_at              timestamptz NOT NULL,
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (agent_run_id, tenant_root_id) REFERENCES agent_run (id, tenant_root_id)
);

CREATE TABLE mcp_server (
    id              uuid PRIMARY KEY,
    business_id     uuid NOT NULL,
    tenant_root_id  uuid NOT NULL,
    name            text NOT NULL,
    url             text NOT NULL,
    sealed_auth_ref text,
    enabled         boolean NOT NULL,
    created_at      timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL,
    UNIQUE (business_id, name),
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id)
);
CREATE INDEX mcp_server_business_idx ON mcp_server (business_id, tenant_root_id);

CREATE TABLE mcp_tool_policy (
    mcp_server_id  uuid     NOT NULL,
    business_id    uuid     NOT NULL,
    tenant_root_id uuid     NOT NULL,
    tool_name      text     NOT NULL,
    effect         smallint NOT NULL,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    PRIMARY KEY (mcp_server_id, tool_name),
    FOREIGN KEY (mcp_server_id, tenant_root_id) REFERENCES mcp_server (id, tenant_root_id) ON DELETE CASCADE,
    FOREIGN KEY (business_id, tenant_root_id)   REFERENCES business (id, tenant_root_id)
);
CREATE INDEX mcp_tool_policy_business_idx ON mcp_tool_policy (business_id, tenant_root_id);

-- security: system catalog, no tenant scoping (like permission in 0003) — no RLS,
-- SELECT-only grant; writes happen via migration, never from the app.
CREATE TABLE model_pricing (
    model_id              text NOT NULL,
    provider              text NOT NULL,
    display_name          text NOT NULL,
    context_window        integer NOT NULL,
    input_cents_per_mtok  bigint NOT NULL,
    output_cents_per_mtok bigint NOT NULL,
    supports_tools        boolean NOT NULL,
    enabled               boolean NOT NULL,
    created_at            timestamptz NOT NULL,
    updated_at            timestamptz NOT NULL,
    -- Provider-aware PK (manyforge-6fx.2): a $0 openai_codex 'gpt-5' must not claim the
    -- model_id globally and shadow a metered same-named model of another provider.
    PRIMARY KEY (provider, model_id)
);

-- ============================================================================
-- External connectors + secret vault (spec 004) — mirrors migrations/0040.
-- ============================================================================

CREATE TYPE connector_type AS ENUM ('jira', 'zendesk');

CREATE TABLE secret (
    id              uuid PRIMARY KEY,
    business_id     uuid NOT NULL,
    tenant_root_id  uuid NOT NULL,
    scope           text NOT NULL,
    sealed_value    text NOT NULL,
    created_at      timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL,
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id)
);
CREATE INDEX secret_business_idx ON secret (business_id, tenant_root_id);

CREATE TABLE connector (
    id                      uuid PRIMARY KEY,
    business_id             uuid NOT NULL,
    tenant_root_id          uuid NOT NULL,
    type                    connector_type NOT NULL,
    display_name            text NOT NULL,
    base_url                text NOT NULL,
    allow_private_base_url  boolean NOT NULL,
    suppress_native_notifications boolean NOT NULL DEFAULT false,
    secret_ref              uuid NOT NULL,
    config                  jsonb NOT NULL,
    status                  text NOT NULL,
    last_reconciled_at      timestamptz,
    created_at              timestamptz NOT NULL,
    updated_at              timestamptz NOT NULL,
    UNIQUE (id, tenant_root_id),
    CONSTRAINT connector_status_chk CHECK (status IN ('enabled', 'disabled')),
    UNIQUE (business_id, type, base_url),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (secret_ref, tenant_root_id) REFERENCES secret (id, tenant_root_id)
);
CREATE INDEX connector_business_idx ON connector (business_id, tenant_root_id);

CREATE TABLE connector_sync_state (
    ticket_id           uuid PRIMARY KEY,
    business_id         uuid NOT NULL,
    tenant_root_id      uuid NOT NULL,
    connector_id        uuid NOT NULL,
    external_id         text NOT NULL,
    snapshot            jsonb NOT NULL,
    external_updated_at timestamptz NOT NULL,
    synced_at           timestamptz NOT NULL,
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (ticket_id, tenant_root_id) REFERENCES ticket (id, tenant_root_id),
    FOREIGN KEY (connector_id, tenant_root_id) REFERENCES connector (id, tenant_root_id)
);
CREATE INDEX connector_sync_state_business_idx ON connector_sync_state (business_id, tenant_root_id);

CREATE TABLE connector_webhook_delivery (
    id                   uuid PRIMARY KEY,
    business_id          uuid NOT NULL,
    tenant_root_id       uuid NOT NULL,
    connector_id         uuid NOT NULL,
    external_delivery_id text NOT NULL,
    received_at          timestamptz NOT NULL,
    UNIQUE (connector_id, external_delivery_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (connector_id, tenant_root_id) REFERENCES connector (id, tenant_root_id)
);
CREATE INDEX connector_webhook_delivery_business_idx ON connector_webhook_delivery (business_id, tenant_root_id);

CREATE TYPE connector_outbound_op_type   AS ENUM ('comment', 'create_issue', 'transition');
CREATE TYPE connector_outbound_op_status AS ENUM ('pending', 'in_progress', 'done', 'failed', 'dismissed');

CREATE TABLE connector_outbound_op (
    id             uuid PRIMARY KEY,
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    connector_id   uuid NOT NULL,
    ticket_id      uuid NOT NULL,
    message_id     uuid,
    op_type        connector_outbound_op_type NOT NULL,
    status         connector_outbound_op_status NOT NULL,
    attempts       int NOT NULL,
    body           text,
    last_error     text,
    internal       boolean NOT NULL DEFAULT false,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (connector_id, tenant_root_id) REFERENCES connector (id, tenant_root_id),
    FOREIGN KEY (ticket_id, tenant_root_id) REFERENCES ticket (id, tenant_root_id)
);
CREATE INDEX connector_outbound_op_business_idx ON connector_outbound_op (business_id, tenant_root_id);

-- Spec 005 CRM: tenant-wide contacts + companies (migrations/0057).
CREATE TABLE company (
    id             uuid PRIMARY KEY,
    tenant_root_id uuid NOT NULL,
    name           text NOT NULL,
    domain         citext,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    UNIQUE (id, tenant_root_id)
);
CREATE UNIQUE INDEX company_tenant_domain_uq ON company (tenant_root_id, domain) WHERE domain IS NOT NULL;

CREATE TABLE contact (
    id             uuid PRIMARY KEY,
    tenant_root_id uuid NOT NULL,
    primary_email  citext NOT NULL,
    display_name   text,
    company_id     uuid,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    deleted_at     timestamptz,
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (company_id, tenant_root_id) REFERENCES company (id, tenant_root_id)
);
CREATE UNIQUE INDEX contact_tenant_email_uq ON contact (tenant_root_id, primary_email) WHERE deleted_at IS NULL;
CREATE INDEX contact_company_idx ON contact (company_id, tenant_root_id);

-- Spec 005 CRM Phase B: tenant-wide activity timeline (migrations/0062).
CREATE TABLE activity_entry (
    id             uuid PRIMARY KEY,
    tenant_root_id uuid NOT NULL,
    business_id    uuid NOT NULL,
    contact_id     uuid NOT NULL,
    kind           text NOT NULL,
    occurred_at    timestamptz NOT NULL,
    actor          text,
    source_type    text NOT NULL,
    source_id      uuid,
    summary        text NOT NULL,
    metadata       jsonb,
    created_at     timestamptz NOT NULL,
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (contact_id, tenant_root_id) REFERENCES contact (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id)
);
CREATE INDEX activity_contact_time_idx  ON activity_entry (contact_id, occurred_at DESC, id DESC);
CREATE INDEX activity_business_time_idx ON activity_entry (business_id, occurred_at DESC);
CREATE UNIQUE INDEX activity_dedup_idx ON activity_entry (tenant_root_id, source_type, source_id, kind) WHERE source_id IS NOT NULL;

-- Spec 007 code-review agent: per-business GitHub repo connector (migrations/0070).
CREATE TABLE repo_connector (
    id                     uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id            uuid NOT NULL,
    tenant_root_id         uuid NOT NULL,
    type                   text NOT NULL DEFAULT 'github',
    display_name           text NOT NULL,
    base_url               text NOT NULL,
    repo                   text NOT NULL,
    allow_private_base_url boolean NOT NULL DEFAULT false,
    secret_ref             uuid,
    config                 jsonb NOT NULL DEFAULT '{}'::jsonb,
    status                 text NOT NULL DEFAULT 'enabled',
    created_at             timestamptz NOT NULL DEFAULT now(),
    updated_at             timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (secret_ref, tenant_root_id) REFERENCES secret (id, tenant_root_id),
    -- migrations/0083: app-backed connectors (type='github_app') store no PAT — secret_ref
    -- is NULL and config carries the installation_id instead.
    CONSTRAINT repo_connector_type_chk CHECK (type IN ('github', 'github_app')),
    CONSTRAINT repo_connector_secret_ref_chk CHECK (
        (type = 'github'     AND secret_ref IS NOT NULL) OR
        (type = 'github_app' AND secret_ref IS NULL AND config ? 'installation_id')
    )
);
-- One app-backed connector per (business, repo) — migrations/0083.
CREATE UNIQUE INDEX repo_connector_github_app_repo_uq ON repo_connector (business_id, repo) WHERE type = 'github_app';

-- Spec 007 code-review agent: one review of one PR, linked to an agent_run (migrations/0071).
-- Spec 007 slice 2: durable work-queue columns added in migrations/0072.
CREATE TABLE code_review (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id        uuid NOT NULL,
    tenant_root_id     uuid NOT NULL,
    agent_run_id       uuid,
    repo_connector_id  uuid NOT NULL,
    pr_number          integer NOT NULL,
    head_sha           text NOT NULL DEFAULT '',
    status             text NOT NULL DEFAULT 'pending',
    summary            text NOT NULL DEFAULT '',
    findings           jsonb NOT NULL DEFAULT '[]'::jsonb,
    external_review_ref text NOT NULL DEFAULT '',
    posted_at          timestamptz,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    principal_id       uuid,
    agent_id           uuid,
    attempts           integer NOT NULL DEFAULT 0,
    run_after          timestamptz NOT NULL DEFAULT now(),
    lease_expires_at   timestamptz,
    last_error         text NOT NULL DEFAULT '',
    model              text NOT NULL DEFAULT '',
    tokens_in          integer NOT NULL DEFAULT 0,
    tokens_out         integer NOT NULL DEFAULT 0,
    cost_cents         bigint NOT NULL DEFAULT 0,
    progress           jsonb,
    dimension_runs     jsonb NOT NULL DEFAULT '[]'::jsonb,
    force              boolean NOT NULL DEFAULT false,
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (repo_connector_id, tenant_root_id) REFERENCES repo_connector (id, tenant_root_id),
    -- migrations/0084: 'superseded' added when a new push cancels an unstarted review.
    CONSTRAINT code_review_status_chk CHECK (status IN ('pending','running','succeeded','failed','superseded'))
);

CREATE TABLE review_dimension (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     uuid NOT NULL,
    tenant_root_id  uuid NOT NULL,
    dimension       text NOT NULL,
    provider        ai_provider,
    model           text NOT NULL DEFAULT '',
    fallback_chain  jsonb NOT NULL DEFAULT '[]',
    prompt          text NOT NULL DEFAULT '',
    scope_globs     text[] NOT NULL DEFAULT '{}',
    min_severity    text NOT NULL DEFAULT 'info',
    enabled         boolean NOT NULL DEFAULT true,
    sort_order      integer NOT NULL DEFAULT 0,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (business_id, dimension),
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    CONSTRAINT review_dimension_dimension_chk
        CHECK (dimension IN ('security', 'correctness', 'performance', 'ui', 'docs', 'tests', 'general')),
    CONSTRAINT review_dimension_min_severity_chk
        CHECK (min_severity IN ('info', 'warning', 'error'))
);

-- Per-repo dimension overrides (Spec 008 Slice 4, manyforge-e54.2). See migration 0101.
CREATE TABLE review_dimension_repo_override (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id       uuid NOT NULL,
    tenant_root_id    uuid NOT NULL,
    repo_connector_id uuid NOT NULL,
    dimension_key     text NOT NULL,
    enabled           boolean NOT NULL DEFAULT true,
    min_severity      text,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    UNIQUE (repo_connector_id, dimension_key),
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (repo_connector_id, tenant_root_id) REFERENCES repo_connector (id, tenant_root_id),
    CONSTRAINT review_dimension_repo_override_dimension_chk
        CHECK (dimension_key IN ('security', 'correctness', 'performance', 'ui', 'docs', 'tests', 'general')),
    CONSTRAINT review_dimension_repo_override_min_severity_chk
        CHECK (min_severity IS NULL OR min_severity IN ('info', 'warning', 'error'))
);

-- Cross-iteration finding tracking (Spec 008 Slice 4, manyforge-e54.1). See migration 0100.
CREATE TABLE code_review_finding_seen (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     uuid NOT NULL,
    tenant_root_id  uuid NOT NULL,
    repo            text NOT NULL,
    pr_number       integer NOT NULL,
    fingerprint     text NOT NULL,
    first_seen_sha  text NOT NULL,
    last_seen_sha   text NOT NULL,
    status          text NOT NULL DEFAULT 'open',
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (business_id, repo, pr_number, fingerprint),
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    CONSTRAINT code_review_finding_seen_status_chk
        CHECK (status IN ('open', 'resolved'))
);

CREATE TABLE review_config (
    business_id     uuid PRIMARY KEY,
    tenant_root_id  uuid NOT NULL,
    dedupe          boolean NOT NULL DEFAULT true,
    verify_enabled  boolean NOT NULL DEFAULT false,
    verify_provider ai_provider,
    verify_model    text NOT NULL DEFAULT '',
    cite_rules      boolean NOT NULL DEFAULT false,
    post_mode       text NOT NULL DEFAULT 'single',
    review_agent_chain uuid[] NOT NULL DEFAULT '{}',
    updated_at      timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id)
);

CREATE INDEX code_review_claim_idx ON code_review (status, run_after);

CREATE TABLE github_app_config (
    id                    integer PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    app_id                bigint  NOT NULL,
    slug                  text    NOT NULL,
    client_id             text    NOT NULL,
    sealed_client_secret  text    NOT NULL,
    sealed_private_key    text    NOT NULL,
    sealed_webhook_secret text    NOT NULL,
    created_at            timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE github_setup_nonce (
    nonce       text PRIMARY KEY,
    consumed_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE github_app_installation (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    installation_id bigint NOT NULL UNIQUE,
    account_login   text   NOT NULL,
    account_type    text   NOT NULL DEFAULT 'Organization',
    business_id     uuid,
    tenant_root_id  uuid,
    agent_id        uuid,
    enabled         boolean NOT NULL DEFAULT true,
    config          jsonb   NOT NULL DEFAULT '{}'::jsonb,
    suspended_at    timestamptz,
    deleted_at      timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

-- Webhook delivery dedup (tenantless — installation is the key pre-link). migrations/0084.
CREATE TABLE github_webhook_delivery (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    installation_id bigint NOT NULL,
    external_delivery_id text NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (installation_id, external_delivery_id)
);

-- Codex OAuth pending state. migrations/0095.
CREATE TABLE codex_oauth_pending (
    jti                  uuid PRIMARY KEY,
    business_id          uuid NOT NULL,
    tenant_root_id       uuid NOT NULL,
    flow                 text NOT NULL,
    sealed_device_code   text,
    sealed_pkce_verifier text,
    default_model        text NOT NULL,
    base_url             text,
    max_concurrent_lanes integer NOT NULL,
    status               text NOT NULL DEFAULT 'pending',
    created_at           timestamptz NOT NULL DEFAULT now(),
    expires_at           timestamptz NOT NULL,
    UNIQUE (jti, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id)
);

-- ===== Feedback / Feature-Request Boards (Spec 006, migrations 0102). =====
-- Business-scoped. sqlc input only: RLS policies, triggers, grants, and the public-ingress
-- SECURITY DEFINER functions live in the migration, not here (schema.sql carries structure
-- for codegen). The DEFINER fns are called via raw tx.QueryRow, so they need no sqlc model.
CREATE TYPE feedback_status AS ENUM ('open', 'planned', 'in_progress', 'done', 'declined');

CREATE TABLE feedback_board (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    slug           text NOT NULL,
    name           text NOT NULL,
    description    text,
    is_public      boolean NOT NULL DEFAULT false,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    UNIQUE (business_id, slug),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id)
);

CREATE TABLE feedback_post (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id         uuid NOT NULL,
    tenant_root_id      uuid NOT NULL,
    board_id            uuid NOT NULL,
    title               text NOT NULL,
    body                text,
    status              feedback_status NOT NULL DEFAULT 'open',
    vote_count          int  NOT NULL DEFAULT 0,
    author_kind         text NOT NULL DEFAULT 'principal',
    author_principal_id uuid,
    author_identity     text,
    ticket_id           uuid,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    deleted_at          timestamptz,
    identity_verified   boolean NOT NULL DEFAULT false,
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (board_id, tenant_root_id)  REFERENCES feedback_board (id, tenant_root_id),
    FOREIGN KEY (ticket_id, tenant_root_id) REFERENCES ticket (id, tenant_root_id),
    FOREIGN KEY (author_principal_id) REFERENCES principal (id),
    CONSTRAINT feedback_post_author_chk CHECK (
        (author_kind = 'principal' AND author_principal_id IS NOT NULL AND author_identity IS NULL) OR
        (author_kind = 'public'    AND author_principal_id IS NULL)
    )
);
CREATE INDEX feedback_post_board_idx
    ON feedback_post (board_id, tenant_root_id) WHERE deleted_at IS NULL;
CREATE INDEX feedback_post_board_rank_idx
    ON feedback_post (board_id, vote_count DESC, created_at DESC) WHERE deleted_at IS NULL;

CREATE TABLE feedback_vote (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    post_id        uuid NOT NULL,
    voter_identity text NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    identity_verified boolean NOT NULL DEFAULT false,
    UNIQUE (id, tenant_root_id),
    UNIQUE (post_id, voter_identity),
    FOREIGN KEY (post_id, tenant_root_id) REFERENCES feedback_post (id, tenant_root_id)
);

CREATE TABLE feedback_ingest_key (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     uuid NOT NULL,
    tenant_root_id  uuid NOT NULL,
    board_id        uuid NOT NULL,
    publishable_key text NOT NULL,
    label           text,
    status          text NOT NULL DEFAULT 'enabled',
    created_at      timestamptz NOT NULL DEFAULT now(),
    revoked_at      timestamptz,
    sealed_secret   text,
    UNIQUE (id, tenant_root_id),
    UNIQUE (publishable_key),
    FOREIGN KEY (board_id, tenant_root_id) REFERENCES feedback_board (id, tenant_root_id)
);

-- Exactly-once submit consumed-set (migrations/0104). Written and read ONLY by the
-- SECURITY DEFINER functions of migration 0104 — no sqlc query targets this table directly.
-- RLS-locked with no policies/grants in the real DB (no app-role access at all); declared
-- here only so sqlc can type the schema consistently.
CREATE TABLE feedback_ingest_idempotency (
    key_id         uuid NOT NULL,
    idem_key       text NOT NULL,
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    body_sha256    bytea NOT NULL,
    post_id        uuid,
    created_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (key_id, idem_key)
);

-- manyforge-p20 telemetry client registration (migrations/0105). The partitioned event tables
-- (analytics_event, crash_event) and the rollup tables are deliberately NOT declared here: they
-- are written only by the SECURITY DEFINER ingest/rollup functions of 0105 and read by consumer
-- epics, so no sqlc query targets them.
CREATE TABLE telemetry_client (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     uuid NOT NULL,
    tenant_root_id  uuid NOT NULL,
    kind            text NOT NULL,
    name            text NOT NULL,
    publishable_key text NOT NULL,
    require_signature boolean NOT NULL DEFAULT false,
    sealed_secret   text,
    allowed_origins text[] NOT NULL DEFAULT '{}',
    status          text NOT NULL DEFAULT 'active',
    created_at      timestamptz NOT NULL DEFAULT now(),
    revoked_at      timestamptz,
    UNIQUE (id, tenant_root_id),
    UNIQUE (publishable_key)
);

-- Governed analytics custom-event properties (migration 0122). Mutations use a SECURITY DEFINER
-- replacement function; the app role receives read access only.
CREATE TABLE analytics_property_rule (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_root_id  uuid NOT NULL,
    business_id     uuid NOT NULL,
    client_id       uuid NOT NULL,
    event_name      text NOT NULL,
    property_key    text NOT NULL,
    label           text NOT NULL,
    enabled_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (client_id, event_name, property_key),
    FOREIGN KEY (client_id, tenant_root_id) REFERENCES telemetry_client(id, tenant_root_id)
        ON DELETE CASCADE DEFERRABLE INITIALLY IMMEDIATE
);

-- Mailing lists, sending profiles, and templates (Spec 013, migration 0124).
-- RLS, immutable-root and merge-fence triggers, grants, and the permission catalog live in
-- the migration; this structural mirror exists for sqlc only.
CREATE TYPE mailing_send_mode AS ENUM ('relay', 'resend', 'ses');
CREATE TYPE mailing_subscriber_status AS ENUM (
    'pending', 'active', 'unsubscribed', 'bounced', 'complained'
);
CREATE TYPE mailing_consent_source AS ENUM (
    'public_form', 'api', 'csv_import', 'crm', 'manual'
);
CREATE TYPE mailing_suppression_reason AS ENUM (
    'bounce', 'complaint', 'unsubscribe', 'manual'
);

CREATE TABLE mailing_sending_profile (
    id                    uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id           uuid NOT NULL,
    tenant_root_id        uuid NOT NULL,
    mode                  mailing_send_mode NOT NULL,
    from_email            citext NOT NULL,
    from_name             text NOT NULL,
    reply_to              citext,
    postal_address        text,
    email_domain_id       uuid,
    secret_ref            uuid,
    ses_region            text,
    ses_configuration_set text,
    sns_topic_arn         text,
    resend_provisioning_token uuid,
    resend_provisioning_expires_at timestamptz,
    resend_cleanup_required boolean NOT NULL DEFAULT false,
    status                text NOT NULL DEFAULT 'unverified',
    last_verified_at      timestamptz,
    verify_error          text,
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now(),
    feedback_status      text NOT NULL DEFAULT 'pending',
    feedback_error       text,
    feedback_confirmed_at timestamptz,
    UNIQUE (id, tenant_root_id),
    UNIQUE (business_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (email_domain_id, tenant_root_id) REFERENCES email_domain (id, tenant_root_id),
    FOREIGN KEY (secret_ref, tenant_root_id) REFERENCES secret (id, tenant_root_id),
    CHECK (status IN ('unverified', 'verified', 'error')),
    CHECK (
        (resend_provisioning_token IS NULL AND resend_provisioning_expires_at IS NULL)
        OR (resend_provisioning_token IS NOT NULL AND resend_provisioning_expires_at IS NOT NULL)
    ),
    CHECK (
        (mode = 'relay' AND email_domain_id IS NOT NULL AND secret_ref IS NULL)
        OR (mode IN ('resend', 'ses') AND email_domain_id IS NULL AND secret_ref IS NOT NULL)
    )
);

CREATE TABLE mailing_list (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    slug           text NOT NULL,
    name           text NOT NULL,
    description    text,
    double_opt_in  boolean NOT NULL DEFAULT true,
    status         text NOT NULL DEFAULT 'active',
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    UNIQUE (id, business_id, tenant_root_id),
    UNIQUE (business_id, slug),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    CHECK (status IN ('active', 'archived'))
);

CREATE TABLE mailing_list_key (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     uuid NOT NULL,
    tenant_root_id  uuid NOT NULL,
    list_id         uuid NOT NULL,
    publishable_key text NOT NULL,
    sealed_secret   text,
    label           text,
    status          text NOT NULL DEFAULT 'enabled',
    created_at      timestamptz NOT NULL DEFAULT now(),
    revoked_at      timestamptz,
    UNIQUE (id, tenant_root_id),
    UNIQUE (id, list_id, business_id, tenant_root_id),
    UNIQUE (publishable_key),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (list_id, tenant_root_id) REFERENCES mailing_list (id, tenant_root_id) ON DELETE CASCADE,
    FOREIGN KEY (list_id, business_id, tenant_root_id)
        REFERENCES mailing_list (id, business_id, tenant_root_id) ON DELETE CASCADE,
    CHECK (status IN ('enabled', 'revoked'))
);

CREATE TABLE list_subscriber (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id         uuid NOT NULL,
    tenant_root_id      uuid NOT NULL,
    list_id             uuid NOT NULL,
    email               citext NOT NULL,
    first_name          text,
    last_name           text,
    attributes          jsonb NOT NULL DEFAULT '{}',
    status              mailing_subscriber_status NOT NULL,
    contact_id          uuid,
    consent_source      mailing_consent_source NOT NULL,
    consent_attested_by uuid,
    consent_ip          inet,
    consent_user_agent  text,
    consent_at          timestamptz NOT NULL DEFAULT now(),
    confirm_token_hash  bytea,
    confirm_expires_at  timestamptz,
    confirmed_at        timestamptz,
    unsubscribed_at     timestamptz,
    status_reason       text,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    UNIQUE (id, business_id, tenant_root_id),
    UNIQUE (list_id, email),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (list_id, tenant_root_id) REFERENCES mailing_list (id, tenant_root_id) ON DELETE CASCADE,
    FOREIGN KEY (contact_id, tenant_root_id) REFERENCES contact (id, tenant_root_id),
    CHECK (consent_source = 'public_form' OR consent_attested_by IS NOT NULL),
    CHECK (
        (confirm_token_hash IS NULL AND confirm_expires_at IS NULL)
        OR (confirm_token_hash IS NOT NULL AND confirm_expires_at IS NOT NULL)
    )
);

CREATE TABLE subscriber_tag (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    list_id        uuid NOT NULL,
    subscriber_id  uuid NOT NULL,
    tag            citext NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    UNIQUE (subscriber_id, tag),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (list_id, tenant_root_id) REFERENCES mailing_list (id, tenant_root_id) ON DELETE CASCADE,
    FOREIGN KEY (subscriber_id, tenant_root_id) REFERENCES list_subscriber (id, tenant_root_id) ON DELETE CASCADE
);

CREATE TABLE mailing_suppression (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    email          citext NOT NULL,
    reason         mailing_suppression_reason NOT NULL,
    source         text NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    UNIQUE (business_id, email),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id)
);

CREATE TABLE mailing_template (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    name           text NOT NULL,
    subject        text NOT NULL,
    preheader      text,
    body_markdown  text NOT NULL,
    track_opens    boolean NOT NULL DEFAULT true,
    track_clicks   boolean NOT NULL DEFAULT true,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id)
);

-- Mailing campaigns, shared delivery queue, and tracking (Spec 013, migration 0126).
CREATE TYPE campaign_status AS ENUM (
    'draft', 'scheduled', 'sending', 'sent', 'cancelled', 'failed'
);
CREATE TYPE mailing_delivery_status AS ENUM (
    'queued', 'sending', 'sent', 'delivered', 'bounced', 'complained',
    'failed', 'suppressed', 'cancelled'
);
CREATE TYPE mailing_track_kind AS ENUM (
    'open', 'click', 'unsubscribe', 'delivered', 'bounce', 'complaint'
);
CREATE TYPE mailing_delivery_source AS ENUM ('campaign', 'automation');

CREATE TABLE campaign (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id        uuid NOT NULL,
    tenant_root_id     uuid NOT NULL,
    list_id            uuid NOT NULL,
    profile_id         uuid,
    name               text NOT NULL,
    subject            text NOT NULL,
    preheader          text,
    body_markdown      text NOT NULL,
    tag_filter         text[] NOT NULL DEFAULT '{}',
    track_opens        boolean NOT NULL DEFAULT true,
    track_clicks       boolean NOT NULL DEFAULT true,
    status             campaign_status NOT NULL DEFAULT 'draft',
    scheduled_at       timestamptz,
    started_at         timestamptz,
    completed_at       timestamptz,
    fanout_cursor      uuid,
    fanout_done        boolean NOT NULL DEFAULT false,
    recipient_count    integer NOT NULL DEFAULT 0,
    sent_count         integer NOT NULL DEFAULT 0,
    delivered_count    integer NOT NULL DEFAULT 0,
    bounced_count      integer NOT NULL DEFAULT 0,
    complained_count   integer NOT NULL DEFAULT 0,
    opened_count       integer NOT NULL DEFAULT 0,
    clicked_count      integer NOT NULL DEFAULT 0,
    unsubscribed_count integer NOT NULL DEFAULT 0,
    failed_count       integer NOT NULL DEFAULT 0,
    last_error         text,
    created_by         uuid REFERENCES principal(id) ON DELETE SET NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    UNIQUE (id, business_id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business(id, tenant_root_id),
    FOREIGN KEY (list_id, tenant_root_id) REFERENCES mailing_list(id, tenant_root_id),
    FOREIGN KEY (profile_id, tenant_root_id) REFERENCES mailing_sending_profile(id, tenant_root_id)
);

CREATE TABLE mailing_delivery (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id         uuid NOT NULL,
    tenant_root_id      uuid NOT NULL,
    source_kind         mailing_delivery_source NOT NULL,
    source_id           uuid NOT NULL,
    campaign_id         uuid,
    template_id         uuid,
    subscriber_id       uuid NOT NULL,
    email               citext NOT NULL,
    status              mailing_delivery_status NOT NULL DEFAULT 'queued',
    attempts            integer NOT NULL DEFAULT 0,
    claim_generation    integer NOT NULL DEFAULT 0,
    not_before          timestamptz NOT NULL DEFAULT now(),
    lease_until         timestamptz,
    message_id          text NOT NULL UNIQUE,
    provider_message_id text,
    opened_at           timestamptz,
    first_clicked_at    timestamptz,
    last_error          text,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    UNIQUE (id, business_id, tenant_root_id),
    UNIQUE (source_kind, source_id, subscriber_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business(id, tenant_root_id),
    FOREIGN KEY (campaign_id, tenant_root_id) REFERENCES campaign(id, tenant_root_id) ON DELETE CASCADE,
    FOREIGN KEY (template_id, tenant_root_id) REFERENCES mailing_template(id, tenant_root_id),
    FOREIGN KEY (subscriber_id, tenant_root_id) REFERENCES list_subscriber(id, tenant_root_id),
    CHECK (
        (source_kind = 'campaign' AND campaign_id IS NOT NULL AND template_id IS NULL)
        OR (source_kind = 'automation' AND campaign_id IS NULL AND template_id IS NOT NULL)
    ),
    CHECK (attempts >= 0),
    CHECK (claim_generation >= 0)
);

CREATE TABLE mailing_campaign_rollup_queue (
    campaign_id    uuid PRIMARY KEY,
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    changed_at     timestamptz NOT NULL DEFAULT now(),
    claim_token    uuid,
    lease_until    timestamptz,
    UNIQUE (campaign_id, business_id, tenant_root_id),
    FOREIGN KEY (campaign_id, business_id, tenant_root_id)
        REFERENCES campaign (id, business_id, tenant_root_id) ON DELETE CASCADE,
    CHECK (
        (claim_token IS NULL AND lease_until IS NULL)
        OR (claim_token IS NOT NULL AND lease_until IS NOT NULL)
    )
);


CREATE TABLE mailing_tracking_event (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id      uuid NOT NULL,
    tenant_root_id   uuid NOT NULL,
    campaign_id      uuid,
    delivery_id      uuid,
    subscriber_id    uuid,
    kind             mailing_track_kind NOT NULL,
    url              text,
    ip               inet,
    user_agent       text,
    provider_payload jsonb,
    occurred_at      timestamptz NOT NULL DEFAULT now(),
    created_at       timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business(id, tenant_root_id),
    FOREIGN KEY (campaign_id, tenant_root_id) REFERENCES campaign(id, tenant_root_id) ON DELETE CASCADE,
    FOREIGN KEY (delivery_id, tenant_root_id) REFERENCES mailing_delivery(id, tenant_root_id) ON DELETE CASCADE,
    FOREIGN KEY (subscriber_id, tenant_root_id) REFERENCES list_subscriber(id, tenant_root_id)
);

CREATE TABLE mailing_provider_webhook_delivery (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id       uuid NOT NULL,
    tenant_root_id    uuid NOT NULL,
    profile_id        uuid NOT NULL,
    provider          text NOT NULL,
    external_event_id text NOT NULL,
    received_at       timestamptz NOT NULL DEFAULT now(),
    envelope_payload  jsonb NOT NULL,
    normalized_events jsonb NOT NULL,
    processing_status text NOT NULL DEFAULT 'pending',
    expires_at        timestamptz NOT NULL,
    applied_at        timestamptz,
    UNIQUE (id, tenant_root_id),
    UNIQUE (profile_id, external_event_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business(id, tenant_root_id),
    FOREIGN KEY (profile_id, tenant_root_id) REFERENCES mailing_sending_profile(id, tenant_root_id) ON DELETE CASCADE,
    CHECK (provider IN ('resend', 'ses')),
    CHECK (
        jsonb_typeof(envelope_payload) = 'object'
        AND octet_length(envelope_payload::text) <= 262144
    ),
    CHECK (
        jsonb_typeof(normalized_events) = 'array'
        AND jsonb_array_length(normalized_events) <= 50
        AND octet_length(normalized_events::text) <= 65536
    ),
    CHECK (
        (processing_status = 'pending' AND applied_at IS NULL)
        OR (processing_status = 'applied' AND applied_at IS NOT NULL)
    )
);
CREATE INDEX mailing_provider_webhook_pending_idx
    ON mailing_provider_webhook_delivery (profile_id, expires_at, received_at, id)
    WHERE processing_status = 'pending';
CREATE INDEX mailing_provider_webhook_expiry_idx
    ON mailing_provider_webhook_delivery (profile_id, expires_at, id);
CREATE INDEX mailing_provider_webhook_pending_correlation_idx
    ON mailing_provider_webhook_delivery
    USING gin (normalized_events jsonb_path_ops)
    WHERE processing_status = 'pending';

-- Branching drip automations (Spec 014, migrations 0128-0129).
CREATE TYPE automation_status AS ENUM ('draft', 'active', 'paused', 'archived');
CREATE TYPE automation_version_status AS ENUM ('draft', 'active', 'superseded');
CREATE TYPE automation_enrollment_status AS ENUM ('active', 'completed', 'exited', 'errored');
CREATE TYPE automation_step_outcome AS ENUM (
    'entered', 'waiting', 'advanced', 'sent', 'branch_yes', 'branch_no', 'exited', 'error'
);

CREATE TABLE automation (
    id                      uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id             uuid NOT NULL,
    tenant_root_id          uuid NOT NULL,
    name                    text NOT NULL,
    description             text,
    status                  automation_status NOT NULL DEFAULT 'draft',
    allow_reenroll          boolean NOT NULL DEFAULT false,
    active_version_id       uuid,
    draft_version_id        uuid,
    created_by_principal_id uuid REFERENCES principal(id) ON DELETE SET NULL,
    created_at              timestamptz NOT NULL DEFAULT now(),
    updated_at              timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    UNIQUE (id, business_id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business(id, tenant_root_id),
    CHECK (char_length(btrim(name)) BETWEEN 1 AND 200),
    CHECK (active_version_id IS NULL OR active_version_id <> draft_version_id)
);

CREATE TABLE automation_version (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    automation_id  uuid NOT NULL,
    number         integer NOT NULL,
    status         automation_version_status NOT NULL DEFAULT 'draft',
    graph          jsonb NOT NULL DEFAULT '{"nodes":[],"edges":[]}'::jsonb,
    trigger_kind   text,
    trigger_ref    text,
    activated_at   timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    content_snapshot jsonb,
    UNIQUE (id, tenant_root_id),
    UNIQUE (id, business_id, tenant_root_id),
    UNIQUE (id, automation_id, business_id, tenant_root_id),
    UNIQUE (automation_id, number),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business(id, tenant_root_id),
    FOREIGN KEY (automation_id, business_id, tenant_root_id)
        REFERENCES automation(id, business_id, tenant_root_id) ON DELETE CASCADE,
    CHECK (number > 0),
    CHECK (
        jsonb_typeof(graph) = 'object'
        AND jsonb_typeof(graph->'nodes') = 'array'
        AND jsonb_typeof(graph->'edges') = 'array'
    )
);

ALTER TABLE automation
    ADD FOREIGN KEY (active_version_id, id, business_id, tenant_root_id)
        REFERENCES automation_version(id, automation_id, business_id, tenant_root_id),
    ADD FOREIGN KEY (draft_version_id, id, business_id, tenant_root_id)
        REFERENCES automation_version(id, automation_id, business_id, tenant_root_id);

CREATE TABLE automation_enrollment (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id      uuid NOT NULL,
    tenant_root_id   uuid NOT NULL,
    automation_id    uuid NOT NULL,
    version_id       uuid NOT NULL,
    subscriber_id    uuid NOT NULL,
    status           automation_enrollment_status NOT NULL DEFAULT 'active',
    current_node_id  text,
    wake_at          timestamptz,
    lease_expires_at timestamptz,
    claim_generation integer NOT NULL DEFAULT 0,
    node_attempts    integer NOT NULL DEFAULT 0,
    last_error       text,
    exit_reason      text,
    source_event_id  uuid,
    enrolled_at      timestamptz NOT NULL DEFAULT now(),
    finished_at      timestamptz,
    updated_at       timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    UNIQUE (id, business_id, tenant_root_id),
    UNIQUE (id, version_id, business_id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business(id, tenant_root_id),
    FOREIGN KEY (automation_id, business_id, tenant_root_id)
        REFERENCES automation(id, business_id, tenant_root_id) ON DELETE CASCADE,
    FOREIGN KEY (version_id, automation_id, business_id, tenant_root_id)
        REFERENCES automation_version(id, automation_id, business_id, tenant_root_id),
    FOREIGN KEY (subscriber_id, business_id, tenant_root_id)
        REFERENCES list_subscriber(id, business_id, tenant_root_id),
    CHECK (node_attempts >= 0),
    CHECK (claim_generation >= 0),
    CHECK (current_node_id IS NULL OR current_node_id ~ '^[a-z0-9_-]{1,64}$'),
    CHECK (
        (status = 'active' AND finished_at IS NULL)
        OR (status <> 'active' AND finished_at IS NOT NULL)
    )
);

CREATE TABLE automation_enrollment_step (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    enrollment_id  uuid NOT NULL,
    version_id     uuid NOT NULL,
    node_id        text NOT NULL,
    node_kind      text NOT NULL,
    attempt        integer NOT NULL DEFAULT 1,
    entered_at     timestamptz NOT NULL DEFAULT now(),
    completed_at   timestamptz,
    outcome        automation_step_outcome NOT NULL DEFAULT 'entered',
    delivery_id    uuid,
    detail         jsonb NOT NULL DEFAULT '{}',
    UNIQUE (id, tenant_root_id),
    UNIQUE (enrollment_id, node_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business(id, tenant_root_id),
    FOREIGN KEY (enrollment_id, version_id, business_id, tenant_root_id)
        REFERENCES automation_enrollment(id, version_id, business_id, tenant_root_id) ON DELETE CASCADE,
    FOREIGN KEY (delivery_id, business_id, tenant_root_id)
        REFERENCES mailing_delivery(id, business_id, tenant_root_id),
    CHECK (node_id ~ '^[a-z0-9_-]{1,64}$'),
    CHECK (attempt > 0)
);

CREATE TABLE automation_event (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     uuid NOT NULL,
    tenant_root_id  uuid NOT NULL,
    name            text NOT NULL,
    email           citext NOT NULL,
    subscriber_id   uuid,
    occurred_at     timestamptz NOT NULL DEFAULT now(),
    properties      jsonb NOT NULL DEFAULT '{}',
    idempotency_key text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    ingress_list_id    uuid,
    ingress_key_id     uuid,
    request_fingerprint bytea,
    UNIQUE (id, tenant_root_id),
    UNIQUE (id, business_id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business(id, tenant_root_id),
    FOREIGN KEY (subscriber_id, business_id, tenant_root_id)
        REFERENCES list_subscriber(id, business_id, tenant_root_id),
    FOREIGN KEY (ingress_list_id, business_id, tenant_root_id)
        REFERENCES mailing_list(id, business_id, tenant_root_id),
    FOREIGN KEY (ingress_key_id, ingress_list_id, business_id, tenant_root_id)
        REFERENCES mailing_list_key(id, list_id, business_id, tenant_root_id)
);

-- Tenant-merge control plane (migration 0113). These tables have no app-role
-- grants in the live schema and are accessed only through raw-pgx calls to
-- SECURITY DEFINER functions, but their structure is mirrored here for sqlc.
CREATE TABLE tenant_merge_manifest (
    table_name        name PRIMARY KEY,
    module            text NOT NULL,
    strategy          text NOT NULL,
    inventory_version integer NOT NULL
);

CREATE TABLE tenant_merge_operation (
    id                       uuid PRIMARY KEY,
    source_root_id           uuid NOT NULL,
    destination_parent_id    uuid NOT NULL,
    destination_root_id      uuid NOT NULL,
    actor_principal_id       uuid NOT NULL,
    idempotency_key          text NOT NULL,
    request_hash             bytea NOT NULL,
    status                   text NOT NULL,
    inventory_version        integer,
    schema_version           bigint,
    schema_hash              text,
    source_generation        text,
    destination_generation   text,
    preflight_generation     text,
    reconciliation_version   integer,
    reconciliation_hash      text,
    reconciliation_plan      jsonb,
    table_metrics            jsonb NOT NULL,
    module_counts            jsonb NOT NULL,
    conflicts                jsonb NOT NULL,
    warnings                 jsonb NOT NULL,
    affected_rows            bigint NOT NULL,
    estimated_bytes          bigint NOT NULL,
    source_businesses        integer,
    resulting_depth          integer,
    attachment_count         bigint NOT NULL,
    attachment_bytes         bigint NOT NULL,
    preflight_completed_at   timestamptz,
    ready_at                 timestamptz,
    created_at               timestamptz NOT NULL,
    updated_at               timestamptz NOT NULL,
    UNIQUE (actor_principal_id, idempotency_key)
);

CREATE TABLE tenant_merge_operation_event (
    id                 bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    operation_id       uuid NOT NULL REFERENCES tenant_merge_operation(id) ON DELETE CASCADE,
    actor_principal_id uuid NOT NULL,
    from_status        text,
    to_status          text NOT NULL,
    event              text NOT NULL,
    metadata           jsonb NOT NULL,
    created_at         timestamptz NOT NULL
);

-- Operator-only V1 envelope published by migration 0118. Runtime preflight
-- enforcement uses raw SQL functions/triggers, so sqlc has no queries for it.
CREATE TABLE tenant_merge_capacity_policy (
    singleton                    boolean PRIMARY KEY DEFAULT true,
    max_source_businesses        bigint NOT NULL,
    max_resulting_depth          bigint NOT NULL,
    max_relational_rows          bigint NOT NULL,
    max_relational_bytes         bigint NOT NULL,
    max_attachment_objects       bigint NOT NULL,
    max_attachment_bytes         bigint NOT NULL,
    max_lock_wait_ms             bigint NOT NULL,
    max_cutover_statement_ms     bigint NOT NULL,
    release_gate_p95_ms          bigint NOT NULL,
    created_at                   timestamptz NOT NULL DEFAULT now()
);

-- Exact mailing consent reporting history (migration 0137).
CREATE TABLE mailing_reporting_state (
    singleton boolean PRIMARY KEY DEFAULT true,
    history_started_at timestamptz NOT NULL,
    identity_key bytea NOT NULL
);

CREATE TABLE mailing_reporting_business (
    business_id uuid PRIMARY KEY,
    tenant_root_id uuid NOT NULL,
    history_started_at timestamptz NOT NULL,
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business(id, tenant_root_id) ON DELETE CASCADE
);

CREATE TABLE mailing_reporting_membership (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    business_id uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    list_id uuid NOT NULL,
    identity_fingerprint bytea NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz,
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business(id, tenant_root_id) ON DELETE CASCADE
);

CREATE TABLE mailing_reporting_list (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    business_id uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    list_id uuid NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz,
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business(id, tenant_root_id) ON DELETE CASCADE
);

CREATE TABLE mailing_brand (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id       uuid NOT NULL,
    tenant_root_id    uuid NOT NULL,
    name              text NOT NULL,
    logo_blob_key     text,
    logo_content_type text,
    logo_sha256       bytea,
    logo_width        integer NOT NULL DEFAULT 160,
    color_background  text NOT NULL DEFAULT '#f4f6f8',
    color_surface     text NOT NULL DEFAULT '#ffffff',
    color_text        text NOT NULL DEFAULT '#17212b',
    color_accent      text NOT NULL DEFAULT '#1769aa',
    color_header_bg   text NOT NULL DEFAULT '#ffffff',
    color_header_text text NOT NULL DEFAULT '#17212b',
    font_stack        text NOT NULL DEFAULT 'system',
    footer_markdown   text NOT NULL DEFAULT '',
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    UNIQUE (business_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id)
);

CREATE SEQUENCE work_task_rev_seq;

CREATE TABLE work_project (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    slug           text NOT NULL,
    name           text NOT NULL,
    key_prefix     text NOT NULL,
    created_by     uuid,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, tenant_root_id),
    UNIQUE (business_id, slug),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id)
);

CREATE TABLE work_task (
    id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id          uuid NOT NULL,
    tenant_root_id       uuid NOT NULL,
    project_id           uuid NOT NULL,
    key                  text NOT NULL,
    title                text NOT NULL,
    description          text NOT NULL DEFAULT '',
    notes                text NOT NULL DEFAULT '',
    lane                 text NOT NULL DEFAULT 'agent',
    status               text NOT NULL DEFAULT 'todo',
    priority             smallint NOT NULL DEFAULT 2,
    type                 text NOT NULL DEFAULT 'task',
    assignee             text NOT NULL DEFAULT '',
    labels               text[] NOT NULL DEFAULT '{}',
    blocked_by           text[] NOT NULL DEFAULT '{}',
    rev                  bigint NOT NULL,
    created_by_principal uuid,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    closed_at            timestamptz,
    UNIQUE (id, tenant_root_id),
    UNIQUE (project_id, key),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (project_id, tenant_root_id) REFERENCES work_project (id, tenant_root_id) ON DELETE CASCADE
);

CREATE TABLE work_token (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    project_id     uuid NOT NULL,
    name           text NOT NULL,
    token_hash     text NOT NULL UNIQUE,
    token_prefix   text NOT NULL,
    principal_id   uuid NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    last_used_at   timestamptz,
    revoked_at     timestamptz,
    UNIQUE (id, tenant_root_id),
    FOREIGN KEY (business_id, tenant_root_id) REFERENCES business (id, tenant_root_id),
    FOREIGN KEY (project_id, tenant_root_id) REFERENCES work_project (id, tenant_root_id) ON DELETE CASCADE
);

-- Customer portal ownership and server-only credentials.
CREATE TABLE support_portal_key (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), business_id uuid NOT NULL, tenant_root_id uuid NOT NULL,
 creator_principal_id uuid NOT NULL REFERENCES principal(id), label text NOT NULL CHECK(length(label) BETWEEN 1 AND 100 AND octet_length(label)<=400 AND label !~ '[[:cntrl:]]'),
 token_hash bytea NOT NULL UNIQUE CHECK(octet_length(token_hash)=32),
 created_at timestamptz NOT NULL DEFAULT now(), expires_at timestamptz NOT NULL, revoked_at timestamptz,
 identity_namespace text NOT NULL DEFAULT 'tph' CHECK (identity_namespace COLLATE "C" ~ '^[a-z][a-z0-9-]{0,31}$'),
 UNIQUE(id,business_id,tenant_root_id),
 CONSTRAINT portal_key_business_fk FOREIGN KEY(business_id,tenant_root_id) REFERENCES business(id,tenant_root_id) DEFERRABLE INITIALLY IMMEDIATE,
 CHECK(expires_at > created_at AND expires_at <= created_at + interval '366 days')
);
CREATE TABLE support_portal_contact (
 business_id uuid NOT NULL, tenant_root_id uuid NOT NULL, external_id text NOT NULL
 CHECK (CASE WHEN split_part(external_id, ':', 1) = 'tph'
   THEN external_id COLLATE "C" ~ '^tph:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
   ELSE external_id COLLATE "C" ~ '^[a-z][a-z0-9-]{0,31}:[A-Za-z0-9._~-]{1,128}$' END),
 display_name text NOT NULL CHECK(length(display_name)<=100 AND octet_length(display_name)<=400 AND display_name !~ '[[:cntrl:]]'),
 verified_email text, requester_id uuid,
 pending_email text, challenge_hash bytea, challenge_nonce uuid, challenge_key_id uuid,
 challenge_expires_at timestamptz, attempts integer NOT NULL DEFAULT 0 CHECK(attempts BETWEEN 0 AND 6),
 send_nonce uuid, last_sent_at timestamptz, send_times timestamptz[] NOT NULL DEFAULT '{}' CHECK(cardinality(send_times)<=5),
 PRIMARY KEY(business_id,external_id), UNIQUE(business_id,tenant_root_id,external_id),
 CONSTRAINT portal_contact_business_fk FOREIGN KEY(business_id,tenant_root_id) REFERENCES business(id,tenant_root_id) DEFERRABLE INITIALLY IMMEDIATE,
 CONSTRAINT portal_contact_requester_fk FOREIGN KEY(requester_id,tenant_root_id) REFERENCES requester(id,tenant_root_id) DEFERRABLE INITIALLY IMMEDIATE,
 CONSTRAINT portal_contact_key_fk FOREIGN KEY(challenge_key_id,business_id,tenant_root_id) REFERENCES support_portal_key(id,business_id,tenant_root_id) DEFERRABLE INITIALLY IMMEDIATE,
 CHECK((verified_email IS NULL)=(requester_id IS NULL)),
 CHECK(verified_email IS NULL OR octet_length(verified_email)<=254),
 CHECK(pending_email IS NULL OR octet_length(pending_email)<=254)
);
CREATE TABLE support_portal_ticket (
 ticket_id uuid PRIMARY KEY, business_id uuid NOT NULL, tenant_root_id uuid NOT NULL, external_id text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(ticket_id,business_id,tenant_root_id),
 CONSTRAINT portal_ticket_native_fk FOREIGN KEY(ticket_id,tenant_root_id) REFERENCES ticket(id,tenant_root_id) DEFERRABLE INITIALLY IMMEDIATE,
 CONSTRAINT portal_ticket_contact_fk FOREIGN KEY(business_id,tenant_root_id,external_id) REFERENCES support_portal_contact(business_id,tenant_root_id,external_id) DEFERRABLE INITIALLY IMMEDIATE,
 CONSTRAINT portal_ticket_business_fk FOREIGN KEY(business_id,tenant_root_id) REFERENCES business(id,tenant_root_id) DEFERRABLE INITIALLY IMMEDIATE
);
CREATE TABLE support_portal_request (
 business_id uuid NOT NULL, tenant_root_id uuid NOT NULL, external_id text NOT NULL, request_id uuid NOT NULL,
 body_hash bytea NOT NULL CHECK(octet_length(body_hash)=32), ticket_id uuid NOT NULL, message_id uuid NOT NULL,
 PRIMARY KEY(business_id,external_id,request_id),
 CONSTRAINT portal_request_contact_fk FOREIGN KEY(business_id,tenant_root_id,external_id) REFERENCES support_portal_contact(business_id,tenant_root_id,external_id) DEFERRABLE INITIALLY IMMEDIATE,
 CONSTRAINT portal_request_ticket_fk FOREIGN KEY(ticket_id,business_id,tenant_root_id) REFERENCES support_portal_ticket(ticket_id,business_id,tenant_root_id) DEFERRABLE INITIALLY IMMEDIATE,
 CONSTRAINT portal_request_message_fk FOREIGN KEY(message_id,tenant_root_id) REFERENCES ticket_message(id,tenant_root_id) DEFERRABLE INITIALLY IMMEDIATE
);

-- sqlc shape of the read-only, owner-executed security-barrier view in 0149.
-- This is not a writable relation at runtime; requester RLS remains unchanged.
CREATE TABLE ticket_requester_context (
    ticket_id uuid NOT NULL,
    id uuid NOT NULL,
    business_id uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    email citext NOT NULL,
    display_name text,
    contact_id uuid,
    first_seen_at timestamptz NOT NULL,
    last_seen_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);

-- 0155: business-scoped custom portal hostnames.
CREATE TABLE portal_domain (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    hostname       citext NOT NULL,
    verify_token   text NOT NULL,
    verified_at    timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (business_id, hostname),
    CONSTRAINT portal_domain_business_fk FOREIGN KEY (business_id, tenant_root_id)
        REFERENCES business (id, tenant_root_id) DEFERRABLE INITIALLY IMMEDIATE
);
CREATE UNIQUE INDEX portal_domain_verified_uq ON portal_domain (hostname) WHERE verified_at IS NOT NULL;

CREATE FUNCTION portal_domain_resolve(p_hostname citext) RETURNS TABLE (business_id uuid) LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT d.business_id FROM portal_domain d
    WHERE d.hostname = p_hostname AND d.verified_at IS NOT NULL LIMIT 1;
$$;
CREATE FUNCTION portal_domain_primary(p_business_id uuid) RETURNS TABLE (hostname citext) LANGUAGE sql STABLE SECURITY DEFINER AS $$
    SELECT d.hostname FROM portal_domain d
    WHERE d.business_id = p_business_id AND d.verified_at IS NOT NULL
    ORDER BY d.verified_at, d.id LIMIT 1;
$$;

-- Ownership, SES verification, receiving, and reply transport are independent.
ALTER TABLE email_domain
    ADD COLUMN support_provider text NOT NULL DEFAULT 'legacy'
        CHECK (support_provider IN ('legacy','ses','managed_ses')),
    ADD COLUMN ses_region text,
    ADD COLUMN ses_dkim_tokens text[],
    ADD COLUMN ses_dkim_zone text,
    ADD COLUMN ses_ready_at timestamptz,
    ADD COLUMN ses_receiving_at timestamptz;
ALTER TABLE mailing_sending_profile
    ADD COLUMN managed_ses boolean NOT NULL DEFAULT false;
ALTER TABLE ticket_message ADD COLUMN ses_message_id text;

CREATE TABLE managed_ses_topic (
    arn text PRIMARY KEY,
    confirmed boolean NOT NULL,
    changed_at timestamptz NOT NULL
);

CREATE TABLE managed_ses_budget (
    scope text PRIMARY KEY,
    window_start timestamptz NOT NULL,
    used integer NOT NULL
);
