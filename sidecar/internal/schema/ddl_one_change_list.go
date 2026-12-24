package schema

// Keep the provider lifecycle and the six old approval proofs readable by 2.7.
// Identifiers on the view are namespaced. In particular a provider command
// has no queue id, is not SQL, and must never enter the executor's claim path.
const ddlOneChangeList = `
ALTER TABLE sage.action_queue
 ADD COLUMN IF NOT EXISTS payload jsonb NOT NULL DEFAULT '{}'::jsonb,
 ADD COLUMN IF NOT EXISTS origin_ref text;
DO $setup$
BEGIN
 IF NOT EXISTS (SELECT FROM pg_constraint WHERE conrelid='sage.action_queue'::regclass
     AND conname='action_queue_payload_size') THEN
  ALTER TABLE sage.action_queue ADD CONSTRAINT action_queue_payload_size
   CHECK (octet_length(payload::text) <= 65536) NOT VALID;
 END IF;
 IF to_regclass('sage.open_changes') IS NULL THEN
  CREATE VIEW sage.open_changes AS
   SELECT 'queue:'||q.id::text AS origin_ref,q.id AS queue_id,q.action_type,
          q.status,q.proposed_at
   FROM sage.action_queue q WHERE q.status IN ('pending','approved','scheduled')
   AND (q.status='approved' OR q.expires_at IS NULL OR q.expires_at>now())
   UNION ALL
   SELECT 'managed_change:'||m.id::text,NULL::integer,'managed_parameter',m.status,m.created_at
   FROM sage.managed_change_proposals m WHERE m.status IN ('pending','approved');
 END IF;
END $setup$;
CREATE OR REPLACE FUNCTION sage.record_change_origin() RETURNS trigger
 LANGUAGE plpgsql SET search_path=pg_catalog AS $function$
DECLARE
 src text;
 carrier text;
 summary text;
BEGIN
 IF NEW.finding_id IS NULL THEN RETURN NEW; END IF;
 SELECT category,object_identifier,left(title,1000) INTO src,carrier,summary
 FROM sage.findings WHERE id=NEW.finding_id AND category IN
 ('plan_proposal','autonomy_handoff','pressure_job','sre_action','sre_maintenance','agent_ask');
 IF NOT FOUND THEN RETURN NEW; END IF;
 IF NEW.origin_ref IS NULL THEN
  NEW.origin_ref:=src||':'||NEW.finding_id::text;
  NEW.payload:=jsonb_build_object('category',src,'object_key',left(carrier,4096),'title',summary);
 END IF;
 IF NEW.status IN ('executed','expired','rejected','superseded','cancelled')
  AND NOT EXISTS (SELECT FROM sage.action_queue q WHERE q.finding_id=NEW.finding_id
   AND q.id<>NEW.id AND q.status IN ('pending','approved','scheduled','indeterminate','failed'))
 THEN
  UPDATE sage.findings SET status='resolved',resolved_at=clock_timestamp()
   WHERE id=NEW.finding_id AND category=src AND status='open';
 END IF;
 RETURN NEW;
END $function$;
DO $setup$
BEGIN
 IF NOT EXISTS (SELECT FROM pg_trigger WHERE tgrelid='sage.action_queue'::regclass
     AND tgname='record_change_origin') THEN
  CREATE TRIGGER record_change_origin BEFORE INSERT OR UPDATE OF status,finding_id
    ON sage.action_queue FOR EACH ROW EXECUTE FUNCTION sage.record_change_origin();
  UPDATE sage.action_queue q SET status=q.status FROM sage.findings f
   WHERE q.finding_id=f.id AND q.origin_ref IS NULL AND f.status='open'
   AND f.category IN
    ('plan_proposal','autonomy_handoff','pressure_job','sre_action','sre_maintenance','agent_ask')
   AND q.status IN ('pending','approved','scheduled');
 END IF;
END $setup$;`

const ddlValidateChangePayload = `
DO $verify$
BEGIN
 IF EXISTS (SELECT FROM pg_constraint WHERE conrelid='sage.action_queue'::regclass
     AND conname='action_queue_payload_size' AND NOT convalidated) THEN
  ALTER TABLE sage.action_queue VALIDATE CONSTRAINT action_queue_payload_size;
 END IF;
END $verify$;`
