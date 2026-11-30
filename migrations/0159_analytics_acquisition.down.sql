BEGIN;

CREATE OR REPLACE FUNCTION telemetry_move_analytics_client(
    p_source_business_id uuid,
    p_client_id          uuid,
    p_target_business_id uuid
) RETURNS text
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
    c telemetry_client%ROWTYPE;
    target_tenant_root_id uuid;
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM businesses_with_permission(current_principal(), 'telemetry.write')
        WHERE business_id = p_source_business_id
    ) THEN RETURN 'not_found'; END IF;

    SELECT * INTO c FROM telemetry_client
    WHERE id = p_client_id AND business_id = p_source_business_id
      AND kind = 'analytics' AND status = 'active' AND revoked_at IS NULL;
    IF NOT FOUND THEN RETURN 'not_found'; END IF;
    IF p_target_business_id = p_source_business_id THEN RETURN 'conflict'; END IF;

    SELECT b.tenant_root_id INTO target_tenant_root_id
    FROM business b
    WHERE b.id = p_target_business_id AND b.status = 'active'
      AND b.id IN (
          SELECT business_id
          FROM businesses_with_permission(current_principal(), 'telemetry.write')
      );
    IF NOT FOUND THEN RETURN 'not_found'; END IF;

    PERFORM pg_advisory_xact_lock(hashtext('rollup_analytics_daily'));
    PERFORM pg_advisory_xact_lock(hashtext('rollup_analytics_pageviews'));
    PERFORM pg_advisory_xact_lock(hashtext('rollup_analytics_dimensions'));

    SELECT * INTO c FROM telemetry_client
    WHERE id = p_client_id AND business_id = p_source_business_id
      AND kind = 'analytics' AND status = 'active' AND revoked_at IS NULL
    FOR UPDATE;
    IF NOT FOUND THEN RETURN 'not_found'; END IF;

    SET CONSTRAINTS analytics_property_rule_client_fk DEFERRED;

    UPDATE analytics_event SET business_id = p_target_business_id,
        tenant_root_id = target_tenant_root_id
    WHERE client_id = p_client_id AND tenant_root_id = c.tenant_root_id;
    UPDATE analytics_event_daily SET business_id = p_target_business_id,
        tenant_root_id = target_tenant_root_id
    WHERE client_id = p_client_id AND tenant_root_id = c.tenant_root_id;
    UPDATE analytics_daily SET business_id = p_target_business_id,
        tenant_root_id = target_tenant_root_id
    WHERE client_id = p_client_id AND tenant_root_id = c.tenant_root_id;
    UPDATE analytics_page_daily SET business_id = p_target_business_id,
        tenant_root_id = target_tenant_root_id
    WHERE client_id = p_client_id AND tenant_root_id = c.tenant_root_id;
    UPDATE analytics_referrer_daily SET business_id = p_target_business_id,
        tenant_root_id = target_tenant_root_id
    WHERE client_id = p_client_id AND tenant_root_id = c.tenant_root_id;
    UPDATE analytics_dimension_daily SET business_id = p_target_business_id,
        tenant_root_id = target_tenant_root_id
    WHERE client_id = p_client_id AND tenant_root_id = c.tenant_root_id;
    UPDATE analytics_property_rule SET business_id = p_target_business_id,
        tenant_root_id = target_tenant_root_id, updated_at = now()
    WHERE client_id = p_client_id AND tenant_root_id = c.tenant_root_id;
    UPDATE telemetry_client SET business_id = p_target_business_id,
        tenant_root_id = target_tenant_root_id
    WHERE id = p_client_id;

    RETURN 'moved';
END; $$;

DROP FUNCTION prune_analytics_acquisition();
DROP FUNCTION rollup_analytics_acquisition(interval,interval);
DELETE FROM rollup_state WHERE rollup_name IN ('analytics_acquisition', 'analytics_acquisition_coverage');
DELETE FROM tenant_merge_manifest WHERE table_name = 'analytics_acquisition_daily';
DROP TABLE analytics_acquisition_daily;
DROP FUNCTION telemetry_ingest_linked_analytics(text,uuid,text[],timestamptz[],text[],text[],boolean[]);
DROP FUNCTION analytics_collect_attributed(text,text,text,text,text,boolean,text,text,text,text,text,text,text,jsonb,text,text);
DROP FUNCTION analytics_browser_visitor_hash(date,uuid,text,text);
DROP FUNCTION telemetry_resolve_browser_signer(text);
DROP FUNCTION telemetry_set_browser_signing_secret(uuid,uuid,text,uuid);
DROP FUNCTION telemetry_browser_signing_status(uuid,uuid);
DROP TRIGGER telemetry_clear_browser_signing_scope_change ON telemetry_client;
DROP FUNCTION telemetry_clear_browser_signing_scope_change();
ALTER TABLE telemetry_client DROP CONSTRAINT telemetry_browser_signing_check,
    DROP COLUMN browser_signing_version, DROP COLUMN browser_signing_secret;
ALTER TABLE analytics_event
    DROP CONSTRAINT analytics_event_acquisition_channel_check,
    DROP CONSTRAINT analytics_event_acquisition_source_check,
    DROP COLUMN acquisition_channel, DROP COLUMN acquisition_source;

COMMIT;
