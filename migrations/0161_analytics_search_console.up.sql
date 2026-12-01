BEGIN;

ALTER TABLE analytics_event ADD COLUMN browser_origin text;
COMMENT ON COLUMN analytics_event.browser_origin IS
    'Normalized accepted browser Origin. Nullable on earlier browser events and signed or unlinked ingest.';

INSERT INTO rollup_state(rollup_name,watermark_ingested_at,updated_at)
VALUES ('analytics_search_origin_coverage',
    greatest(clock_timestamp(),(SELECT watermark_ingested_at FROM rollup_state
                                  WHERE rollup_name='analytics_acquisition_coverage')), now());

CREATE TABLE analytics_search_connection (
    client_id uuid PRIMARY KEY REFERENCES telemetry_client(id) ON DELETE CASCADE,
    business_id uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    authorization_root uuid NOT NULL,
    grant_id uuid NOT NULL,
    property text NOT NULL CHECK (octet_length(property) BETWEEN 1 AND 1024),
    property_origin text NOT NULL,
    property_prefix text NOT NULL DEFAULT '',
    refresh_ref text NOT NULL,
    brand_terms text[] NOT NULL DEFAULT '{}' CHECK (cardinality(brand_terms) <= 20),
    min_impressions int NOT NULL DEFAULT 100 CHECK (min_impressions BETWEEN 1 AND 1000000),
    authorized_at timestamptz NOT NULL DEFAULT now(),
    last_synced_at timestamptz,
    finalized_through date,
    checked_at timestamptz,
    next_sync_at timestamptz NOT NULL DEFAULT now(),
    lease_id uuid UNIQUE,
    lease_until timestamptz,
    failures int NOT NULL DEFAULT 0,
    status text NOT NULL DEFAULT 'active' CHECK (status IN ('active','retry','reauthorize')),
    UNIQUE (tenant_root_id,business_id,client_id)
);
CREATE INDEX analytics_search_connection_due_idx
    ON analytics_search_connection(next_sync_at,client_id) WHERE status <> 'reauthorize';

CREATE TABLE analytics_search_oauth (
    client_id uuid PRIMARY KEY REFERENCES telemetry_client(id) ON DELETE CASCADE,
    business_id uuid NOT NULL,
    tenant_root_id uuid NOT NULL,
    authorization_root uuid NOT NULL,
    started_by uuid NOT NULL,
    attempt_id uuid NOT NULL,
    state_hash bytea UNIQUE,
    verifier_ref text NOT NULL,
    candidate_ref text,
    expires_at timestamptz NOT NULL
);

CREATE TABLE analytics_search_day (
    tenant_root_id uuid NOT NULL,
    business_id uuid NOT NULL,
    client_id uuid NOT NULL,
    day date NOT NULL,
    page_capped boolean NOT NULL,
    query_capped boolean NOT NULL,
    traffic_covered boolean NOT NULL,
    unmapped_visits bigint NOT NULL,
    PRIMARY KEY (tenant_root_id,business_id,client_id,day),
    CONSTRAINT analytics_search_day_connection_fk FOREIGN KEY (tenant_root_id,business_id,client_id)
      REFERENCES analytics_search_connection(tenant_root_id,business_id,client_id) ON DELETE CASCADE DEFERRABLE
);

CREATE TABLE analytics_search_row (
    tenant_root_id uuid NOT NULL,
    business_id uuid NOT NULL,
    client_id uuid NOT NULL,
    day date NOT NULL,
    kind text NOT NULL CHECK (kind IN ('page','query','visit','conversion')),
    origin text NOT NULL,
    path text NOT NULL,
    country text NOT NULL,
    query text NOT NULL DEFAULT '',
    goal_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    clicks bigint NOT NULL DEFAULT 0,
    impressions bigint NOT NULL DEFAULT 0,
    position_weight double precision NOT NULL DEFAULT 0,
    visits bigint NOT NULL DEFAULT 0,
    conversions bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_root_id,business_id,client_id,day,kind,origin,path,country,query,goal_id),
    CONSTRAINT analytics_search_row_day_fk FOREIGN KEY (tenant_root_id,business_id,client_id,day)
      REFERENCES analytics_search_day(tenant_root_id,business_id,client_id,day) ON DELETE CASCADE DEFERRABLE
);

