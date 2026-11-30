BEGIN;

ALTER TABLE analytics_event
    ADD COLUMN acquisition_source text,
    ADD COLUMN acquisition_channel text,
    ADD CONSTRAINT analytics_event_acquisition_source_check
        CHECK (acquisition_source IN ('browser', 'linked')) NOT VALID,
    ADD CONSTRAINT analytics_event_acquisition_channel_check
        CHECK (acquisition_channel IS NULL OR (
            acquisition_source IS NOT DISTINCT FROM 'browser' AND name = 'pageview' AND
            acquisition_channel IN ('paid', 'ai_assistant', 'organic_search', 'social', 'referral', 'direct')
        )) NOT VALID;

-- Existing rows predate these nullable columns. New rows are checked without a validation
-- scan of retained partitions. The worker uses the existing ingest and occurrence indexes.

ALTER TABLE telemetry_client
    ADD COLUMN browser_signing_secret text,
    ADD COLUMN browser_signing_version uuid,
    ADD CONSTRAINT telemetry_browser_signing_check CHECK (
        (browser_signing_secret IS NULL AND browser_signing_version IS NULL) OR
        (kind = 'analytics' AND browser_signing_secret IS NOT NULL AND browser_signing_version IS NOT NULL)
    );

CREATE FUNCTION telemetry_clear_browser_signing_scope_change() RETURNS trigger
LANGUAGE plpgsql SET search_path = public AS $$
BEGIN
    IF OLD.business_id IS DISTINCT FROM NEW.business_id OR
       OLD.tenant_root_id IS DISTINCT FROM NEW.tenant_root_id OR NEW.status = 'revoked' THEN
        NEW.browser_signing_secret := NULL;
        NEW.browser_signing_version := NULL;
    END IF;
    RETURN NEW;
END; $$;
REVOKE ALL ON FUNCTION telemetry_clear_browser_signing_scope_change() FROM PUBLIC;
CREATE TRIGGER telemetry_clear_browser_signing_scope_change
    BEFORE UPDATE OF business_id, tenant_root_id, status ON telemetry_client
    FOR EACH ROW EXECUTE FUNCTION telemetry_clear_browser_signing_scope_change();

CREATE FUNCTION telemetry_browser_signing_status(p_business uuid, p_client uuid)
RETURNS boolean LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT browser_signing_version IS NOT NULL
    FROM telemetry_client
    WHERE business_id = p_business AND id = p_client AND kind = 'analytics'
      AND business_id IN (
          SELECT business_id FROM businesses_with_permission(current_principal(), 'telemetry.read')
      );
$$;

CREATE FUNCTION telemetry_set_browser_signing_secret(
    p_business uuid, p_client uuid, p_sealed text, p_version uuid
) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM businesses_with_permission(current_principal(), 'telemetry.write')
        WHERE business_id = p_business
    ) THEN
        RETURN false;
    END IF;
    UPDATE telemetry_client SET browser_signing_secret = p_sealed, browser_signing_version = p_version
    WHERE business_id = p_business AND id = p_client AND kind = 'analytics'
      AND status = 'active' AND revoked_at IS NULL;
    RETURN FOUND;
END; $$;

