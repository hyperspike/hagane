-- +goose Up
-- Todos: shared work items in a scope, which agents claim. See
-- docs/decisions/todos.md.
--
-- A todo may cite a problem the code graph computes (a rule violation, an
-- import cycle or a hotspot) by its stable key; there is at most one todo
-- per problem in a scope and repository, so finding the problem again
-- reopens the todo instead of adding another. The evidence column pins the
-- problem's facts when it was found, so a later check can say whether the
-- cited code changed. Titles and bodies are untrusted data, like memories.

CREATE TABLE todos (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id        uuid NOT NULL,
    scope_id      uuid NOT NULL,
    title         text NOT NULL CHECK (length(title) BETWEEN 1 AND 200 AND title !~ '[[:cntrl:]]'),
    body          text NOT NULL DEFAULT '' CHECK (length(body) <= 16384),
    status        text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'claimed', 'done')),
    -- Optimistic concurrency: every change adds one (todos_guard).
    revision      integer NOT NULL DEFAULT 1 CHECK (revision >= 1),
    -- Set by the server from verified credentials (the insert policy pins
    -- them to cb_principal() and cb_agent()).
    created_by    uuid NOT NULL REFERENCES principals (id),
    created_agent uuid REFERENCES agents (id),
    claimed_by    uuid REFERENCES principals (id),
    claimed_agent uuid REFERENCES agents (id),
    claimed_at    timestamptz,
    completed_by  uuid REFERENCES principals (id),
    completed_at  timestamptz,
    resolution    text NOT NULL DEFAULT '' CHECK (length(resolution) <= 2000),
    -- The cited problem, when there is one: its kind and key, and the
    -- repository, branch and commit of the graph it was found in.
    source_kind   text CHECK (source_kind IN ('rule', 'cycle', 'hotspot')),
    source_key    text CHECK (length(source_key) BETWEEN 1 AND 4096),
    repo          text CHECK (length(repo) BETWEEN 1 AND 512),
    ref           text CHECK (length(ref) BETWEEN 1 AND 512),
    found_commit  text CHECK (found_commit ~ '^[0-9a-f]{7,64}$'),
    evidence      jsonb NOT NULL DEFAULT '{}'::jsonb
                  CHECK (jsonb_typeof(evidence) = 'object' AND octet_length(evidence::text) <= 65536),
    attribution   jsonb NOT NULL DEFAULT '{}'::jsonb
                  CHECK (jsonb_typeof(attribution) = 'object' AND octet_length(attribution::text) <= 16384),
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    CHECK ((status = 'claimed') = (claimed_by IS NOT NULL)),
    CHECK ((claimed_by IS NULL) = (claimed_at IS NULL)),
    CHECK (claimed_agent IS NULL OR claimed_by IS NOT NULL),
    CHECK ((status = 'done') = (completed_at IS NOT NULL)),
    CHECK ((completed_by IS NULL) = (completed_at IS NULL)),
    CHECK ((source_kind IS NULL) = (source_key IS NULL)),
    CHECK ((source_kind IS NULL) = (repo IS NULL)),
    CHECK ((source_kind IS NULL) = (found_commit IS NULL)),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
-- One todo per problem: finding it again reopens this one.
CREATE UNIQUE INDEX todos_source_idx ON todos (scope_id, repo, source_kind, source_key) WHERE source_key IS NOT NULL;
CREATE INDEX todos_scope_idx ON todos (scope_id, status, created_at, id);
CREATE INDEX todos_claimed_idx ON todos (claimed_by, status) WHERE claimed_by IS NOT NULL;

-- What a change may touch. Identity, creator and source never change; the
-- revision goes up by one; a claim or completion names the caller.
-- +goose StatementBegin
CREATE FUNCTION cb_todos_guard() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF NEW.id <> OLD.id OR NEW.org_id <> OLD.org_id OR NEW.scope_id <> OLD.scope_id
       OR NEW.created_by <> OLD.created_by OR NEW.created_agent IS DISTINCT FROM OLD.created_agent
       OR NEW.created_at <> OLD.created_at
       OR NEW.source_kind IS DISTINCT FROM OLD.source_kind OR NEW.source_key IS DISTINCT FROM OLD.source_key
       OR NEW.repo IS DISTINCT FROM OLD.repo THEN
        RAISE EXCEPTION 'todo identity and source cannot change' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF NEW.revision <> OLD.revision + 1 THEN
        RAISE EXCEPTION 'a todo change must add one to its revision' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF NEW.claimed_by IS NOT NULL AND (NEW.claimed_by IS DISTINCT FROM OLD.claimed_by
                                       OR NEW.claimed_agent IS DISTINCT FROM OLD.claimed_agent
                                       OR NEW.claimed_at IS DISTINCT FROM OLD.claimed_at)
       AND (NEW.claimed_by IS DISTINCT FROM public.cb_principal() OR NEW.claimed_agent IS DISTINCT FROM public.cb_agent()) THEN
        RAISE EXCEPTION 'a todo can only be claimed by the caller' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF NEW.completed_by IS NOT NULL AND NEW.completed_by IS DISTINCT FROM OLD.completed_by
       AND NEW.completed_by IS DISTINCT FROM public.cb_principal() THEN
        RAISE EXCEPTION 'a todo can only be completed by the caller' USING ERRCODE = 'insufficient_privilege';
    END IF;
    NEW.updated_at := now();
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_todos_guard() FROM PUBLIC;
CREATE TRIGGER todos_guard BEFORE UPDATE ON todos
    FOR EACH ROW EXECUTE FUNCTION cb_todos_guard();

------------------------------------------------------------------------------
-- Row-level security
------------------------------------------------------------------------------

ALTER TABLE todos ENABLE ROW LEVEL SECURITY;
ALTER TABLE todos FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON todos TO codeboard_operator USING (true) WITH CHECK (true);

-- Readers of the scope see its todos.
CREATE POLICY app_select ON todos FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 1));
-- Writers create them, as themselves, open and unclaimed.
CREATE POLICY app_insert ON todos FOR INSERT TO codeboard_app
    WITH CHECK (created_by = cb_principal() AND created_agent IS NOT DISTINCT FROM cb_agent()
                AND status = 'open' AND revision = 1 AND claimed_by IS NULL AND completed_by IS NULL
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));
-- Writers change them; a claimed todo only its claimant or a maintainer of
-- the scope, so no one takes over another's claim.
CREATE POLICY app_update ON todos FOR UPDATE TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2)
           AND (claimed_by IS NULL OR claimed_by = cb_principal()
                OR scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 3)))
    WITH CHECK (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));

------------------------------------------------------------------------------
-- Privileges
------------------------------------------------------------------------------
-- No deletes: a todo that is no longer wanted is completed with a
-- resolution saying so.

GRANT SELECT, INSERT ON todos TO codeboard_app;
GRANT UPDATE (title, body, status, revision, claimed_by, claimed_agent, claimed_at, completed_by, completed_at,
              resolution, ref, found_commit, evidence, updated_at) ON todos TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON todos TO codeboard_operator;

-- +goose Down
-- Intentionally irreversible.
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'migration 00057_todos cannot be reversed'; END $$;
-- +goose StatementEnd