-- Authorizations and the data imported under them must never cross an ownership transfer. Keep
-- the same inventory and drain fence as other telemetry tables. The client trigger below clears
-- these rows before any site/tenant move can expose them under the new owner.
DO $$
DECLARE relation text;
BEGIN
    FOREACH relation IN ARRAY ARRAY[
        'analytics_search_connection','analytics_search_oauth','analytics_search_day','analytics_search_row']
    LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY',relation);
        EXECUTE format('CREATE TRIGGER tenant_merge_write_fence BEFORE INSERT OR UPDATE OR DELETE ON %I
            FOR EACH ROW EXECUTE FUNCTION tenant_merge_write_fence()',relation);
        INSERT INTO tenant_merge_manifest(table_name,module,strategy,inventory_version)
        VALUES (relation,'telemetry','drain_fence_then_rewrite',1);

    END LOOP;
END $$;

CREATE POLICY analytics_search_connection_rls ON analytics_search_connection FOR SELECT TO manyforge_app
    USING (authorization_root=tenant_root_id AND
        business_id IN (SELECT business_id FROM businesses_with_permission(current_principal(),'telemetry.read')));
CREATE POLICY analytics_search_oauth_rls ON analytics_search_oauth FOR SELECT TO manyforge_app USING (false);
CREATE POLICY analytics_search_day_rls ON analytics_search_day FOR SELECT TO manyforge_app USING (
    EXISTS (SELECT 1 FROM analytics_search_connection c WHERE
        (c.tenant_root_id,c.business_id,c.client_id)=(analytics_search_day.tenant_root_id,analytics_search_day.business_id,analytics_search_day.client_id))
);
CREATE POLICY analytics_search_row_rls ON analytics_search_row FOR SELECT TO manyforge_app USING (
    EXISTS (SELECT 1 FROM analytics_search_connection c WHERE
        (c.tenant_root_id,c.business_id,c.client_id)=(analytics_search_row.tenant_root_id,analytics_search_row.business_id,analytics_search_row.client_id))
);

-- The application can read report data and metadata under RLS. Only the narrowly scoped
-- authorization and worker functions return sealed material.
GRANT SELECT (client_id,business_id,tenant_root_id,property,brand_terms,min_impressions,
    status,authorized_at,last_synced_at,finalized_through) ON analytics_search_connection TO manyforge_app;
GRANT SELECT ON analytics_search_day,analytics_search_row TO manyforge_app;

CREATE FUNCTION analytics_search_reset_client() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=public AS $$
BEGIN
    IF NEW.business_id <> OLD.business_id OR NEW.status <> 'active' OR NEW.revoked_at IS NOT NULL THEN
        DELETE FROM analytics_search_oauth WHERE client_id=OLD.id;
        DELETE FROM analytics_search_connection WHERE client_id=OLD.id;
    END IF;
    RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION analytics_search_reset_client() FROM PUBLIC;
CREATE TRIGGER analytics_search_reset_client BEFORE UPDATE OF business_id,tenant_root_id,status,revoked_at
    ON telemetry_client FOR EACH ROW
    WHEN (OLD.kind='analytics' AND
        (OLD.business_id IS DISTINCT FROM NEW.business_id OR OLD.tenant_root_id IS DISTINCT FROM NEW.tenant_root_id
         OR OLD.status IS DISTINCT FROM NEW.status OR OLD.revoked_at IS DISTINCT FROM NEW.revoked_at))
    EXECUTE FUNCTION analytics_search_reset_client();

-- Whole-tenant cutover rewrites the scoped rows and verifies their counts.
-- Preserve those counts while erasing credentials and denying report access
-- through authorization_root. The ordinary retention sweep removes the expired rows.
CREATE FUNCTION analytics_search_erase_grant_on_merge() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME='analytics_search_connection' THEN
        NEW.refresh_ref := '';
        NEW.lease_id := NULL;
        NEW.lease_until := NULL;
        NEW.status := 'reauthorize';
    ELSE
        NEW.state_hash := NULL;
        NEW.candidate_ref := NULL;
        NEW.verifier_ref := '';
        NEW.expires_at := now();
    END IF;
    RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION analytics_search_erase_grant_on_merge() FROM PUBLIC;
CREATE TRIGGER analytics_search_erase_grant_on_merge BEFORE UPDATE OF tenant_root_id
    ON analytics_search_connection FOR EACH ROW
    WHEN (OLD.tenant_root_id IS DISTINCT FROM NEW.tenant_root_id)
    EXECUTE FUNCTION analytics_search_erase_grant_on_merge();
CREATE TRIGGER analytics_search_erase_grant_on_merge BEFORE UPDATE OF tenant_root_id
    ON analytics_search_oauth FOR EACH ROW
    WHEN (OLD.tenant_root_id IS DISTINCT FROM NEW.tenant_root_id)
    EXECUTE FUNCTION analytics_search_erase_grant_on_merge();

CREATE FUNCTION analytics_search_scope(p_business uuid,p_site uuid)
RETURNS uuid LANGUAGE sql SECURITY DEFINER SET search_path=public AS $$
    SELECT analytics_lock_goal_site(p_business,p_site)
$$;

CREATE FUNCTION analytics_search_start(p_business uuid,p_site uuid,p_attempt uuid,p_hash bytea,p_verifier text)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=public AS $$
DECLARE root uuid;
BEGIN
    root := analytics_lock_goal_site(p_business,p_site);
    IF root IS NULL THEN RETURN false; END IF;
    INSERT INTO analytics_search_oauth(client_id,business_id,tenant_root_id,authorization_root,started_by,attempt_id,state_hash,verifier_ref,expires_at)
    VALUES (p_site,p_business,root,root,current_principal(),p_attempt,p_hash,p_verifier,now()+interval '10 minutes')
    ON CONFLICT (client_id) DO UPDATE SET
        authorization_root=excluded.authorization_root,started_by=excluded.started_by,attempt_id=excluded.attempt_id,state_hash=excluded.state_hash,
        verifier_ref=excluded.verifier_ref,candidate_ref=NULL,expires_at=excluded.expires_at
    WHERE (analytics_search_oauth.tenant_root_id,analytics_search_oauth.business_id)=(root,p_business);
    RETURN FOUND;
END $$;

-- Authenticate the callback with the same ManyForge principal that began it. A single
-- atomic consumption precedes exchange, and permission is checked again when saving.
CREATE FUNCTION analytics_search_consume(p_hash bytea)
RETURNS TABLE(business_id uuid,client_id uuid,tenant_root_id uuid,attempt_id uuid,verifier_ref text)
LANGUAGE sql SECURITY DEFINER SET search_path=public AS $$
    UPDATE analytics_search_oauth o SET state_hash=NULL,verifier_ref=''
    FROM (
        SELECT q.client_id,q.attempt_id,q.verifier_ref
        FROM analytics_search_oauth q
        JOIN telemetry_client t ON (t.id,t.business_id,t.tenant_root_id)=(q.client_id,q.business_id,q.tenant_root_id)
        WHERE q.authorization_root=q.tenant_root_id AND q.state_hash=p_hash AND q.started_by=current_principal() AND q.expires_at>now()
          AND t.kind='analytics' AND t.status='active' AND t.revoked_at IS NULL
          AND q.business_id IN (SELECT business_id FROM businesses_with_permission(current_principal(),'telemetry.write'))
        FOR UPDATE OF q
    ) found
    WHERE o.client_id=found.client_id AND o.attempt_id=found.attempt_id AND o.state_hash=p_hash
    RETURNING o.business_id,o.client_id,o.tenant_root_id,o.attempt_id,found.verifier_ref
$$;

CREATE FUNCTION analytics_search_save_candidate(p_business uuid,p_site uuid,p_attempt uuid,p_ref text)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=public AS $$
DECLARE root uuid;
BEGIN
    root := analytics_lock_goal_site(p_business,p_site);
    UPDATE analytics_search_oauth SET candidate_ref=p_ref,expires_at=now()+interval '15 minutes'
    WHERE (tenant_root_id,business_id,client_id,attempt_id)=(root,p_business,p_site,p_attempt)
      AND started_by=current_principal() AND state_hash IS NULL AND candidate_ref IS NULL AND expires_at>now();
    RETURN FOUND;
END $$;

CREATE FUNCTION analytics_search_candidate(p_business uuid,p_site uuid)
RETURNS TABLE(tenant_root_id uuid,attempt_id uuid,candidate_ref text)
LANGUAGE sql SECURITY DEFINER SET search_path=public AS $$
    SELECT o.tenant_root_id,o.attempt_id,o.candidate_ref
    FROM analytics_search_oauth o
    JOIN telemetry_client t ON (t.id,t.business_id,t.tenant_root_id)=(o.client_id,o.business_id,o.tenant_root_id)
    WHERE o.business_id=p_business AND o.client_id=p_site AND o.started_by=current_principal()
      AND o.authorization_root=o.tenant_root_id AND o.candidate_ref IS NOT NULL AND o.expires_at>now()
      AND t.kind='analytics' AND t.status='active' AND t.revoked_at IS NULL
      AND o.business_id IN (SELECT business_id FROM businesses_with_permission(current_principal(),'telemetry.write'))
$$;

CREATE FUNCTION analytics_search_activate(p_business uuid,p_site uuid,p_attempt uuid,p_property text,
    p_origin text,p_prefix text,p_ref text)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=public AS $$
DECLARE
    root uuid;
BEGIN
    root := analytics_lock_goal_site(p_business,p_site);
    DELETE FROM analytics_search_oauth
    WHERE (tenant_root_id,business_id,client_id,attempt_id)=(root,p_business,p_site,p_attempt)
      AND authorization_root=root AND started_by=current_principal() AND expires_at>now() AND candidate_ref IS NOT NULL;
    IF NOT FOUND THEN RETURN false; END IF;

    -- Match the worker's connection-before-day locking order.
    IF EXISTS (SELECT 1 FROM analytics_search_connection
               WHERE (tenant_root_id,business_id,client_id)=(root,p_business,p_site)
                 AND (property<>p_property OR authorization_root<>root) FOR UPDATE) THEN
        DELETE FROM analytics_search_day WHERE (tenant_root_id,business_id,client_id)=(root,p_business,p_site);
    END IF;
    INSERT INTO analytics_search_connection(
        tenant_root_id,business_id,client_id,authorization_root,grant_id,property,property_origin,property_prefix,refresh_ref)
    VALUES (root,p_business,p_site,root,p_attempt,p_property,p_origin,p_prefix,p_ref)
    ON CONFLICT (client_id) DO UPDATE SET
        authorization_root=root,grant_id=excluded.grant_id, property=excluded.property,property_origin=excluded.property_origin,
        property_prefix=excluded.property_prefix,refresh_ref=excluded.refresh_ref,authorized_at=now(),
        brand_terms=CASE WHEN analytics_search_connection.authorization_root=root
                         THEN analytics_search_connection.brand_terms ELSE '{}' END,
        min_impressions=CASE WHEN analytics_search_connection.authorization_root=root
                             THEN analytics_search_connection.min_impressions ELSE 100 END,
        next_sync_at=now(),lease_id=NULL,lease_until=NULL,checked_at=NULL,failures=0,status='active',
        last_synced_at=CASE WHEN analytics_search_connection.property=p_property AND analytics_search_connection.authorization_root=root
                            THEN analytics_search_connection.last_synced_at END,
        finalized_through=CASE WHEN analytics_search_connection.property=p_property AND analytics_search_connection.authorization_root=root
                               THEN analytics_search_connection.finalized_through END
    WHERE (analytics_search_connection.tenant_root_id,analytics_search_connection.business_id)=(root,p_business);
    RETURN FOUND;
END $$;

CREATE FUNCTION analytics_search_edit(p_business uuid,p_site uuid,p_terms text[],p_min int)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=public AS $$
DECLARE root uuid;
BEGIN
    root := analytics_lock_goal_site(p_business,p_site);
    UPDATE analytics_search_connection SET brand_terms=p_terms,min_impressions=p_min
    WHERE (tenant_root_id,business_id,client_id,authorization_root)=(root,p_business,p_site,root);
    RETURN FOUND;
END $$;

CREATE FUNCTION analytics_search_disconnect(p_business uuid,p_site uuid)
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=public AS $$
DECLARE root uuid;
BEGIN
    root := analytics_lock_goal_site(p_business,p_site);
    IF root IS NULL THEN RETURN false; END IF;
    DELETE FROM analytics_search_oauth WHERE (tenant_root_id,business_id,client_id)=(root,p_business,p_site);
    DELETE FROM analytics_search_connection WHERE (tenant_root_id,business_id,client_id)=(root,p_business,p_site);
    RETURN true;
END $$;

-- A lease expires after a process crash. It is invalidated on disconnect, property
-- selection, and ownership change. Network calls run outside of transactions.
CREATE FUNCTION analytics_search_claim()
RETURNS TABLE(tenant_root_id uuid,business_id uuid,client_id uuid,grant_id uuid,lease_id uuid,
              property text,refresh_ref text,checked_at timestamptz)
LANGUAGE sql SECURITY DEFINER SET search_path=public AS $$
    UPDATE analytics_search_connection c
    SET lease_id=gen_random_uuid(),lease_until=now()+interval '4 minutes'
    FROM (
        SELECT x.client_id FROM analytics_search_connection x
        JOIN telemetry_client t ON (t.id,t.business_id,t.tenant_root_id)=(x.client_id,x.business_id,x.tenant_root_id)
        WHERE x.next_sync_at<=now() AND (x.lease_until IS NULL OR x.lease_until<now())
          AND x.authorization_root=x.tenant_root_id AND x.status<>'reauthorize' AND t.status='active' AND t.revoked_at IS NULL
          AND tenant_merge_root_write_allowed(x.tenant_root_id)
        ORDER BY x.next_sync_at,x.client_id LIMIT 1 FOR UPDATE OF x SKIP LOCKED
    ) due WHERE c.client_id=due.client_id
    RETURNING c.tenant_root_id,c.business_id,c.client_id,c.grant_id,c.lease_id,c.property,
              c.refresh_ref,c.checked_at
$$;

CREATE FUNCTION analytics_search_next(p_lease uuid,p_final date,p_checked boolean)
RETURNS date LANGUAGE plpgsql SECURITY DEFINER SET search_path=public AS $$
DECLARE
    c analytics_search_connection%ROWTYPE;
    target date;
    oldest date := (now() AT TIME ZONE 'America/Los_Angeles')::date-89;
BEGIN
    SELECT * INTO c FROM analytics_search_connection WHERE lease_id=p_lease AND lease_until>now() AND authorization_root=tenant_root_id FOR UPDATE;
    IF NOT FOUND THEN RETURN NULL; END IF;
    IF p_checked THEN
        c.finalized_through := greatest(c.finalized_through,p_final);
        UPDATE analytics_search_connection SET finalized_through=c.finalized_through,checked_at=now()
        WHERE client_id=c.client_id;
    END IF;

    SELECT d.day::date INTO target
    FROM generate_series(least(c.finalized_through,(now() AT TIME ZONE 'America/Los_Angeles')::date-1)::timestamp,
                         oldest::timestamp,interval '-1 day') d(day)
    WHERE c.finalized_through IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM analytics_search_day s
        WHERE (s.tenant_root_id,s.business_id,s.client_id,s.day)=(c.tenant_root_id,c.business_id,c.client_id,d.day::date)
    )
    ORDER BY d.day DESC LIMIT 1;

    IF target IS NULL THEN
        UPDATE analytics_search_connection SET lease_id=NULL,lease_until=NULL,failures=0,
            status='active',next_sync_at=now()+interval '6 hours' WHERE client_id=c.client_id;
    END IF;
    RETURN target;
