BEGIN;

CREATE TABLE analytics_goal (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_root_id uuid NOT NULL,
    business_id uuid NOT NULL,
    client_id uuid NOT NULL,
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 80),
    kind text NOT NULL CHECK (kind IN ('event','pageview')),
    matcher text NOT NULL CHECK (
        (kind = 'event' AND matcher ~ '^[A-Za-z0-9_.:-]{1,64}$' AND matcher <> 'pageview') OR
        (kind = 'pageview' AND left(matcher,1) = '/' AND octet_length(matcher) <= 512)
    ),
    enabled_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    archived_at timestamptz
);
CREATE INDEX analytics_goal_site_idx ON analytics_goal (business_id, client_id, enabled_at DESC);
CREATE INDEX analytics_goal_archive_idx ON analytics_goal (archived_at) WHERE archived_at IS NOT NULL;

CREATE TABLE analytics_funnel (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_root_id uuid NOT NULL,
    business_id uuid NOT NULL,
    client_id uuid NOT NULL,
    first_goal_id uuid NOT NULL,
    second_goal_id uuid NOT NULL,
    enabled_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    archived_at timestamptz,
    CHECK (first_goal_id <> second_goal_id)
);
CREATE UNIQUE INDEX analytics_funnel_active_idx ON analytics_funnel (business_id, client_id) WHERE archived_at IS NULL;
CREATE INDEX analytics_funnel_site_idx ON analytics_funnel (business_id, client_id, enabled_at DESC);
CREATE INDEX analytics_funnel_archive_idx ON analytics_funnel (archived_at) WHERE archived_at IS NOT NULL;

CREATE TABLE analytics_segment_daily (
    tenant_root_id uuid NOT NULL,
    business_id uuid NOT NULL,
    client_id uuid NOT NULL,
    bucket_date date NOT NULL,
    country text NOT NULL,
    channel text NOT NULL,
    landing_path text NOT NULL,
    dimension text NOT NULL,
    value text NOT NULL,
    hits bigint NOT NULL,
    visitors bigint NOT NULL,
    PRIMARY KEY (tenant_root_id, client_id, bucket_date, country, channel, landing_path, dimension, value)
);
CREATE INDEX analytics_segment_daily_site_idx ON analytics_segment_daily (business_id, client_id, bucket_date);
CREATE INDEX analytics_segment_daily_retention_idx ON analytics_segment_daily (bucket_date);

CREATE TABLE analytics_conversion_daily (
    tenant_root_id uuid NOT NULL,
    business_id uuid NOT NULL,
    client_id uuid NOT NULL,
    bucket_date date NOT NULL,
    country text NOT NULL,
    channel text NOT NULL,
    landing_path text NOT NULL,
    definition_id uuid NOT NULL,
    visits bigint NOT NULL,
    step_one bigint NOT NULL,
    converted bigint NOT NULL,
    goal_events bigint NOT NULL,
    unmatched_events bigint NOT NULL,
    PRIMARY KEY (tenant_root_id, client_id, bucket_date, country, channel, landing_path, definition_id)
);
CREATE INDEX analytics_conversion_daily_site_idx ON analytics_conversion_daily (business_id, client_id, definition_id, bucket_date);
CREATE INDEX analytics_conversion_daily_retention_idx ON analytics_conversion_daily (bucket_date);

