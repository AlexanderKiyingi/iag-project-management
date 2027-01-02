-- Project updates, equipment/vehicle and document requests, and the stored
-- approval chains those requests walk. Additive and re-runnable.

-- Numbers made by the service: one row per workspace and series (EQ-2027).
CREATE TABLE IF NOT EXISTS pm_counters (
    workspace_id UUID NOT NULL,
    series       TEXT NOT NULL,
    n            INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (workspace_id, series)
);

-- A progress report on one activity. Posting sets the activity's progress;
-- superseding keeps the row and says which later update replaced it.
CREATE TABLE IF NOT EXISTS pm_project_updates (
    id                TEXT NOT NULL,
    workspace_id      UUID NOT NULL,
    project_id        TEXT NOT NULL DEFAULT '',
    phase_id          TEXT NOT NULL DEFAULT '',
    activity_id       TEXT NOT NULL DEFAULT '',
    progress_percent  INTEGER NOT NULL DEFAULT 0 CHECK (progress_percent BETWEEN 0 AND 100),
    previous_progress INTEGER,
    update_date       TEXT NOT NULL DEFAULT '',
    updated_by        TEXT NOT NULL DEFAULT '',
    description       TEXT NOT NULL DEFAULT '',
    attachments       TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL DEFAULT 'Draft' CHECK (status IN ('Draft', 'Posted', 'Superseded')),
    posted_by         TEXT NOT NULL DEFAULT '',
    posted_at         TIMESTAMPTZ,
    superseded_by     TEXT NOT NULL DEFAULT '',
    superseded_at     TIMESTAMPTZ,
    superseded_note   TEXT NOT NULL DEFAULT '',
    created_by        TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, id)
);

CREATE INDEX IF NOT EXISTS pm_project_updates_ws_idx ON pm_project_updates (workspace_id, created_at DESC);
CREATE INDEX IF NOT EXISTS pm_project_updates_activity_idx ON pm_project_updates (workspace_id, activity_id, status);

-- Equipment/vehicle requests (kind 'equipment') and document requests
-- (kind 'document'). `walk` is the approval chain's state for the request.
CREATE TABLE IF NOT EXISTS pm_desk_requests (
    id                 TEXT NOT NULL,
    workspace_id       UUID NOT NULL,
    kind               TEXT NOT NULL CHECK (kind IN ('equipment', 'document')),
    request_date       TEXT NOT NULL DEFAULT '',
    project            TEXT NOT NULL DEFAULT '',
    phase              TEXT NOT NULL DEFAULT '',
    requested_by       TEXT NOT NULL DEFAULT '',
    request_type       TEXT NOT NULL DEFAULT '',
    document_type      TEXT NOT NULL DEFAULT '',
    description        TEXT NOT NULL DEFAULT '',
    needed_by          TEXT NOT NULL DEFAULT '',
    return_date        TEXT NOT NULL DEFAULT '',
    notes              TEXT NOT NULL DEFAULT '',
    attachments        TEXT NOT NULL DEFAULT '',
    status             TEXT NOT NULL DEFAULT 'Draft',
    amendment_reason   TEXT NOT NULL DEFAULT '',
    amended_by         TEXT NOT NULL DEFAULT '',
    amended_at         TIMESTAMPTZ,
    amended_return_to  TEXT NOT NULL DEFAULT '',
    rejection_reason   TEXT NOT NULL DEFAULT '',
    rejected_by        TEXT NOT NULL DEFAULT '',
    rejected_at        TIMESTAMPTZ,
    fleet_request_id   TEXT NOT NULL DEFAULT '',
    sent_to_fleet_by   TEXT NOT NULL DEFAULT '',
    sent_to_fleet_at   TIMESTAMPTZ,
    walk               JSONB,
    created_by         TEXT NOT NULL DEFAULT '',
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, id)
);

CREATE INDEX IF NOT EXISTS pm_desk_requests_ws_idx ON pm_desk_requests (workspace_id, kind, created_at DESC);

-- Stored approval chains (platform-go approvalchain/chainstore).

CREATE TABLE IF NOT EXISTS approval_chains (
    service                TEXT NOT NULL,
    chain_key              TEXT NOT NULL,
    version                INTEGER NOT NULL CHECK (version > 0),
    status                 TEXT NOT NULL CHECK (status IN ('draft', 'active', 'retired', 'discarded')),
    label                  TEXT NOT NULL DEFAULT '',
    terminal_label         TEXT NOT NULL DEFAULT '',
    allow_auto_approve     BOOLEAN NOT NULL DEFAULT FALSE,
    no_successive_approver BOOLEAN NOT NULL DEFAULT FALSE,
    no_repeat_approver     BOOLEAN NOT NULL DEFAULT FALSE,
    -- Set from the service's code, never through the API: a chain that moves
    -- money needs a second person to confirm any change to it.
    moves_money            BOOLEAN NOT NULL DEFAULT FALSE,
    note                   TEXT NOT NULL DEFAULT '',
    drafted_by             TEXT NOT NULL DEFAULT '',
    drafted_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    confirmed_by           TEXT NOT NULL DEFAULT '',
    confirmed_at           TIMESTAMPTZ,
    PRIMARY KEY (service, chain_key, version)
);

CREATE UNIQUE INDEX IF NOT EXISTS approval_chains_one_active
    ON approval_chains (service, chain_key) WHERE status = 'active';

CREATE UNIQUE INDEX IF NOT EXISTS approval_chains_one_draft
    ON approval_chains (service, chain_key) WHERE status = 'draft';

CREATE TABLE IF NOT EXISTS approval_chain_desks (
    service         TEXT NOT NULL,
    chain_key       TEXT NOT NULL,
    version         INTEGER NOT NULL,
    position        INTEGER NOT NULL,
    desk            TEXT NOT NULL,
    label           TEXT NOT NULL DEFAULT '',
    holder_groups   TEXT[] NOT NULL DEFAULT '{}',
    role_patterns   TEXT[] NOT NULL DEFAULT '{}',
    measure         TEXT NOT NULL DEFAULT '',
    min_value       NUMERIC NOT NULL DEFAULT 0 CHECK (min_value >= 0),
    required_perm   TEXT NOT NULL DEFAULT '',
    action_label    TEXT NOT NULL DEFAULT '',
    status_label    TEXT NOT NULL DEFAULT '',
    scope_by        TEXT NOT NULL DEFAULT '',
    allow_requester BOOLEAN NOT NULL DEFAULT FALSE,
    -- A request may name this desk in its skip list (the PM desk for a request
    -- with no project). Only a desk with no minimum may be skippable.
    skippable       BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (service, chain_key, version, desk),
    UNIQUE (service, chain_key, version, position),
    FOREIGN KEY (service, chain_key, version)
        REFERENCES approval_chains (service, chain_key, version) ON DELETE CASCADE
);

-- Who changed an approval route, when, and who confirmed it.
CREATE TABLE IF NOT EXISTS approval_chain_changes (
    id        BIGSERIAL PRIMARY KEY,
    service   TEXT NOT NULL,
    chain_key TEXT NOT NULL,
    version   INTEGER NOT NULL,
    action    TEXT NOT NULL CHECK (action IN ('seeded', 'drafted', 'confirmed', 'discarded')),
    actor     TEXT NOT NULL DEFAULT '',
    note      TEXT NOT NULL DEFAULT '',
    detail    JSONB NOT NULL DEFAULT '{}'::jsonb,
    at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS approval_chain_changes_chain_idx
    ON approval_chain_changes (service, chain_key, id);
