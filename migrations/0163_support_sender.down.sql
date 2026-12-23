DROP FUNCTION managed_ses_authorize(uuid,uuid,uuid,text,text,text,text,integer,integer);
DROP FUNCTION support_ses_thread_refs(uuid, uuid, text[]);
DROP FUNCTION record_support_ses_id(uuid, uuid, uuid, text);
ALTER TABLE ticket_message DROP COLUMN ses_message_id;
DROP FUNCTION get_support_identity(uuid, uuid);