END $$;

CREATE FUNCTION analytics_search_rotate(p_lease uuid,p_ref text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=public AS $$
BEGIN
    UPDATE analytics_search_connection SET refresh_ref=p_ref WHERE lease_id=p_lease AND lease_until>now()
        AND authorization_root=tenant_root_id;
    RETURN FOUND;
END $$;

CREATE FUNCTION analytics_search_failed(p_lease uuid,p_reauthorize boolean)
RETURNS void LANGUAGE sql SECURITY DEFINER SET search_path=public AS $$
    UPDATE analytics_search_connection SET lease_id=NULL,lease_until=NULL,failures=least(failures+1,10),
        status=CASE WHEN p_reauthorize THEN 'reauthorize' ELSE 'retry' END,
        next_sync_at=now()+make_interval(mins => (2 ^ least(failures,8))::int)
    WHERE lease_id=p_lease
$$;

-- A Pacific day may contain entries from two UTC visitor-days. Select the first
-- human pageview over each entire UTC day before applying the Pacific bounds.
-- Later hits are eligible only inside that entry's UTC visitor-day.
CREATE FUNCTION analytics_search_project(p_root uuid,p_business uuid,p_site uuid,p_day date,
    p_origin text,p_prefix text,p_google_hosts text[])
RETURNS bigint LANGUAGE plpgsql SECURITY DEFINER
SET search_path=public SET enable_nestloop=off SET enable_mergejoin=off SET jit=off
SET work_mem='32MB' AS $$
DECLARE
    lo timestamptz := p_day::timestamp AT TIME ZONE 'America/Los_Angeles';
    hi timestamptz := (p_day+1)::timestamp AT TIME ZONE 'America/Los_Angeles';
    utc_lo timestamptz := date_trunc('day',lo AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
    utc_hi timestamptz := (date_trunc('day',(hi-interval '1 microsecond') AT TIME ZONE 'UTC')
                            AT TIME ZONE 'UTC') + interval '24 hours';
    unmapped bigint;
BEGIN
    WITH events AS MATERIALIZED (
        SELECT id,visitor_hash,ingested_at,occurred_at,(occurred_at AT TIME ZONE 'UTC')::date AS utc_day,
               name,path,referrer_host,country,acquisition_source,acquisition_channel,browser_origin,utm_source,utm_medium
        FROM analytics_event
        WHERE (tenant_root_id,business_id,client_id)=(p_root,p_business,p_site)
          AND ingested_at>=utc_lo AND ingested_at<utc_hi
          AND (occurred_at AT TIME ZONE 'UTC')::date=(ingested_at AT TIME ZONE 'UTC')::date
          AND acquisition_source IS NOT NULL AND visitor_hash IS NOT NULL AND NOT is_bot
    ), entries AS MATERIALIZED (
        SELECT DISTINCT ON (utc_day,visitor_hash) *
        FROM events
        WHERE acquisition_source='browser' AND name='pageview' AND acquisition_channel IS NOT NULL
        ORDER BY utc_day,visitor_hash,occurred_at,ingested_at,id
    ), google_visits AS MATERIALIZED (
        SELECT *, coalesce(path,'/') AS landing_path,
               split_part(split_part(browser_origin,'://',2),':',1) AS host
        FROM entries
        WHERE occurred_at>=lo AND occurred_at<hi AND acquisition_channel='organic_search'
          AND (regexp_replace(lower(referrer_host),'^www\.','')=ANY(p_google_hosts)
               OR (referrer_host IS NULL AND lower(utm_source)='google' AND lower(utm_medium) IN ('organic','organic_search')))
    ), visits AS MATERIALIZED (
        SELECT * FROM google_visits
        WHERE CASE WHEN p_prefix='' THEN host=p_origin OR right(host,length(p_origin)+1)='.'||p_origin
                   ELSE browser_origin=p_origin AND
                       (left(landing_path,length(p_prefix))=p_prefix OR landing_path=rtrim(p_prefix,'/'))
              END
    ), definitions AS MATERIALIZED (
        SELECT g.id,g.kind,g.matcher,NULL::text AS second_kind,NULL::text AS second_matcher,
               g.enabled_at,coalesce(g.archived_at,'infinity') AS ends_at
        FROM analytics_goal g
        WHERE (g.tenant_root_id,g.business_id,g.client_id)=(p_root,p_business,p_site)
          AND g.enabled_at<hi AND coalesce(g.archived_at,'infinity')>lo
        UNION ALL
        SELECT f.id,a.kind,a.matcher,b.kind,b.matcher,greatest(f.enabled_at,a.enabled_at,b.enabled_at),
               least(coalesce(f.archived_at,'infinity'),coalesce(a.archived_at,'infinity'),coalesce(b.archived_at,'infinity'))
        FROM analytics_funnel f
        JOIN analytics_goal a ON (a.tenant_root_id,a.business_id,a.client_id,a.id)=(p_root,p_business,p_site,f.first_goal_id)
        JOIN analytics_goal b ON (b.tenant_root_id,b.business_id,b.client_id,b.id)=(p_root,p_business,p_site,f.second_goal_id)
        WHERE (f.tenant_root_id,f.business_id,f.client_id)=(p_root,p_business,p_site)
          AND f.enabled_at<hi AND coalesce(f.archived_at,'infinity')>lo
    ), matches AS MATERIALIZED (
        SELECT v.utc_day,v.visitor_hash,v.browser_origin,v.landing_path,coalesce(v.country,'') AS country,
               d.id AS goal_id,rule.step,e.occurred_at,e.ingested_at,e.id
        FROM visits v JOIN events e USING (utc_day,visitor_hash)
        CROSS JOIN definitions d
        CROSS JOIN LATERAL (VALUES (1,d.kind,d.matcher),(2,d.second_kind,d.second_matcher)) rule(step,kind,matcher)
        WHERE (e.occurred_at,e.ingested_at,e.id)>=(v.occurred_at,v.ingested_at,v.id)
          AND v.occurred_at>=d.enabled_at AND e.occurred_at<d.ends_at
          AND (CASE WHEN e.name='pageview' THEN 'pageview' ELSE 'event' END,
               CASE WHEN e.name='pageview' THEN e.path ELSE e.name END)=(rule.kind,rule.matcher)
    ), earliest_first AS (
        SELECT DISTINCT ON (utc_day,visitor_hash,goal_id) *
        FROM matches WHERE step=1
        ORDER BY utc_day,visitor_hash,goal_id,occurred_at,ingested_at,id
    ), latest_second AS (
        SELECT DISTINCT ON (utc_day,visitor_hash,goal_id) *
        FROM matches WHERE step=2
        ORDER BY utc_day,visitor_hash,goal_id,occurred_at DESC,ingested_at DESC,id DESC
    ), visit_rows AS (
        INSERT INTO analytics_search_row(tenant_root_id,business_id,client_id,day,kind,origin,path,country,visits)
        SELECT p_root,p_business,p_site,p_day,'visit',browser_origin,landing_path,coalesce(country,''),count(*)
        FROM visits GROUP BY browser_origin,landing_path,coalesce(country,'')
    ), conversion_rows AS (
        INSERT INTO analytics_search_row(tenant_root_id,business_id,client_id,day,kind,origin,path,country,goal_id,conversions)
        SELECT p_root,p_business,p_site,p_day,'conversion',a.browser_origin,a.landing_path,a.country,a.goal_id,count(*)
        FROM earliest_first a JOIN definitions d ON d.id=a.goal_id
        LEFT JOIN latest_second b USING (utc_day,visitor_hash,goal_id)
        WHERE d.second_kind IS NULL OR (b.occurred_at,b.ingested_at,b.id)>(a.occurred_at,a.ingested_at,a.id)
        GROUP BY a.browser_origin,a.landing_path,a.country,a.goal_id
    )
    SELECT count(*) INTO unmapped FROM google_visits WHERE browser_origin IS NULL;
    RETURN unmapped;
END $$;
REVOKE ALL ON FUNCTION analytics_search_project(uuid,uuid,uuid,date,text,text,text[]) FROM PUBLIC;

CREATE FUNCTION analytics_search_finish(p_lease uuid,p_day date,p_page_cap boolean,p_query_cap boolean,
    p_rows jsonb,p_google_hosts text[])
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=public AS $$
DECLARE
    c analytics_search_connection%ROWTYPE;
    covered boolean;
    unknown_count bigint := 0;
    oldest date := (now() AT TIME ZONE 'America/Los_Angeles')::date-89;
    lo timestamptz := p_day::timestamp AT TIME ZONE 'America/Los_Angeles';
    hi timestamptz := (p_day+1)::timestamp AT TIME ZONE 'America/Los_Angeles';
BEGIN
    SELECT * INTO c FROM analytics_search_connection WHERE lease_id=p_lease AND lease_until>now() AND authorization_root=tenant_root_id FOR UPDATE;
    IF NOT FOUND THEN RETURN false; END IF;
    IF p_day<oldest OR p_day>c.finalized_through OR
       (date_trunc('day',hi AT TIME ZONE 'UTC') AT TIME ZONE 'UTC') + interval '24 hours'>now()
    THEN RETURN false; END IF;

    SELECT lo>=watermark_ingested_at AND
           lo>=(((now() AT TIME ZONE 'UTC')::date-89)::timestamp AT TIME ZONE 'UTC')
    INTO STRICT covered
    FROM rollup_state WHERE rollup_name='analytics_search_origin_coverage';

    -- Replace the entire day transactionally. Clearing a property or replacing a
    -- grant invalidates its lease, so an import cannot restore disconnected data.
    DELETE FROM analytics_search_day
    WHERE (tenant_root_id,business_id,client_id,day)=(c.tenant_root_id,c.business_id,c.client_id,p_day);
    INSERT INTO analytics_search_day VALUES
        (c.tenant_root_id,c.business_id,c.client_id,p_day,p_page_cap,p_query_cap,covered,0);
    INSERT INTO analytics_search_row(tenant_root_id,business_id,client_id,day,kind,origin,path,country,query,
        clicks,impressions,position_weight)
    SELECT c.tenant_root_id,c.business_id,c.client_id,p_day,r.kind,r.origin,r.path,r.country,r.query,
           r.clicks,r.impressions,r.position_weight
    FROM jsonb_to_recordset(p_rows) AS r(kind text,origin text,path text,country text,query text,
        clicks bigint,impressions bigint,position_weight double precision);
    IF covered THEN
        unknown_count := analytics_search_project(c.tenant_root_id,c.business_id,c.client_id,p_day,
                                                   c.property_origin,c.property_prefix,p_google_hosts);
        UPDATE analytics_search_day SET unmapped_visits=unknown_count
        WHERE (tenant_root_id,business_id,client_id,day)=(c.tenant_root_id,c.business_id,c.client_id,p_day);
    END IF;

    UPDATE analytics_search_connection SET lease_id=NULL,lease_until=NULL,failures=0,status='active',
        last_synced_at=now(),next_sync_at=now()+interval '1 second' WHERE client_id=c.client_id;
    RETURN true;
END $$;

CREATE INDEX analytics_search_oauth_expiry_idx ON analytics_search_oauth(expires_at);
CREATE INDEX analytics_search_day_retention_idx ON analytics_search_day(day);
CREATE FUNCTION analytics_search_prune() RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path=public AS $$
    DELETE FROM analytics_search_oauth WHERE expires_at<now() AND tenant_merge_root_write_allowed(tenant_root_id);
    DELETE FROM analytics_search_connection WHERE authorization_root<>tenant_root_id
        AND tenant_merge_root_write_allowed(tenant_root_id);
    DELETE FROM analytics_search_day WHERE day<(now() AT TIME ZONE 'America/Los_Angeles')::date-89
        AND tenant_merge_root_write_allowed(tenant_root_id);
$$;

REVOKE ALL ON FUNCTION
    analytics_search_scope(uuid,uuid),analytics_search_start(uuid,uuid,uuid,bytea,text),analytics_search_consume(bytea),
    analytics_search_save_candidate(uuid,uuid,uuid,text),analytics_search_candidate(uuid,uuid),
    analytics_search_activate(uuid,uuid,uuid,text,text,text,text),analytics_search_edit(uuid,uuid,text[],int),
    analytics_search_disconnect(uuid,uuid),analytics_search_claim(),analytics_search_next(uuid,date,boolean),
    analytics_search_rotate(uuid,text),analytics_search_failed(uuid,boolean),analytics_search_finish(uuid,date,boolean,boolean,jsonb,text[]),
    analytics_search_prune() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION
    analytics_search_scope(uuid,uuid),analytics_search_start(uuid,uuid,uuid,bytea,text),analytics_search_consume(bytea),
    analytics_search_save_candidate(uuid,uuid,uuid,text),analytics_search_candidate(uuid,uuid),
    analytics_search_activate(uuid,uuid,uuid,text,text,text,text),analytics_search_edit(uuid,uuid,text[],int),
    analytics_search_disconnect(uuid,uuid),analytics_search_claim(),analytics_search_next(uuid,date,boolean),
    analytics_search_rotate(uuid,text),analytics_search_failed(uuid,boolean),analytics_search_finish(uuid,date,boolean,boolean,jsonb,text[]),
    analytics_search_prune() TO manyforge_app;

-- Preserve the public collection contract. The accepted Origin is already available here.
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
         acquisition_source, acquisition_channel, browser_origin)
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
        nullif(p_country, ''), 'browser', nullif(p_channel, ''),
        CASE WHEN p_origin ~ '^https?://[a-z0-9][a-z0-9.-]*\.[a-z][a-z0-9-]*(:[0-9]+)?$' THEN p_origin END);
    RETURN 1;
END; $$;

COMMIT;
