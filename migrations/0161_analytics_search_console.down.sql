BEGIN;

CREATE OR REPLACE FUNCTION analytics_collect_attributed(
    p_key           text,
    p_path          text,
    p_referrer_host text,
    p_ip            text,
    p_ua            text,
    p_is_bot        boolean,
    p_utm_source    text,
    p_utm_medium    text,
    p_utm_campaign  text,
    p_device_type   text,
    p_browser       text,
    p_country       text,
    p_name          text,
    p_props         jsonb,
    p_origin        text,
    p_channel       text
) RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
    c record;
    receipt timestamptz;
    filtered_props jsonb := '{}'::jsonb;
BEGIN
    SELECT id, business_id, tenant_root_id, allowed_origins INTO c
    FROM telemetry_client
    WHERE publishable_key = p_key
      AND status = 'active' AND revoked_at IS NULL
      AND kind = 'analytics'
    FOR SHARE;
    IF NOT FOUND THEN
        RETURN 0;
    END IF;

    IF cardinality(c.allowed_origins) > 0
       AND (p_origin IS NULL OR NOT (p_origin = ANY(c.allowed_origins))) THEN
        RETURN -1;
    END IF;

    IF p_name IS NOT NULL AND p_name <> ''
       AND jsonb_typeof(p_props) = 'object' THEN
        SELECT coalesce(
                   jsonb_object_agg(
                       r.property_key,
                       to_jsonb(left(p_props->>r.property_key, 128))
                   ),
                   '{}'::jsonb
               )
        INTO filtered_props
        FROM analytics_property_rule r
        WHERE r.client_id = c.id
          AND r.event_name = p_name
          AND NOT analytics_property_key_prohibited(r.property_key)
          AND p_props ? r.property_key
          AND jsonb_typeof(p_props->r.property_key) IN ('string', 'number', 'boolean');
    END IF;

    receipt := clock_timestamp();

    INSERT INTO analytics_event
        (tenant_root_id, business_id, client_id, ingested_at, occurred_at, name, props,
         path, referrer_host, visitor_hash, is_bot,
         utm_source, utm_medium, utm_campaign, device_type, browser, country,
         acquisition_source, acquisition_channel)
    VALUES (
        c.tenant_root_id, c.business_id, c.id, receipt, receipt,
        coalesce(nullif(p_name, ''), 'pageview'),
        filtered_props,
        p_path,
        nullif(p_referrer_host, ''),
        analytics_browser_visitor_hash((receipt AT TIME ZONE 'UTC')::date, c.id, p_ip, p_ua),
        coalesce(p_is_bot, false),
        nullif(p_utm_source, ''),
        nullif(p_utm_medium, ''),
        nullif(p_utm_campaign, ''),
        nullif(p_device_type, ''),
        nullif(p_browser, ''),
        nullif(p_country, ''), 'browser', nullif(p_channel, ''));
    RETURN 1;
END; $$;

DROP TRIGGER analytics_search_reset_client ON telemetry_client;
DROP TRIGGER analytics_search_erase_grant_on_merge ON analytics_search_connection;
DROP TRIGGER analytics_search_erase_grant_on_merge ON analytics_search_oauth;
DROP FUNCTION analytics_search_reset_client(),analytics_search_erase_grant_on_merge(),
    analytics_search_scope(uuid,uuid),analytics_search_start(uuid,uuid,uuid,bytea,text),analytics_search_consume(bytea),
    analytics_search_save_candidate(uuid,uuid,uuid,text),analytics_search_candidate(uuid,uuid),
    analytics_search_activate(uuid,uuid,uuid,text,text,text,text),analytics_search_edit(uuid,uuid,text[],int),
    analytics_search_disconnect(uuid,uuid),analytics_search_claim(),analytics_search_next(uuid,date,boolean),
    analytics_search_rotate(uuid,text),analytics_search_failed(uuid,boolean),analytics_search_finish(uuid,date,boolean,boolean,jsonb,text[]),
    analytics_search_project(uuid,uuid,uuid,date,text,text,text[]),analytics_search_prune();
DROP TABLE analytics_search_row,analytics_search_day,analytics_search_oauth,analytics_search_connection;
DELETE FROM tenant_merge_manifest WHERE table_name IN (
    'analytics_search_row','analytics_search_day','analytics_search_oauth','analytics_search_connection');
DELETE FROM rollup_state WHERE rollup_name='analytics_search_origin_coverage';
ALTER TABLE analytics_event DROP COLUMN browser_origin;

COMMIT;
