-- Ownership, SES verification, receiving, and reply transport are independent.
ALTER TABLE email_domain
    ADD COLUMN support_provider text NOT NULL DEFAULT 'legacy'
        CHECK (support_provider IN ('legacy','ses','managed_ses')),
    ADD COLUMN ses_region text,
    ADD COLUMN ses_dkim_tokens text[],
    ADD COLUMN ses_dkim_zone text,
    ADD COLUMN ses_ready_at timestamptz,
    ADD COLUMN ses_receiving_at timestamptz;
ALTER TABLE mailing_sending_profile
    ADD COLUMN managed_ses boolean NOT NULL DEFAULT false,
    DROP CONSTRAINT mailing_sending_profile_mode_chk,
    ADD CONSTRAINT mailing_sending_profile_mode_chk CHECK (
        (mode = 'relay' AND NOT managed_ses AND email_domain_id IS NOT NULL AND secret_ref IS NULL)
        OR (mode IN ('resend','ses') AND NOT managed_ses AND email_domain_id IS NULL AND secret_ref IS NOT NULL)
        OR (mode = 'ses' AND managed_ses AND email_domain_id IS NULL AND secret_ref IS NULL
            AND ses_region IS NOT NULL AND ses_configuration_set IS NOT NULL AND sns_topic_arn IS NOT NULL)
    );

-- Only instance state. Never store a credential or tenant content here.
CREATE TABLE managed_ses_topic (
    arn text PRIMARY KEY,
    confirmed boolean NOT NULL,
    changed_at timestamptz NOT NULL
);
GRANT SELECT,INSERT,UPDATE ON managed_ses_topic TO manyforge_app;

CREATE TABLE managed_ses_budget (
    scope text PRIMARY KEY,
    window_start timestamptz NOT NULL,
    used integer NOT NULL
);

CREATE FUNCTION resolve_managed_ses_recipient(p_address text, p_received_at timestamptz)
RETURNS TABLE(business_id uuid, tenant_root_id uuid, email_domain_id uuid)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public AS $$
    SELECT ia.business_id, ia.tenant_root_id, ed.id
    FROM inbound_address ia
    JOIN email_domain ed ON ed.id = ia.email_domain_id AND ed.business_id = ia.business_id
        AND ed.tenant_root_id = ia.tenant_root_id
    WHERE ia.kind = 'custom' AND ia.address = p_address::citext
      AND ed.domain = split_part(p_address, '@', 2)::citext AND ed.mode = 'provider_route'
      AND ed.verified_at <= p_received_at AND ed.ses_receiving_at <= p_received_at
      AND ed.ses_ready_at <= p_received_at
      AND ia.created_at <= p_received_at
      AND mailing_business_operational(ia.business_id, ia.tenant_root_id)
      AND tenant_merge_root_write_allowed(ia.tenant_root_id)
    FOR SHARE OF ia, ed
$$;

REVOKE ALL ON FUNCTION resolve_managed_ses_recipient(text,timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION resolve_managed_ses_recipient(text,timestamptz) TO manyforge_app;

-- A stale-domain takeover must not reactivate old grants on re-verification.
CREATE FUNCTION clear_managed_ses_proof() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.ses_ready_at := NULL;
    NEW.ses_receiving_at := NULL;
    RETURN NEW;
END;
$$;
CREATE TRIGGER email_domain_clear_managed_ses
BEFORE UPDATE OF verified_at ON email_domain
FOR EACH ROW WHEN (NEW.verified_at IS NULL)
EXECUTE FUNCTION clear_managed_ses_proof();
