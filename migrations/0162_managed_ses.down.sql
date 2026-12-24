-- Do not silently discard live routes or convert a managed profile to BYO.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM mailing_sending_profile WHERE managed_ses)
       OR EXISTS (SELECT 1 FROM email_domain WHERE support_provider <> 'legacy' OR ses_receiving_at IS NOT NULL)
    THEN RAISE EXCEPTION 'Move active SES routes and profiles before downgrade'; END IF;
END $$;
DROP TRIGGER email_domain_clear_managed_ses ON email_domain;
DROP FUNCTION clear_managed_ses_proof();
DROP FUNCTION resolve_managed_ses_recipient(text,timestamptz);
DROP TABLE managed_ses_budget, managed_ses_topic;
ALTER TABLE mailing_sending_profile DROP CONSTRAINT mailing_sending_profile_mode_chk,
    DROP COLUMN managed_ses,
    ADD CONSTRAINT mailing_sending_profile_mode_chk CHECK (
        (mode = 'relay' AND email_domain_id IS NOT NULL AND secret_ref IS NULL)
        OR (mode IN ('resend','ses') AND email_domain_id IS NULL AND secret_ref IS NOT NULL)
    );
ALTER TABLE email_domain DROP COLUMN support_provider, DROP COLUMN ses_region,
    DROP COLUMN ses_dkim_tokens, DROP COLUMN ses_dkim_zone, DROP COLUMN ses_ready_at,
    DROP COLUMN ses_receiving_at;