DO $$
DECLARE relation text;
BEGIN
    FOREACH relation IN ARRAY ARRAY['analytics_goal','analytics_funnel','analytics_segment_daily','analytics_conversion_daily']
    LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', relation);
        EXECUTE format(
            'CREATE POLICY %I ON %I FOR SELECT TO manyforge_app USING (
              business_id IN (SELECT business_id FROM businesses_with_permission(current_principal(), ''telemetry.read''))
            )', relation || '_rls', relation);
        EXECUTE format('GRANT SELECT ON %I TO manyforge_app', relation);
        EXECUTE format('CREATE TRIGGER tenant_merge_write_fence BEFORE INSERT OR UPDATE OR DELETE ON %I
            FOR EACH ROW EXECUTE FUNCTION tenant_merge_write_fence()', relation);
        INSERT INTO tenant_merge_manifest(table_name,module,strategy,inventory_version)
        VALUES (relation,'telemetry','drain_fence_then_rewrite',1);
    END LOOP;
END $$;

-- Serialize all changes to a site's definitions against one another and against site transfers.
CREATE FUNCTION analytics_lock_goal_site(p_business uuid, p_site uuid) RETURNS uuid
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE root uuid;
BEGIN
    SELECT tenant_root_id INTO root FROM telemetry_client
    WHERE business_id = p_business AND id = p_site AND kind = 'analytics' AND status = 'active'
      AND business_id IN (
          SELECT business_id FROM businesses_with_permission(current_principal(), 'telemetry.write')
      )
    FOR UPDATE;
    RETURN root;
END $$;
REVOKE ALL ON FUNCTION analytics_lock_goal_site(uuid,uuid) FROM PUBLIC;

CREATE FUNCTION analytics_create_goal(p_business uuid, p_site uuid, p_name text, p_kind text, p_matcher text)
RETURNS SETOF analytics_goal LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE root uuid;
BEGIN
    root := analytics_lock_goal_site(p_business,p_site);
    IF root IS NULL THEN RETURN; END IF;
    IF (SELECT count(*) FROM analytics_goal g WHERE g.business_id=p_business AND g.client_id=p_site AND g.archived_at IS NULL) >= 20 THEN
        RAISE EXCEPTION USING ERRCODE='23514', MESSAGE='active goal limit reached';
    END IF;
    RETURN QUERY INSERT INTO analytics_goal (tenant_root_id,business_id,client_id,name,kind,matcher)
    VALUES (root,p_business,p_site,p_name,p_kind,p_matcher) RETURNING *;
END $$;

CREATE FUNCTION analytics_edit_goal(p_business uuid, p_site uuid, p_goal uuid, p_name text, p_archive boolean)
RETURNS SETOF analytics_goal LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE root uuid; changed_at timestamptz;
BEGIN
    root := analytics_lock_goal_site(p_business,p_site);
    IF root IS NULL THEN RETURN; END IF;
    changed_at := clock_timestamp();

    IF p_archive AND EXISTS (
        SELECT 1 FROM analytics_goal g WHERE g.business_id=p_business AND g.client_id=p_site AND g.id=p_goal
    ) THEN
        UPDATE analytics_funnel SET archived_at = changed_at
        WHERE business_id=p_business AND client_id=p_site AND archived_at IS NULL
          AND p_goal IN (first_goal_id, second_goal_id);
    END IF;
    RETURN QUERY UPDATE analytics_goal g SET name=coalesce(p_name,g.name),
        archived_at=CASE WHEN p_archive THEN coalesce(g.archived_at,changed_at) ELSE g.archived_at END
    WHERE g.tenant_root_id=root AND g.business_id=p_business AND g.client_id=p_site AND g.id=p_goal
    RETURNING g.*;
END $$;

CREATE FUNCTION analytics_set_funnel(p_business uuid, p_site uuid, p_first uuid, p_second uuid)
RETURNS text LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE root uuid; changed_at timestamptz;
BEGIN
    root := analytics_lock_goal_site(p_business,p_site);
    IF root IS NULL THEN RETURN 'not_found'; END IF;
    IF p_first IS NOT NULL OR p_second IS NOT NULL THEN
        IF p_first IS NULL OR p_second IS NULL OR p_first = p_second THEN RETURN 'invalid'; END IF;
        IF (SELECT count(*) FROM analytics_goal WHERE tenant_root_id=root AND business_id=p_business
            AND client_id=p_site AND archived_at IS NULL AND id IN (p_first,p_second)) <> 2 THEN
            RETURN 'not_found';
        END IF;
        IF EXISTS (SELECT 1 FROM analytics_funnel WHERE tenant_root_id=root AND business_id=p_business
            AND client_id=p_site AND archived_at IS NULL AND first_goal_id=p_first AND second_goal_id=p_second) THEN
            RETURN 'saved';
        END IF;
    END IF;

    changed_at := clock_timestamp();
    UPDATE analytics_funnel SET archived_at=changed_at
    WHERE tenant_root_id=root AND business_id=p_business AND client_id=p_site AND archived_at IS NULL;
    IF p_first IS NOT NULL THEN
        INSERT INTO analytics_funnel(tenant_root_id,business_id,client_id,first_goal_id,second_goal_id,enabled_at)
        VALUES(root,p_business,p_site,p_first,p_second,changed_at);
    END IF;
    RETURN 'saved';
END $$;

REVOKE ALL ON FUNCTION analytics_create_goal(uuid,uuid,text,text,text),
    analytics_edit_goal(uuid,uuid,uuid,text,boolean), analytics_set_funnel(uuid,uuid,uuid,uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION analytics_create_goal(uuid,uuid,text,text,text),
    analytics_edit_goal(uuid,uuid,uuid,text,boolean), analytics_set_funnel(uuid,uuid,uuid,uuid) TO manyforge_app;

-- Start at the first retained acquisition day. Historical sweeps advance a UTC day at a time,
-- then switch to the live watermark and overlap. Goal definitions have their own activation date.
INSERT INTO rollup_state(rollup_name,watermark_ingested_at,updated_at)
SELECT 'analytics_segments', greatest(
    watermark_ingested_at, ((now() AT TIME ZONE 'UTC')::date - 89)::timestamp AT TIME ZONE 'UTC'
), '-infinity' FROM rollup_state WHERE rollup_name='analytics_acquisition_coverage';

CREATE INDEX analytics_goal_enabled_idx ON analytics_goal (enabled_at);
CREATE INDEX analytics_funnel_enabled_idx ON analytics_funnel (enabled_at);

-- The planner underestimates the size of materialized cohort CTEs. A merge join on just the
-- site/day prefix can compare every visit with every match for that day. Prefer hash joins on
-- the full keys and hash aggregates for the dimension counts. These settings apply to this
-- function only. DISTINCT ON still sorts where the event ordering requires it.
CREATE FUNCTION rollup_analytics_segments(p_lag interval,p_overlap interval) RETURNS int
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = public SET enable_nestloop = off SET enable_mergejoin = off
SET enable_sort = off SET jit = off SET work_mem = '32MB' AS $$
DECLARE
    last_seen timestamptz;
    coverage timestamptz;
    oldest_bucket timestamptz;
    next_day timestamptz;
    lo timestamptz;
    hi timestamptz;
    n int;
BEGIN
    PERFORM pg_advisory_xact_lock(hashtext('rollup_analytics_segments'));
    SELECT watermark_ingested_at INTO STRICT last_seen FROM rollup_state
    WHERE rollup_name='analytics_segments' FOR UPDATE;
    SELECT watermark_ingested_at INTO STRICT coverage FROM rollup_state
    WHERE rollup_name='analytics_acquisition_coverage';
    oldest_bucket := ((now() AT TIME ZONE 'UTC')::date - 89)::timestamp AT TIME ZONE 'UTC';
    next_day := (date_trunc('day', greatest(last_seen,oldest_bucket) AT TIME ZONE 'UTC')
                 AT TIME ZONE 'UTC') + interval '24 hours';
    hi := least(now() - greatest(p_lag,interval '0'),next_day);
    IF hi <= last_seen THEN RETURN 0; END IF;
    lo := greatest(coverage,oldest_bucket,last_seen - least(greatest(p_overlap,interval '0'),interval '30 minutes'));

    WITH activity AS (
        SELECT tenant_root_id,business_id,client_id,ingested_at AS at FROM analytics_event
        WHERE acquisition_source IS NOT NULL AND ingested_at >= lo AND ingested_at < hi
        UNION ALL
        SELECT tenant_root_id,business_id,client_id,enabled_at FROM analytics_goal WHERE enabled_at >= lo AND enabled_at < hi
        UNION ALL
        SELECT tenant_root_id,business_id,client_id,archived_at FROM analytics_goal WHERE archived_at >= lo AND archived_at < hi
        UNION ALL
        SELECT tenant_root_id,business_id,client_id,enabled_at FROM analytics_funnel WHERE enabled_at >= lo AND enabled_at < hi
        UNION ALL
        SELECT tenant_root_id,business_id,client_id,archived_at FROM analytics_funnel WHERE archived_at >= lo AND archived_at < hi
    ), touched AS MATERIALIZED (
        SELECT DISTINCT tenant_root_id,business_id,client_id,
            date_trunc('day',at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket_start
        FROM activity
    ), events AS MATERIALIZED (
        SELECT e.tenant_root_id,e.business_id,e.client_id,t.bucket_start,e.visitor_hash,
               e.id,e.occurred_at,e.ingested_at,e.name,e.path,e.referrer_host,e.country,
               e.acquisition_source,e.acquisition_channel,e.utm_source,e.utm_medium,e.utm_campaign,
               e.device_type,e.browser,e.props
        FROM touched t JOIN analytics_event e
          ON (e.tenant_root_id,e.business_id,e.client_id)=(t.tenant_root_id,t.business_id,t.client_id)
         AND e.ingested_at >= t.bucket_start AND e.ingested_at < t.bucket_start + interval '24 hours'
         AND e.occurred_at >= t.bucket_start AND e.occurred_at < t.bucket_start + interval '24 hours'
         AND e.ingested_at < hi
        WHERE e.acquisition_source IS NOT NULL AND e.visitor_hash IS NOT NULL AND NOT e.is_bot
    ), entries AS MATERIALIZED (
        SELECT DISTINCT ON (tenant_root_id,business_id,client_id,bucket_start,visitor_hash)
            tenant_root_id,business_id,client_id,bucket_start,visitor_hash,occurred_at,ingested_at,id,
            coalesce(path,'/') AS landing_path,coalesce(country,'') AS entry_country, acquisition_channel AS channel
        FROM events
        WHERE acquisition_source='browser' AND name='pageview' AND acquisition_channel IS NOT NULL
        ORDER BY tenant_root_id,business_id,client_id,bucket_start,visitor_hash,occurred_at,ingested_at,id
    ), attributed AS MATERIALIZED (
        SELECT e.*,v.landing_path,v.entry_country,v.channel,v.occurred_at AS entry_at
        FROM events e JOIN entries v
          ON (e.tenant_root_id,e.business_id,e.client_id,e.bucket_start,e.visitor_hash)=
             (v.tenant_root_id,v.business_id,v.client_id,v.bucket_start,v.visitor_hash)
         AND (e.occurred_at,e.ingested_at,e.id) >= (v.occurred_at,v.ingested_at,v.id)
    ), dimensions AS (
        SELECT e.tenant_root_id,e.business_id,e.client_id,e.bucket_start,e.visitor_hash,
               e.entry_country,e.channel,e.landing_path,d.dimension,d.value
        FROM attributed e
        CROSS JOIN LATERAL (
            VALUES
                ('total',CASE WHEN e.name='pageview' THEN '' END),
                ('page',CASE WHEN e.name='pageview' THEN coalesce(e.path,'/') END),
                ('referrer',CASE WHEN e.name='pageview' THEN coalesce(e.referrer_host,'') END),
                ('country',CASE WHEN e.name='pageview' THEN e.entry_country END),
                ('utm_source',CASE WHEN e.name='pageview' THEN nullif(e.utm_source,'') END),
                ('utm_medium',CASE WHEN e.name='pageview' THEN nullif(e.utm_medium,'') END),
                ('utm_campaign',CASE WHEN e.name='pageview' THEN nullif(e.utm_campaign,'') END),
                ('device',CASE WHEN e.name='pageview' THEN nullif(e.device_type,'') END),
                ('browser',CASE WHEN e.name='pageview' THEN nullif(e.browser,'') END),
                ('event',CASE WHEN e.name<>'pageview' THEN e.name END)
        ) d(dimension,value)
        WHERE d.value IS NOT NULL
        UNION ALL
        SELECT e.tenant_root_id,e.business_id,e.client_id,e.bucket_start,e.visitor_hash,
               e.entry_country,e.channel,e.landing_path,'property:' || r.id::text,e.props->>r.property_key
        FROM attributed e JOIN analytics_property_rule r
          ON (e.tenant_root_id,e.business_id,e.client_id,e.name)=(r.tenant_root_id,r.business_id,r.client_id,r.event_name)
         AND e.occurred_at >= r.enabled_at
        WHERE e.name <> 'pageview' AND e.props ? r.property_key AND e.props->>r.property_key <> ''
          AND NOT analytics_property_key_prohibited(r.property_key)
    ), visitor_dimensions AS (
        SELECT tenant_root_id,business_id,client_id,(bucket_start AT TIME ZONE 'UTC')::date AS bucket_date,
               entry_country AS country,channel,landing_path,dimension,value,visitor_hash,
               count(*) AS hits
        FROM dimensions GROUP BY 1,2,3,4,5,6,7,8,9,10
    ), segments AS MATERIALIZED (
        SELECT tenant_root_id,business_id,client_id,bucket_date,country,channel,landing_path,
               dimension,value,sum(hits)::bigint AS hits,count(*) AS visitors
        FROM visitor_dimensions GROUP BY 1,2,3,4,5,6,7,8,9
    ), definitions AS MATERIALIZED (
        SELECT g.tenant_root_id,g.business_id,g.client_id,t.bucket_start,g.id AS definition_id,
            g.kind AS first_kind,g.matcher AS first_matcher,NULL::text AS second_kind,NULL::text AS second_matcher,
            g.enabled_at,coalesce(g.archived_at,'infinity') AS end_at
        FROM touched t JOIN analytics_goal g USING (tenant_root_id,business_id,client_id)
        WHERE g.enabled_at < t.bucket_start + interval '24 hours'
          AND coalesce(g.archived_at,'infinity') > t.bucket_start
        UNION ALL
        SELECT f.tenant_root_id,f.business_id,f.client_id,t.bucket_start,f.id,
               a.kind,a.matcher,b.kind,b.matcher,
               greatest(f.enabled_at,a.enabled_at,b.enabled_at),
               least(coalesce(f.archived_at,'infinity'),coalesce(a.archived_at,'infinity'),coalesce(b.archived_at,'infinity'))
        FROM touched t JOIN analytics_funnel f USING (tenant_root_id,business_id,client_id)
        JOIN analytics_goal a ON (a.tenant_root_id,a.business_id,a.client_id,a.id)=(f.tenant_root_id,f.business_id,f.client_id,f.first_goal_id)
        JOIN analytics_goal b ON (b.tenant_root_id,b.business_id,b.client_id,b.id)=(f.tenant_root_id,f.business_id,f.client_id,f.second_goal_id)
        WHERE f.enabled_at < t.bucket_start + interval '24 hours'
          AND coalesce(f.archived_at,'infinity') > t.bucket_start
    ), matches AS MATERIALIZED (
        SELECT e.tenant_root_id,e.business_id,e.client_id,e.bucket_start,e.visitor_hash,d.definition_id,
               m.step,e.occurred_at,e.ingested_at,e.id
        FROM attributed e JOIN definitions d USING (tenant_root_id,business_id,client_id,bucket_start)
        CROSS JOIN LATERAL (VALUES (1,d.first_kind,d.first_matcher),(2,d.second_kind,d.second_matcher)) m(step,kind,matcher)
        WHERE e.entry_at >= d.enabled_at AND e.occurred_at < d.end_at
          AND (CASE WHEN e.name='pageview' THEN 'pageview' ELSE 'event' END,
               CASE WHEN e.name='pageview' THEN e.path ELSE e.name END) = (m.kind,m.matcher)
    ), first_hits AS (
        SELECT DISTINCT ON (tenant_root_id,business_id,client_id,bucket_start,visitor_hash,definition_id)
               tenant_root_id,business_id,client_id,bucket_start,visitor_hash,definition_id,occurred_at,ingested_at,id,
               count(*) OVER (PARTITION BY tenant_root_id,business_id,client_id,bucket_start,visitor_hash,definition_id) AS hits
        FROM matches WHERE step=1
        ORDER BY tenant_root_id,business_id,client_id,bucket_start,visitor_hash,definition_id,occurred_at,ingested_at,id
    ), last_hits AS (
        SELECT DISTINCT ON (tenant_root_id,business_id,client_id,bucket_start,visitor_hash,definition_id)
               tenant_root_id,business_id,client_id,bucket_start,visitor_hash,definition_id,occurred_at,ingested_at,id
        FROM matches WHERE step=2
        ORDER BY tenant_root_id,business_id,client_id,bucket_start,visitor_hash,definition_id,occurred_at DESC,ingested_at DESC,id DESC
    ), conversion_cells AS MATERIALIZED (
        SELECT v.tenant_root_id,v.business_id,v.client_id,(v.bucket_start AT TIME ZONE 'UTC')::date AS bucket_date,
               v.entry_country AS country,v.channel,v.landing_path,d.definition_id,
               count(*) AS visits,count(a.id) AS step_one,
               count(a.id) FILTER (WHERE d.second_kind IS NULL OR
                   (b.occurred_at,b.ingested_at,b.id) > (a.occurred_at,a.ingested_at,a.id)) AS converted,
               coalesce(sum(a.hits),0)::bigint AS goal_events, 0::bigint AS unmatched_events
        FROM entries v JOIN definitions d USING (tenant_root_id,business_id,client_id,bucket_start)
        LEFT JOIN first_hits a USING (tenant_root_id,business_id,client_id,bucket_start,visitor_hash,definition_id)
        LEFT JOIN last_hits b USING (tenant_root_id,business_id,client_id,bucket_start,visitor_hash,definition_id)
        WHERE v.occurred_at >= d.enabled_at AND v.occurred_at < d.end_at
        GROUP BY 1,2,3,4,5,6,7,8
        UNION ALL
        SELECT e.tenant_root_id,e.business_id,e.client_id,(e.bucket_start AT TIME ZONE 'UTC')::date,
               '','','',d.definition_id,0,0,0,0,count(*)
        FROM events e JOIN definitions d USING (tenant_root_id,business_id,client_id,bucket_start)
        LEFT JOIN attributed a ON (a.ingested_at,a.id)=(e.ingested_at,e.id)
        WHERE a.id IS NULL AND d.first_kind='event' AND e.name=d.first_matcher
          AND e.occurred_at >= d.enabled_at AND e.occurred_at < d.end_at
        GROUP BY 1,2,3,4,8
    ), obsolete_segments AS (
        DELETE FROM analytics_segment_daily d USING touched t
        WHERE (d.tenant_root_id,d.business_id,d.client_id,d.bucket_date)=
              (t.tenant_root_id,t.business_id,t.client_id,(t.bucket_start AT TIME ZONE 'UTC')::date)
          AND NOT EXISTS (SELECT 1 FROM segments s
              WHERE (s.tenant_root_id,s.business_id,s.client_id,s.bucket_date,s.country,s.channel,s.landing_path,s.dimension,s.value)=
                    (d.tenant_root_id,d.business_id,d.client_id,d.bucket_date,d.country,d.channel,d.landing_path,d.dimension,d.value))
    ), save_segments AS (
        INSERT INTO analytics_segment_daily SELECT * FROM segments
        ON CONFLICT (tenant_root_id,client_id,bucket_date,country,channel,landing_path,dimension,value) DO UPDATE
        SET hits=excluded.hits,visitors=excluded.visitors
        WHERE (analytics_segment_daily.hits,analytics_segment_daily.visitors) IS DISTINCT FROM (excluded.hits,excluded.visitors)
        RETURNING 1
    ), obsolete_conversions AS (
        DELETE FROM analytics_conversion_daily d USING touched t
        WHERE (d.tenant_root_id,d.business_id,d.client_id,d.bucket_date)=
              (t.tenant_root_id,t.business_id,t.client_id,(t.bucket_start AT TIME ZONE 'UTC')::date)
          AND NOT EXISTS (SELECT 1 FROM conversion_cells s
              WHERE (s.tenant_root_id,s.business_id,s.client_id,s.bucket_date,s.country,s.channel,s.landing_path,s.definition_id)=
                    (d.tenant_root_id,d.business_id,d.client_id,d.bucket_date,d.country,d.channel,d.landing_path,d.definition_id))
    ), save_conversions AS (
        INSERT INTO analytics_conversion_daily SELECT * FROM conversion_cells
        ON CONFLICT (tenant_root_id,client_id,bucket_date,country,channel,landing_path,definition_id) DO UPDATE
        SET visits=excluded.visits,step_one=excluded.step_one,converted=excluded.converted,
            goal_events=excluded.goal_events,unmatched_events=excluded.unmatched_events
        WHERE (analytics_conversion_daily.visits,analytics_conversion_daily.step_one,analytics_conversion_daily.converted,
               analytics_conversion_daily.goal_events,analytics_conversion_daily.unmatched_events)
            IS DISTINCT FROM (excluded.visits,excluded.step_one,excluded.converted,excluded.goal_events,excluded.unmatched_events)
        RETURNING 1
    )
    SELECT (SELECT count(*) FROM save_segments) + (SELECT count(*) FROM save_conversions) INTO n;

    UPDATE rollup_state SET watermark_ingested_at=hi,updated_at=now() WHERE rollup_name='analytics_segments';
    RETURN n;
END $$;

REVOKE ALL ON FUNCTION rollup_analytics_segments(interval,interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION rollup_analytics_segments(interval,interval) TO manyforge_app;

CREATE FUNCTION prune_analytics_segments() RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path=public AS $$
DECLARE oldest date := (now() AT TIME ZONE 'UTC')::date - 89;
BEGIN
    DELETE FROM analytics_segment_daily WHERE bucket_date < oldest;
    DELETE FROM analytics_conversion_daily WHERE bucket_date < oldest;
END $$;
REVOKE ALL ON FUNCTION prune_analytics_segments() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION prune_analytics_segments() TO manyforge_app;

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
    PERFORM pg_advisory_xact_lock(hashtext('rollup_analytics_segments'));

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
    UPDATE analytics_goal SET business_id=p_target_business_id, tenant_root_id=target_tenant_root_id
    WHERE client_id=p_client_id AND tenant_root_id=c.tenant_root_id;
    UPDATE analytics_funnel SET business_id=p_target_business_id, tenant_root_id=target_tenant_root_id
    WHERE client_id=p_client_id AND tenant_root_id=c.tenant_root_id;
    UPDATE analytics_segment_daily SET business_id=p_target_business_id, tenant_root_id=target_tenant_root_id
    WHERE client_id=p_client_id AND tenant_root_id=c.tenant_root_id;
    UPDATE analytics_conversion_daily SET business_id=p_target_business_id, tenant_root_id=target_tenant_root_id
    WHERE client_id=p_client_id AND tenant_root_id=c.tenant_root_id;
    UPDATE telemetry_client SET business_id = p_target_business_id,
        tenant_root_id = target_tenant_root_id
    WHERE id = p_client_id;

    RETURN 'moved';
END; $$;

COMMIT;