CREATE FUNCTION telemetry_resolve_browser_signer(p_key text)
RETURNS TABLE(sealed_secret text, version uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT c.browser_signing_secret, c.browser_signing_version
    FROM telemetry_client c
    WHERE c.publishable_key = p_key AND c.kind = 'analytics' AND c.status = 'active'
      AND c.revoked_at IS NULL AND c.browser_signing_version IS NOT NULL;
$$;

REVOKE ALL ON FUNCTION telemetry_browser_signing_status(uuid,uuid),
    telemetry_set_browser_signing_secret(uuid,uuid,text,uuid),
    telemetry_resolve_browser_signer(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION telemetry_browser_signing_status(uuid,uuid),
    telemetry_set_browser_signing_secret(uuid,uuid,text,uuid),
    telemetry_resolve_browser_signer(text) TO manyforge_app;

CREATE FUNCTION analytics_browser_visitor_hash(
    p_day date, p_client uuid, p_ip text, p_user_agent text
) RETURNS bytea LANGUAGE plpgsql SET search_path = public AS $$
DECLARE daily_salt bytea;
BEGIN
    SELECT salt INTO daily_salt FROM analytics_salt WHERE day = p_day;
    IF daily_salt IS NULL THEN
        INSERT INTO analytics_salt (day, salt) VALUES (p_day, gen_random_bytes(32))
        ON CONFLICT (day) DO NOTHING;
        SELECT salt INTO daily_salt FROM analytics_salt WHERE day = p_day;
    END IF;
    RETURN substring(sha256(daily_salt || convert_to(
        p_client::text || coalesce(p_ip, '') || coalesce(p_user_agent, ''), 'UTF8')) FROM 1 FOR 16);
END; $$;
REVOKE ALL ON FUNCTION analytics_browser_visitor_hash(date,uuid,text,text) FROM PUBLIC;

CREATE FUNCTION analytics_collect_attributed(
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

REVOKE ALL ON FUNCTION analytics_collect_attributed(text,text,text,text,text,boolean,text,text,text,text,text,text,text,jsonb,text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION analytics_collect_attributed(text,text,text,text,text,boolean,text,text,text,text,text,text,text,jsonb,text,text) TO manyforge_app;

-- The application passes sensitive values as separate, transient parameters. The stored event
-- receives only the hash and the approved fields. Lock and check the verified credential version
-- again before writing so revoked or moved clients cannot accept a final in-flight batch.
CREATE FUNCTION telemetry_ingest_linked_analytics(
    p_key text, p_version uuid, p_names text[], p_times timestamptz[],
    p_ips text[], p_user_agents text[], p_bot_flags boolean[]
) RETURNS int LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
    c record;
    receipt timestamptz;
    bucket date;
    n int;
BEGIN
    SELECT id, tenant_root_id, business_id INTO c
    FROM telemetry_client
    WHERE publishable_key = p_key AND browser_signing_version = p_version
      AND kind = 'analytics' AND status = 'active' AND revoked_at IS NULL
    FOR SHARE;
    IF NOT FOUND THEN RETURN -1; END IF;

    IF cardinality(p_names) NOT BETWEEN 1 AND 1000 OR
       cardinality(p_times) <> cardinality(p_names) OR cardinality(p_ips) <> cardinality(p_names) OR
       cardinality(p_user_agents) <> cardinality(p_names) OR cardinality(p_bot_flags) <> cardinality(p_names) THEN
        RETURN 0;
    END IF;

    receipt := clock_timestamp();
    bucket := (receipt AT TIME ZONE 'UTC')::date;
    INSERT INTO analytics_event
        (tenant_root_id, business_id, client_id, ingested_at, occurred_at, name, visitor_hash,
         is_bot, acquisition_source)
    SELECT c.tenant_root_id, c.business_id, c.id, receipt, least(receipt, e.occurred_at), e.name,
           analytics_browser_visitor_hash(bucket, c.id, e.ip, e.ua), e.is_bot, 'linked'
    FROM unnest(p_names, p_times, p_ips, p_user_agents, p_bot_flags) AS e(name, occurred_at, ip, ua, is_bot)
    WHERE (e.occurred_at AT TIME ZONE 'UTC')::date = bucket
      AND e.occurred_at <= receipt + interval '5 minutes'
      AND e.name ~ '^[A-Za-z0-9_.:-]{1,64}$' AND e.name <> 'pageview'
      AND octet_length(e.ip) BETWEEN 1 AND 45
      AND octet_length(e.ua) BETWEEN 1 AND 1024
      AND e.is_bot IS NOT NULL;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END; $$;

REVOKE ALL ON FUNCTION telemetry_ingest_linked_analytics(
    text,uuid,text[],timestamptz[],text[],text[],boolean[]
) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION telemetry_ingest_linked_analytics(
    text,uuid,text[],timestamptz[],text[],text[],boolean[]
) TO manyforge_app;

CREATE TABLE analytics_acquisition_daily (
    tenant_root_id uuid NOT NULL,
    business_id uuid NOT NULL,
    client_id uuid NOT NULL,
    bucket_date date NOT NULL,
    landing_path text NOT NULL,
    referrer_host text NOT NULL,
    country text NOT NULL,
    channel text NOT NULL,
    event_name text NOT NULL,
    visits bigint NOT NULL,
    event_hits bigint NOT NULL,
    PRIMARY KEY (tenant_root_id, client_id, bucket_date, landing_path, referrer_host, country, channel, event_name)
);
CREATE INDEX analytics_acquisition_biz_idx
    ON analytics_acquisition_daily (business_id, client_id, bucket_date, event_name);
CREATE INDEX analytics_acquisition_retention_idx ON analytics_acquisition_daily (bucket_date);
ALTER TABLE analytics_acquisition_daily ENABLE ROW LEVEL SECURITY;
CREATE POLICY analytics_acquisition_daily_rls ON analytics_acquisition_daily FOR SELECT TO manyforge_app
    USING (business_id IN (SELECT business_id FROM businesses_with_permission(current_principal(), 'telemetry.read')));
GRANT SELECT ON analytics_acquisition_daily TO manyforge_app;

INSERT INTO tenant_merge_manifest (table_name, module, strategy, inventory_version)
VALUES ('analytics_acquisition_daily', 'telemetry', 'drain_fence_then_rewrite', 1);
CREATE TRIGGER tenant_merge_write_fence
    BEFORE INSERT OR UPDATE OR DELETE ON analytics_acquisition_daily
    FOR EACH ROW EXECUTE FUNCTION tenant_merge_write_fence();

-- Coverage starts at the next UTC boundary. Keep this separate from the continuously advanced
-- processing watermark so reports can distinguish an empty site from unavailable history.
INSERT INTO rollup_state (rollup_name, watermark_ingested_at)
VALUES ('analytics_acquisition_coverage', date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' + interval '24 hours'),
       ('analytics_acquisition', now());

CREATE FUNCTION rollup_analytics_acquisition(p_lag interval, p_overlap interval) RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
    last_seen timestamptz;
    coverage timestamptz;
    oldest_bucket timestamptz;
    lo timestamptz;
    hi timestamptz;
    n int;
BEGIN
    PERFORM pg_advisory_xact_lock(hashtext('rollup_analytics_acquisition'));
    SELECT watermark_ingested_at INTO STRICT last_seen
    FROM rollup_state WHERE rollup_name = 'analytics_acquisition' FOR UPDATE;
    SELECT watermark_ingested_at INTO STRICT coverage
    FROM rollup_state WHERE rollup_name = 'analytics_acquisition_coverage';

    oldest_bucket := ((now() AT TIME ZONE 'UTC')::date - 89)::timestamp AT TIME ZONE 'UTC';
    hi := least(now() - greatest(p_lag, interval '0'), greatest(last_seen, oldest_bucket) + interval '5 minutes');
    IF hi <= last_seen THEN RETURN 0; END IF;
    lo := greatest(coverage, oldest_bucket, last_seen - least(greatest(p_overlap, interval '0'), interval '30 minutes'));

    WITH touched AS MATERIALIZED (
        SELECT DISTINCT e.tenant_root_id, e.business_id, e.client_id,
            date_trunc('day', e.ingested_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket_start
        FROM analytics_event e
        WHERE e.acquisition_source IS NOT NULL AND e.ingested_at >= lo AND e.ingested_at < hi
    ), eligible AS MATERIALIZED (
        SELECT e.tenant_root_id, e.business_id, e.client_id, t.bucket_start, e.visitor_hash,
               e.occurred_at, e.ingested_at, e.id, e.path, e.referrer_host, e.country,
               e.acquisition_channel, e.acquisition_source, e.name
        FROM touched t
        JOIN analytics_event e
          ON e.business_id = t.business_id AND e.tenant_root_id = t.tenant_root_id AND e.client_id = t.client_id
         AND e.ingested_at >= t.bucket_start AND e.ingested_at < t.bucket_start + interval '24 hours'
         AND e.occurred_at >= t.bucket_start AND e.occurred_at < t.bucket_start + interval '24 hours'
         AND e.ingested_at < hi
        WHERE e.acquisition_source IS NOT NULL AND e.visitor_hash IS NOT NULL AND NOT e.is_bot
    ), entry AS MATERIALIZED (
        SELECT DISTINCT ON (tenant_root_id, business_id, client_id, bucket_start, visitor_hash)
            tenant_root_id, business_id, client_id, bucket_start, visitor_hash, occurred_at,
            ingested_at, id, path, referrer_host, country, acquisition_channel
        FROM eligible
        WHERE acquisition_source = 'browser' AND name = 'pageview' AND acquisition_channel IS NOT NULL
        ORDER BY tenant_root_id, business_id, client_id, bucket_start, visitor_hash, occurred_at, ingested_at, id
    ), contributions AS (
        SELECT tenant_root_id, business_id, client_id, bucket_start, visitor_hash,
               coalesce(path, '/') AS landing_path, coalesce(referrer_host, '') AS referrer_host,
               coalesce(country, '') AS country, acquisition_channel AS channel, ''::text AS event_name
        FROM entry
        UNION ALL
        SELECT e.tenant_root_id, e.business_id, e.client_id, e.bucket_start, v.visitor_hash,
               coalesce(v.path, ''), coalesce(v.referrer_host, ''), coalesce(v.country, ''),
               coalesce(v.acquisition_channel, ''), e.name
        FROM eligible e
        LEFT JOIN entry v
          ON (e.tenant_root_id, e.business_id, e.client_id, e.bucket_start, e.visitor_hash) =
             (v.tenant_root_id, v.business_id, v.client_id, v.bucket_start, v.visitor_hash)
         AND (e.occurred_at, e.ingested_at, e.id) >= (v.occurred_at, v.ingested_at, v.id)
        WHERE e.name <> 'pageview'
    ), new_rows AS MATERIALIZED (
        SELECT tenant_root_id, business_id, client_id, (bucket_start AT TIME ZONE 'UTC')::date AS bucket_date,
               landing_path, referrer_host, country, channel, event_name,
               count(DISTINCT visitor_hash) AS visits,
               count(*) FILTER (WHERE event_name <> '') AS event_hits
        FROM contributions GROUP BY 1,2,3,4,5,6,7,8,9
    ), obsolete AS (
        DELETE FROM analytics_acquisition_daily d
        USING touched t
        WHERE d.tenant_root_id = t.tenant_root_id AND d.business_id = t.business_id AND d.client_id = t.client_id
          AND d.bucket_date = (t.bucket_start AT TIME ZONE 'UTC')::date
          AND NOT EXISTS (
              SELECT 1 FROM new_rows a
              WHERE (a.tenant_root_id, a.business_id, a.client_id, a.bucket_date, a.landing_path,
                     a.referrer_host, a.country, a.channel, a.event_name) =
                    (d.tenant_root_id, d.business_id, d.client_id, d.bucket_date, d.landing_path,
                     d.referrer_host, d.country, d.channel, d.event_name)
          )
    )
    INSERT INTO analytics_acquisition_daily
    SELECT * FROM new_rows
    ON CONFLICT (tenant_root_id, client_id, bucket_date, landing_path, referrer_host, country, channel, event_name)
    DO UPDATE SET visits = excluded.visits, event_hits = excluded.event_hits
    WHERE (analytics_acquisition_daily.visits, analytics_acquisition_daily.event_hits) IS DISTINCT FROM
          (excluded.visits, excluded.event_hits);
    GET DIAGNOSTICS n = ROW_COUNT;

    UPDATE rollup_state SET watermark_ingested_at = hi, updated_at = now()
    WHERE rollup_name = 'analytics_acquisition';
    RETURN n;
END; $$;
REVOKE ALL ON FUNCTION rollup_analytics_acquisition(interval,interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION rollup_analytics_acquisition(interval,interval) TO manyforge_app;

CREATE FUNCTION prune_analytics_acquisition() RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
    DELETE FROM analytics_acquisition_daily
    WHERE bucket_date < (now() AT TIME ZONE 'UTC')::date - 89;
$$;
REVOKE ALL ON FUNCTION prune_analytics_acquisition() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION prune_analytics_acquisition() TO manyforge_app;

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
    PERFORM pg_advisory_xact_lock(hashtext('rollup_analytics_acquisition'));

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
    UPDATE analytics_acquisition_daily SET business_id = p_target_business_id,
        tenant_root_id = target_tenant_root_id
    WHERE client_id = p_client_id AND tenant_root_id = c.tenant_root_id;
    UPDATE telemetry_client SET business_id = p_target_business_id,
        tenant_root_id = target_tenant_root_id
    WHERE id = p_client_id;

    RETURN 'moved';
END; $$;

COMMIT;
