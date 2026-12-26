-- Historical rows remain readable. Audit evidence must not cascade with business data.
ALTER TABLE audit_log
    ADD COLUMN category text NOT NULL DEFAULT '历史',
    ADD COLUMN actor_name text NOT NULL DEFAULT '',
    ADD COLUMN actor_role text NOT NULL DEFAULT '',
    ADD COLUMN race_id bigint,
    ADD COLUMN track_id bigint,
    ADD COLUMN team_id bigint,
    ADD COLUMN submission_id bigint,
    ADD COLUMN before_state jsonb,
    ADD COLUMN after_state jsonb,
    ALTER COLUMN created_at SET DEFAULT clock_timestamp();

CREATE INDEX audit_actor ON audit_log(actor,id DESC);
CREATE INDEX audit_category ON audit_log(category,id DESC);
CREATE INDEX audit_team ON audit_log(team_id,id DESC) WHERE team_id IS NOT NULL;
CREATE INDEX audit_submission ON audit_log(submission_id,id DESC) WHERE submission_id IS NOT NULL;

CREATE FUNCTION protect_audit_history() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'Audit history is append-only';
END
$$;
CREATE TRIGGER audit_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION protect_audit_history();
