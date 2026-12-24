-- Lock the inbound address and both identities while a worker sends or a
-- portal transaction reserves/finalizes a proof. A configured SES route stays
-- visible if its sender becomes invalid, so dispatch cannot use shared mail.
CREATE FUNCTION get_support_identity(p_business_id uuid, p_tenant_root_id uuid)
RETURNS TABLE (sender_id uuid, from_address text, sender_status text, inbound_address text, provider text)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
    route record;
    profile record;
BEGIN
    SELECT ed.id, ed.domain, ed.support_provider, ed.verified_at, ed.ses_ready_at,
           ia.address, ia.send_as
      INTO route
      FROM email_domain ed
      JOIN inbound_address ia ON ia.email_domain_id = ed.id
        AND ia.business_id = ed.business_id AND ia.tenant_root_id = ed.tenant_root_id
     WHERE ed.business_id = p_business_id AND ed.tenant_root_id = p_tenant_root_id
       AND ia.kind = 'custom' AND ed.mode = 'provider_route'
       AND (ed.support_provider <> 'legacy' OR (ed.verified_at IS NOT NULL AND EXISTS (
           SELECT 1 FROM mailing_sending_profile p WHERE p.business_id = ed.business_id
             AND p.tenant_root_id = ed.tenant_root_id AND p.mode = 'resend'
       )))
     ORDER BY (ed.support_provider <> 'legacy') DESC, ia.created_at, ia.id
     LIMIT 1 FOR SHARE OF ed, ia;
    IF NOT FOUND THEN
        RETURN;
    END IF;

    sender_id := route.id;
    inbound_address := route.address;
    from_address := route.address;
    sender_status := 'unverified';
    provider := CASE WHEN route.support_provider = 'legacy' THEN 'resend' ELSE route.support_provider END;

    IF route.verified_at IS NULL OR lower(split_part(route.address::text, '@', 2)) <> lower(route.domain::text) THEN
        RETURN NEXT;
        RETURN;
    END IF;
    IF provider = 'managed_ses' THEN
        -- A profile verified by a different provider cannot authorize a
        -- shared AWS identity. Both domains require current local ownership.
        IF route.ses_ready_at IS NOT NULL THEN
            IF route.send_as IS NOT NULL THEN
                PERFORM 1 FROM email_domain ed
                 WHERE ed.business_id = p_business_id AND ed.tenant_root_id = p_tenant_root_id
                   AND ed.verified_at IS NOT NULL AND ed.ses_ready_at IS NOT NULL
                   AND lower(ed.domain::text) = lower(split_part(route.send_as::text, '@', 2))
                 FOR SHARE;
                IF NOT FOUND THEN
                    RETURN NEXT;
                    RETURN;
                END IF;
                from_address := route.send_as;
            END IF;
            sender_status := 'verified';
        END IF;
    ELSE
        SELECT p.id, p.status, p.from_email INTO profile FROM mailing_sending_profile p
         WHERE p.business_id = p_business_id AND p.tenant_root_id = p_tenant_root_id
           AND p.mode::text = provider AND NOT p.managed_ses
         FOR SHARE;
        IF FOUND THEN
            sender_id := profile.id;
            sender_status := profile.status;
            IF route.send_as IS NOT NULL AND profile.status = 'verified'
               AND lower(split_part(profile.from_email::text, '@', 2)) = lower(split_part(route.send_as::text, '@', 2)) THEN
                from_address := route.send_as;
            END IF;
        END IF;
    END IF;
    RETURN NEXT;
END;
$$;
REVOKE ALL ON FUNCTION get_support_identity(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION get_support_identity(uuid, uuid) TO manyforge_app;

-- SES replaces the RFC Message-ID on delivery. Keep the original ID for
-- retries and look up aliases by business without assuming a region suffix.
ALTER TABLE ticket_message ADD COLUMN ses_message_id text;
CREATE INDEX ticket_message_ses_id_idx ON ticket_message (business_id, ses_message_id)
    WHERE ses_message_id IS NOT NULL;

CREATE FUNCTION record_support_ses_id(p_business_id uuid, p_tenant_root_id uuid, p_message_id uuid, p_ses_id text)
RETURNS void LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
    UPDATE ticket_message SET ses_message_id = p_ses_id
     WHERE id = p_message_id AND business_id = p_business_id AND tenant_root_id = p_tenant_root_id
       AND direction = 'outbound' AND delivery_state = 'pending' AND ses_message_id IS NULL
       AND length(p_ses_id) BETWEEN 1 AND 256 AND p_ses_id ~ '^[A-Za-z0-9._-]+$';
$$;
REVOKE ALL ON FUNCTION record_support_ses_id(uuid, uuid, uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION record_support_ses_id(uuid, uuid, uuid, text) TO manyforge_app;

CREATE FUNCTION support_ses_thread_refs(p_business_id uuid, p_tenant_root_id uuid, p_refs text[])
RETURNS text[] LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT ARRAY(
        SELECT tm.message_id FROM ticket_message tm
         WHERE tm.business_id = p_business_id AND tm.tenant_root_id = p_tenant_root_id
           AND tm.direction = 'outbound' AND tm.ses_message_id IN (
              SELECT split_part(ref, '@', 1) FROM unnest(p_refs) ref
               WHERE ref ~* '^[A-Za-z0-9._-]+@([A-Za-z0-9-]+[.])*amazonses[.]com([.]cn)?$'
           )
    );
$$;
REVOKE ALL ON FUNCTION support_ses_thread_refs(uuid, uuid, text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION support_ses_thread_refs(uuid, uuid, text[]) TO manyforge_app;

-- Check again on each send, including cache hits and background sends. A NULL
-- profile is reserved for support, which also locks its route at dispatch.
CREATE FUNCTION managed_ses_authorize(p_profile uuid, p_business uuid, p_route uuid, p_from text, p_region text,
    p_topic text, p_set text, p_limit integer, p_business_limit integer)
RETURNS text LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
    biz uuid;
    bucket text;
    tick timestamptz := date_trunc('second',clock_timestamp());
BEGIN
    SELECT d.business_id INTO biz FROM email_domain d
    WHERE d.domain = split_part(p_from, '@', 2)::citext
      AND d.verified_at IS NOT NULL AND d.ses_ready_at IS NOT NULL AND d.ses_region = p_region
      AND mailing_business_operational(d.business_id, d.tenant_root_id)
      AND tenant_merge_root_write_allowed(d.tenant_root_id)
      AND ((p_profile IS NULL AND p_business=d.business_id AND EXISTS (
          SELECT 1 FROM get_support_identity(d.business_id,d.tenant_root_id) i
          WHERE i.provider='managed_ses' AND i.sender_status='verified' AND i.sender_id=p_route
            AND i.from_address::citext=p_from::citext
      )) OR EXISTS (
          SELECT 1 FROM mailing_sending_profile p
          WHERE p.id = p_profile AND p.business_id = d.business_id AND p.tenant_root_id = d.tenant_root_id
          AND p.mode = 'ses' AND p.managed_ses AND p.from_email = p_from::citext
          AND p.ses_region = p_region AND p.sns_topic_arn = p_topic AND p.ses_configuration_set = p_set
          AND p.status = 'verified' AND p.feedback_status = 'ready'
      ));
    IF biz IS NULL OR NOT EXISTS (SELECT 1 FROM managed_ses_topic WHERE arn = p_topic AND confirmed)
        THEN RETURN 'denied'; END IF;

    FOREACH bucket IN ARRAY ARRAY['business:'||biz::text, 'account'] LOOP
        INSERT INTO managed_ses_budget AS b(scope,window_start,used) VALUES (bucket,tick,1)
        ON CONFLICT (scope) DO UPDATE SET window_start = tick,
            used = CASE WHEN b.window_start < tick THEN 1 ELSE b.used + 1 END
        WHERE b.window_start < tick OR (b.window_start = tick AND
            b.used < CASE WHEN bucket = 'account' THEN p_limit ELSE p_business_limit END);
        IF NOT FOUND THEN RETURN 'throttled'; END IF;
    END LOOP;
    RETURN 'allowed';
END;
$$;
REVOKE ALL ON FUNCTION managed_ses_authorize(uuid,uuid,uuid,text,text,text,text,integer,integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION managed_ses_authorize(uuid,uuid,uuid,text,text,text,text,integer,integer) TO manyforge_app;
