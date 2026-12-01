//go:build integration

package security_regression

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/manyforge/manyforge/internal/platform/db/testdb"
)

// tenantMergeTableInventory is the machine-checkable half of
// docs/superpowers/specs/2026-07-27-tenant-merge-inventory-design.md. It lists logical
// tables only: child partitions inherit their parent's classification and are discovered
// dynamically by the merge preflight.
//
// Keep the values coarse. The design document owns the detailed conflict, worker,
// rollback, and verification rules; this gate exists to make a newly-added
// tenant_root_id column fail CI until its merge behavior is deliberately classified.
var tenantMergeTableInventory = map[string]string{
	"activity_entry":                    "tenant_reconciliation",
	"agent":                             "direct_root_rewrite",
	"agent_run":                         "drain_fence_then_rewrite",
	"ai_provider_credential":            "drain_fence_then_rewrite",
	"analytics_acquisition_daily":       "drain_fence_then_rewrite",
	"analytics_conversion_daily":        "drain_fence_then_rewrite",
	"analytics_goal":                    "drain_fence_then_rewrite",
	"analytics_funnel":                  "drain_fence_then_rewrite",
	"analytics_search_connection":       "drain_fence_then_rewrite",
	"analytics_search_day":              "drain_fence_then_rewrite",
	"analytics_search_oauth":            "drain_fence_then_rewrite",
	"analytics_search_row":              "drain_fence_then_rewrite",
	"analytics_segment_daily":           "drain_fence_then_rewrite",
	"analytics_daily":                   "drain_fence_then_rewrite",
	"analytics_dimension_daily":         "drain_fence_then_rewrite",
	"analytics_event":                   "drain_fence_then_rewrite",
	"analytics_event_daily":             "drain_fence_then_rewrite",
	"analytics_page_daily":              "drain_fence_then_rewrite",
	"analytics_property_rule":           "drain_fence_then_rewrite",
	"analytics_referrer_daily":          "drain_fence_then_rewrite",
	"approval_item":                     "drain_fence_then_rewrite",
	"attachment":                        "external_prestage_then_rewrite",
	"automation":                        "drain_fence_then_rewrite",
	"automation_enrollment":             "drain_fence_then_rewrite",
	"automation_enrollment_step":        "drain_fence_then_rewrite",
	"automation_event":                  "drain_fence_then_rewrite",
	"automation_version":                "drain_fence_then_rewrite",
	"audit_entry":                       "immutable_audit_scope_exception",
	"business":                          "hierarchy_rebuild",
	"business_closure":                  "hierarchy_rebuild",
	"campaign":                          "drain_fence_then_rewrite",
	"code_review":                       "drain_fence_then_rewrite",
	"code_review_finding_seen":          "direct_root_rewrite",
	"codex_oauth_pending":               "drain_fence_then_rewrite",
	"company":                           "tenant_reconciliation",
	"connector":                         "drain_fence_then_rewrite",
	"connector_outbound_op":             "drain_fence_then_rewrite",
	"connector_sync_state":              "direct_root_rewrite",
	"connector_webhook_delivery":        "drain_fence_then_rewrite",
	"contact":                           "tenant_reconciliation",
	"crash_event":                       "drain_fence_then_rewrite",
	"email_domain":                      "tenant_reconciliation",
	"feedback_board":                    "drain_fence_then_rewrite",
	"feedback_ingest_idempotency":       "drain_fence_then_rewrite",
	"feedback_ingest_key":               "drain_fence_then_rewrite",
	"feedback_post":                     "drain_fence_then_rewrite",
	"feedback_vote":                     "drain_fence_then_rewrite",
	"github_app_installation":           "drain_fence_then_rewrite",
	"inbound_address":                   "tenant_reconciliation",
	"invitation":                        "direct_root_rewrite",
	"list_subscriber":                   "drain_fence_then_rewrite",
	"mailing_brand":                     "drain_fence_then_rewrite",
	"mailing_campaign_rollup_queue":     "drain_fence_then_rewrite",
	"mailing_list":                      "drain_fence_then_rewrite",
	"mailing_list_key":                  "drain_fence_then_rewrite",
	"mailing_delivery":                  "drain_fence_then_rewrite",
	"mailing_provider_webhook_delivery": "drain_fence_then_rewrite",
	"mailing_reporting_business":        "drain_fence_then_rewrite",
	"mailing_reporting_list":            "drain_fence_then_rewrite",
	"mailing_reporting_membership":      "drain_fence_then_rewrite",
	"mailing_sending_profile":           "drain_fence_then_rewrite",
	"mailing_suppression":               "drain_fence_then_rewrite",
	"mailing_template":                  "drain_fence_then_rewrite",
	"mailing_tracking_event":            "drain_fence_then_rewrite",
	"mcp_server":                        "direct_root_rewrite",
	"mcp_tool_policy":                   "direct_root_rewrite",
	"membership":                        "direct_root_rewrite",
	"notification":                      "direct_root_rewrite",
	"outbox":                            "drain_fence_then_rewrite",
	"portal_domain":                     "drain_fence_then_rewrite",
	"principal":                         "nullable_agent_root_rewrite",
	"repo_connector":                    "drain_fence_then_rewrite",
	"requester":                         "tenant_reconciliation",
	"review_config":                     "direct_root_rewrite",
	"review_dimension":                  "direct_root_rewrite",
	"review_dimension_repo_override":    "direct_root_rewrite",
	"role":                              "nullable_custom_role_reconciliation",
	"secret":                            "direct_root_rewrite",
	"subscriber_tag":                    "drain_fence_then_rewrite",
	"support_portal_key":                "drain_fence_then_rewrite",
	"support_portal_contact":            "drain_fence_then_rewrite",
	"support_portal_ticket":             "drain_fence_then_rewrite",
	"support_portal_request":            "drain_fence_then_rewrite",
	"telemetry_client":                  "drain_fence_then_rewrite",
	"ticket":                            "direct_root_rewrite",
	"ticket_message":                    "direct_root_rewrite",
	"ticket_tag":                        "direct_root_rewrite",
	"work_project":                      "drain_fence_then_rewrite",
	"work_task":                         "drain_fence_then_rewrite",
	"work_token":                        "drain_fence_then_rewrite",
}

// tenantMergeTenantFKInventory is the reviewed set of composite/root foreign
// keys that must be deferred together during cutover. Keeping the constraint
// identity, rather than only a count, makes a renamed or newly-added
// tenant-consistent relationship an explicit merge-design decision.
var tenantMergeTenantFKInventory = map[string]bool{
	"analytics_search_day.analytics_search_day_connection_fk":                                        true,
	"analytics_search_row.analytics_search_row_day_fk":                                               true,
	"portal_domain.portal_domain_business_fk":                                                        true,
	"support_portal_key.portal_key_business_fk":                                                      true,
	"support_portal_contact.portal_contact_business_fk":                                              true,
	"support_portal_contact.portal_contact_requester_fk":                                             true,
	"support_portal_contact.portal_contact_key_fk":                                                   true,
	"support_portal_ticket.portal_ticket_native_fk":                                                  true,
	"support_portal_ticket.portal_ticket_contact_fk":                                                 true,
	"support_portal_ticket.portal_ticket_business_fk":                                                true,
	"support_portal_request.portal_request_contact_fk":                                               true,
	"support_portal_request.portal_request_ticket_fk":                                                true,
	"support_portal_request.portal_request_message_fk":                                               true,
	"activity_entry.activity_entry_business_id_tenant_root_id_fkey":                                  true,
	"activity_entry.activity_entry_contact_id_tenant_root_id_fkey":                                   true,
	"agent.agent_business_id_tenant_root_id_fkey":                                                    true,
	"agent_run.agent_run_agent_id_tenant_root_id_fkey":                                               true,
	"agent_run.agent_run_business_id_tenant_root_id_fkey":                                            true,
	"ai_provider_credential.ai_provider_credential_business_id_tenant_root_id_fkey":                  true,
	"analytics_property_rule.analytics_property_rule_client_fk":                                      true,
	"approval_item.approval_item_agent_run_id_tenant_root_id_fkey":                                   true,
	"approval_item.approval_item_business_id_tenant_root_id_fkey":                                    true,
	"attachment.attachment_business_id_tenant_root_id_fkey":                                          true,
	"attachment.attachment_ticket_message_id_tenant_root_id_fkey":                                    true,
	"automation.automation_active_version_fk":                                                        true,
	"automation.automation_business_fk":                                                              true,
	"automation.automation_draft_version_fk":                                                         true,
	"automation_enrollment.automation_enrollment_automation_fk":                                      true,
	"automation_enrollment.automation_enrollment_business_fk":                                        true,
	"automation_enrollment.automation_enrollment_subscriber_fk":                                      true,
	"automation_enrollment.automation_enrollment_version_fk":                                         true,
	"automation_enrollment_step.automation_step_business_fk":                                         true,
	"automation_enrollment_step.automation_step_delivery_fk":                                         true,
	"automation_enrollment_step.automation_step_enrollment_version_fk":                               true,
	"automation_event.automation_event_ingress_key_fk":                                               true,
	"automation_event.automation_event_ingress_list_fk":                                              true,
	"automation_event.automation_event_business_fk":                                                  true,
	"automation_event.automation_event_subscriber_fk":                                                true,
	"automation_version.automation_version_automation_fk":                                            true,
	"automation_version.automation_version_business_fk":                                              true,
	"business.business_parent_id_tenant_root_id_fkey":                                                true,
	"business_closure.business_closure_ancestor_id_tenant_root_id_fkey":                              true,
	"business_closure.business_closure_descendant_id_tenant_root_id_fkey":                            true,
	"campaign.campaign_business_fk":                                                                  true,
	"campaign.campaign_list_fk":                                                                      true,
	"campaign.campaign_profile_fk":                                                                   true,
	"code_review.code_review_business_id_tenant_root_id_fkey":                                        true,
	"code_review.code_review_repo_connector_id_tenant_root_id_fkey":                                  true,
	"code_review_finding_seen.code_review_finding_seen_business_id_tenant_root_id_fkey":              true,
	"codex_oauth_pending.codex_oauth_pending_business_id_tenant_root_id_fkey":                        true,
	"connector.connector_business_id_tenant_root_id_fkey":                                            true,
	"connector.connector_secret_ref_tenant_root_id_fkey":                                             true,
	"connector_outbound_op.connector_outbound_op_business_id_tenant_root_id_fkey":                    true,
	"connector_outbound_op.connector_outbound_op_connector_id_tenant_root_id_fkey":                   true,
	"connector_outbound_op.connector_outbound_op_ticket_id_tenant_root_id_fkey":                      true,
	"connector_sync_state.connector_sync_state_business_id_tenant_root_id_fkey":                      true,
	"connector_sync_state.connector_sync_state_connector_id_tenant_root_id_fkey":                     true,
	"connector_sync_state.connector_sync_state_ticket_id_tenant_root_id_fkey":                        true,
	"connector_webhook_delivery.connector_webhook_delivery_business_id_tenant_root_id_fkey":          true,
	"connector_webhook_delivery.connector_webhook_delivery_connector_id_tenant_root_id_fkey":         true,
	"contact.contact_company_id_tenant_root_id_fkey":                                                 true,
	"email_domain.email_domain_business_id_tenant_root_id_fkey":                                      true,
	"feedback_board.feedback_board_business_id_tenant_root_id_fkey":                                  true,
	"feedback_ingest_key.feedback_ingest_key_board_id_tenant_root_id_fkey":                           true,
	"feedback_post.feedback_post_board_id_tenant_root_id_fkey":                                       true,
	"feedback_post.feedback_post_ticket_id_tenant_root_id_fkey":                                      true,
	"feedback_vote.feedback_vote_post_id_tenant_root_id_fkey":                                        true,
	"inbound_address.inbound_address_business_id_tenant_root_id_fkey":                                true,
	"inbound_address.inbound_address_email_domain_id_tenant_root_id_fkey":                            true,
	"invitation.invitation_business_id_tenant_root_id_fkey":                                          true,
	"list_subscriber.list_subscriber_business_fk":                                                    true,
	"list_subscriber.list_subscriber_contact_fk":                                                     true,
	"list_subscriber.list_subscriber_list_fk":                                                        true,
	"mailing_campaign_rollup_queue.mailing_campaign_rollup_queue_campaign_fk":                        true,
	"mailing_list.mailing_list_business_fk":                                                          true,
	"mailing_list_key.mailing_list_key_business_fk":                                                  true,
	"mailing_list_key.mailing_list_key_list_business_fk":                                             true,
	"mailing_list_key.mailing_list_key_list_fk":                                                      true,
	"mailing_brand.mailing_brand_business_fk":                                                        true,
	"mailing_delivery.mailing_delivery_business_fk":                                                  true,
	"mailing_delivery.mailing_delivery_campaign_fk":                                                  true,
	"mailing_delivery.mailing_delivery_subscriber_fk":                                                true,
	"mailing_delivery.mailing_delivery_template_fk":                                                  true,
	"mailing_provider_webhook_delivery.mailing_webhook_business_fk":                                  true,
	"mailing_provider_webhook_delivery.mailing_webhook_profile_fk":                                   true,
	"mailing_reporting_business.mailing_reporting_business_business_fk":                              true,
	"mailing_reporting_list.mailing_reporting_list_business_fk":                                      true,
	"mailing_reporting_membership.mailing_reporting_membership_business_fk":                          true,
	"mailing_sending_profile.mailing_sending_profile_business_fk":                                    true,
	"mailing_sending_profile.mailing_sending_profile_email_domain_fk":                                true,
	"mailing_sending_profile.mailing_sending_profile_secret_fk":                                      true,
	"mailing_suppression.mailing_suppression_business_fk":                                            true,
	"mailing_template.mailing_template_business_fk":                                                  true,
	"mailing_tracking_event.mailing_tracking_business_fk":                                            true,
	"mailing_tracking_event.mailing_tracking_campaign_fk":                                            true,
	"mailing_tracking_event.mailing_tracking_delivery_fk":                                            true,
	"mailing_tracking_event.mailing_tracking_subscriber_fk":                                          true,
	"mcp_server.mcp_server_business_id_tenant_root_id_fkey":                                          true,
	"mcp_tool_policy.mcp_tool_policy_business_id_tenant_root_id_fkey":                                true,
	"mcp_tool_policy.mcp_tool_policy_mcp_server_id_tenant_root_id_fkey":                              true,
	"membership.membership_business_id_tenant_root_id_fkey":                                          true,
	"principal.principal_home_business_fk":                                                           true,
	"repo_connector.repo_connector_business_id_tenant_root_id_fkey":                                  true,
	"repo_connector.repo_connector_secret_ref_tenant_root_id_fkey":                                   true,
	"requester.requester_business_id_tenant_root_id_fkey":                                            true,
	"requester.requester_contact_fk":                                                                 true,
	"review_config.review_config_business_id_tenant_root_id_fkey":                                    true,
	"review_dimension.review_dimension_business_id_tenant_root_id_fkey":                              true,
	"review_dimension_repo_override.review_dimension_repo_overrid_repo_connector_id_tenant_roo_fkey": true,
	"review_dimension_repo_override.review_dimension_repo_override_business_id_tenant_root_id_fkey":  true,
	"role.role_tenant_root_id_fkey":                                                                  true,
	"secret.secret_business_id_tenant_root_id_fkey":                                                  true,
	"subscriber_tag.subscriber_tag_business_fk":                                                      true,
	"subscriber_tag.subscriber_tag_list_fk":                                                          true,
	"subscriber_tag.subscriber_tag_subscriber_fk":                                                    true,
	"ticket.ticket_business_id_tenant_root_id_fkey":                                                  true,
	"ticket.ticket_connector_fk":                                                                     true,
	"ticket.ticket_requester_id_tenant_root_id_fkey":                                                 true,
	"ticket_message.ticket_message_business_id_tenant_root_id_fkey":                                  true,
	"ticket_message.ticket_message_connector_fk":                                                     true,
	"ticket_message.ticket_message_ticket_id_tenant_root_id_fkey":                                    true,
	"ticket_tag.ticket_tag_business_id_tenant_root_id_fkey":                                          true,
	"ticket_tag.ticket_tag_ticket_id_tenant_root_id_fkey":                                            true,
	"work_project.work_project_business_fk":                                                          true,
	"work_task.work_task_business_fk":                                                                true,
	"work_task.work_task_project_fk":                                                                 true,
	"work_token.work_token_business_fk":                                                              true,
	"work_token.work_token_project_fk":                                                               true,
}

// The two deliberate RLS exceptions are still deny-by-default or global by
// design. Every other manifest table must have one explicitly named policy.
var tenantMergeRLSExceptions = map[string]string{
	"feedback_ingest_idempotency": "rls_enabled_no_policy_security_definer_only",
	"principal":                   "global_principal_catalog",
}

var tenantMergeRLSPolicyNameExceptions = map[string]string{
	"audit_entry":      "audit_rls",
	"business_closure": "closure_rls",
}

// Root-bearing JSON is supported only through these reviewed envelope/topic
// pairs. Preflight rejects any other nested tenant_root_id occurrence.
var tenantMergeRootPayloadInventory = map[string][]string{
	"outbox": {
		"business.created",
		"agent.action.approved",
		"mailing.subscriber.activated",
		"mailing.subscriber.tag_added",
		"mailing.subscriber.status_changed",
		"automation.event.received",
	},
}

// These are the non-generic guards whose root/role/owner invariants cutover
// must preserve in addition to the common tenant_merge_write_fence on all
// manifest tables.
var tenantMergeImmutabilityInventory = map[string]string{
	"portal_domain.portal_domain_root_immutable":                                              "support_tenant_root_immutable",
	"support_portal_key.portal_root_immutable":                                                "support_tenant_root_immutable",
	"support_portal_contact.portal_root_immutable":                                            "support_tenant_root_immutable",
	"support_portal_ticket.portal_root_immutable":                                             "support_tenant_root_immutable",
	"support_portal_request.portal_root_immutable":                                            "support_tenant_root_immutable",
	"support_portal_ticket.portal_parent_scope":                                               "support_portal_parent_scope",
	"support_portal_request.portal_parent_scope":                                              "support_portal_parent_scope",
	"activity_entry.activity_troot_immutable":                                                 "support_tenant_root_immutable",
	"agent.agent_troot_immutable":                                                             "support_tenant_root_immutable",
	"agent_run.agent_run_troot_immutable":                                                     "support_tenant_root_immutable",
	"ai_provider_credential.ai_provider_credential_troot_immutable":                           "support_tenant_root_immutable",
	"approval_item.approval_item_troot_immutable":                                             "support_tenant_root_immutable",
	"attachment.attachment_troot_immutable":                                                   "support_tenant_root_immutable",
	"automation.automation_troot_immutable":                                                   "support_tenant_root_immutable",
	"automation_enrollment.automation_enrollment_troot_immutable":                             "support_tenant_root_immutable",
	"automation_enrollment_step.automation_enrollment_step_troot_immutable":                   "support_tenant_root_immutable",
	"automation_event.automation_event_troot_immutable":                                       "support_tenant_root_immutable",
	"automation_version.automation_version_troot_immutable":                                   "support_tenant_root_immutable",
	"business.business_root_guard_trg":                                                        "business_root_guard",
	"business.mailing_reporting_business_created":                                             "mailing_reporting_business_created",
	"campaign.campaign_troot_immutable":                                                       "support_tenant_root_immutable",
	"code_review_finding_seen.code_review_finding_seen_troot_immutable":                       "support_tenant_root_immutable",
	"codex_oauth_pending.codex_oauth_pending_troot_immutable":                                 "support_tenant_root_immutable",
	"company.company_troot_immutable":                                                         "support_tenant_root_immutable",
	"connector.connector_troot_immutable":                                                     "support_tenant_root_immutable",
	"connector_outbound_op.connector_outbound_op_troot_immutable":                             "support_tenant_root_immutable",
	"connector_sync_state.connector_sync_state_troot_immutable":                               "support_tenant_root_immutable",
	"connector_webhook_delivery.connector_webhook_delivery_troot_immutable":                   "support_tenant_root_immutable",
	"contact.contact_troot_immutable":                                                         "support_tenant_root_immutable",
	"email_domain.email_domain_troot_immutable":                                               "support_tenant_root_immutable",
	"feedback_board.feedback_board_troot_immutable":                                           "support_tenant_root_immutable",
	"feedback_ingest_idempotency.feedback_ingest_idempotency_tenant_root_immutable":           "support_tenant_root_immutable",
	"feedback_ingest_key.feedback_ingest_key_troot_immutable":                                 "support_tenant_root_immutable",
	"feedback_post.feedback_post_troot_immutable":                                             "support_tenant_root_immutable",
	"feedback_vote.feedback_vote_troot_immutable":                                             "support_tenant_root_immutable",
	"inbound_address.inbound_address_troot_immutable":                                         "support_tenant_root_immutable",
	"list_subscriber.list_subscriber_troot_immutable":                                         "support_tenant_root_immutable",
	"list_subscriber.mailing_reporting_membership_changed":                                    "mailing_reporting_membership_changed",
	"mailing_list.mailing_list_troot_immutable":                                               "support_tenant_root_immutable",
	"mailing_list.mailing_reporting_list_changed":                                             "mailing_reporting_list_changed",
	"mailing_campaign_rollup_queue.mailing_campaign_rollup_queue_cancel_claim_on_root_change": "mailing_campaign_rollup_queue_cancel_claim_on_root_change",
	"mailing_campaign_rollup_queue.mailing_campaign_rollup_queue_troot_immutable":             "support_tenant_root_immutable",
	"mailing_list_key.mailing_list_key_troot_immutable":                                       "support_tenant_root_immutable",
	"mailing_brand.mailing_brand_troot_immutable":                                             "support_tenant_root_immutable",
	"mailing_delivery.mailing_delivery_automation_fence_guard":                                "mailing_delivery_automation_fence_guard",
	"mailing_delivery.mailing_delivery_queue_campaign_rollup_change":                          "mailing_queue_campaign_rollup_change",
	"mailing_delivery.mailing_delivery_troot_immutable":                                       "support_tenant_root_immutable",
	"outbox.tenant_merge_event_outbox_root_rewrite":                                           "tenant_merge_event_outbox_root_rewrite",
	"mailing_provider_webhook_delivery.mailing_provider_webhook_delivery_troot_immutable":     "support_tenant_root_immutable",
	"mailing_reporting_business.mailing_reporting_business_troot_immutable":                   "support_tenant_root_immutable",
	"mailing_reporting_list.mailing_reporting_list_troot_immutable":                           "support_tenant_root_immutable",
	"mailing_reporting_membership.mailing_reporting_membership_troot_immutable":               "support_tenant_root_immutable",
	"mailing_sending_profile.mailing_sending_profile_troot_immutable":                         "support_tenant_root_immutable",
	"mailing_suppression.mailing_suppression_troot_immutable":                                 "support_tenant_root_immutable",
	"mailing_template.mailing_template_troot_immutable":                                       "support_tenant_root_immutable",
	"mailing_tracking_event.mailing_tracking_event_troot_immutable":                           "support_tenant_root_immutable",
	"mcp_server.mcp_server_troot_immutable":                                                   "support_tenant_root_immutable",
	"mcp_tool_policy.mcp_tool_policy_troot_immutable":                                         "support_tenant_root_immutable",
	"membership.membership_agent_trg":                                                         "membership_agent_guard",
	"membership.membership_role_tenant_trg":                                                   "membership_role_tenant_guard",
	"membership.tenant_owner_guard_trg":                                                       "tenant_owner_guard",
	"requester.requester_troot_immutable":                                                     "support_tenant_root_immutable",
	"review_config.review_config_troot_immutable":                                             "support_tenant_root_immutable",
	"review_dimension.review_dimension_troot_immutable":                                       "support_tenant_root_immutable",
	"review_dimension_repo_override.review_dimension_repo_override_troot_immutable":           "support_tenant_root_immutable",
	"secret.secret_troot_immutable":                                                           "support_tenant_root_immutable",
	"subscriber_tag.subscriber_tag_troot_immutable":                                           "support_tenant_root_immutable",
	"telemetry_client.telemetry_clear_browser_signing_scope_change":                           "telemetry_clear_browser_signing_scope_change",
	"telemetry_client.telemetry_client_troot_immutable":                                       "telemetry_client_tenant_root_guard",
	"ticket.ticket_troot_immutable":                                                           "support_tenant_root_immutable",
	"ticket_message.ticket_message_troot_immutable":                                           "support_tenant_root_immutable",
	"ticket_tag.ticket_tag_troot_immutable":                                                   "support_tenant_root_immutable",
	"work_project.work_project_troot_immutable":                                               "support_tenant_root_immutable",
	"work_task.work_task_troot_immutable":                                                     "support_tenant_root_immutable",
	"work_token.work_token_troot_immutable":                                                   "support_tenant_root_immutable",
}

func TestTenantMergeInventoryCoversEveryTenantRootTable(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	tdb, err := testdb.Start(ctx)
	if err != nil {
		t.Fatalf("start testdb: %v", err)
	}
	t.Cleanup(func() { tdb.Close(context.Background()) })

	rows, err := tdb.Super.Query(ctx, `
		SELECT c.relname
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a
		  ON a.attrelid = c.oid
		 AND a.attname = 'tenant_root_id'
		 AND NOT a.attisdropped
		WHERE n.nspname = 'public'
		  AND c.relkind IN ('r', 'p')
		  AND NOT EXISTS (
		      SELECT 1 FROM pg_inherits i WHERE i.inhrelid = c.oid
		  )
		ORDER BY c.relname`)
	if err != nil {
		t.Fatalf("catalog tenant-root tables: %v", err)
	}
	defer rows.Close()

	catalog := make(map[string]bool)
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatalf("scan catalog table: %v", err)
		}
		catalog[table] = true
		if class, ok := tenantMergeTableInventory[table]; !ok {
			t.Errorf("tenant-root table %q is not classified for tenant merge", table)
		} else if class == "" {
			t.Errorf("tenant-root table %q has an empty tenant-merge classification", table)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate catalog tables: %v", err)
	}

	for table := range tenantMergeTableInventory {
		if !catalog[table] {
			t.Errorf("tenant-merge inventory contains %q but the migrated schema does not", table)
		}
	}

	// The production preflight consumes tenant_merge_manifest, not this Go map.
	// Keep the migration seed and the design gate byte-for-byte aligned so a
	// future table cannot be classified in CI but omitted at runtime.
	manifestRows, err := tdb.Super.Query(ctx, `
		SELECT table_name::text, strategy, inventory_version
		FROM tenant_merge_manifest
		ORDER BY table_name`)
	if err != nil {
		t.Fatalf("query production tenant-merge manifest: %v", err)
	}
	defer manifestRows.Close()

	production := make(map[string]string)
	for manifestRows.Next() {
		var table, strategy string
		var version int
		if err := manifestRows.Scan(&table, &strategy, &version); err != nil {
			t.Fatalf("scan production tenant-merge manifest: %v", err)
		}
		if version != 1 {
			t.Errorf("tenant-merge manifest %q version = %d, want 1", table, version)
		}
		production[table] = strategy
	}
	if err := manifestRows.Err(); err != nil {
		t.Fatalf("iterate production tenant-merge manifest: %v", err)
	}
	for table, strategy := range tenantMergeTableInventory {
		if got, ok := production[table]; !ok {
			t.Errorf("production tenant-merge manifest omits %q", table)
		} else if got != strategy {
			t.Errorf("production tenant-merge manifest strategy for %q = %q, want %q", table, got, strategy)
		}
	}
	for table := range production {
		if _, ok := tenantMergeTableInventory[table]; !ok {
			t.Errorf("production tenant-merge manifest contains unreviewed table %q", table)
		}
	}

	fkRows, err := tdb.Super.Query(ctx, `
		SELECT conrelid::regclass::text,
		       conname,
		       confrelid::regclass::text,
		       condeferrable,
		       condeferred
		FROM pg_constraint
		WHERE contype = 'f'
		  AND conrelid IN (
		      SELECT table_name::regclass FROM tenant_merge_manifest
		  )
		  AND position(
		      'tenant_root_id' IN pg_get_constraintdef(oid, true)
		  ) > 0
		ORDER BY conrelid::regclass::text, conname`)
	if err != nil {
		t.Fatalf("inspect tenant-consistent foreign keys: %v", err)
	}
	defer fkRows.Close()
	seenFKs := make(map[string]bool)
	for fkRows.Next() {
		var child, name, parent string
		var deferrable, initiallyDeferred bool
		if err := fkRows.Scan(
			&child, &name, &parent, &deferrable, &initiallyDeferred,
		); err != nil {
			t.Fatalf("scan tenant-consistent foreign key: %v", err)
		}
		identity := child + "." + name
		seenFKs[identity] = true
		if !tenantMergeTenantFKInventory[identity] {
			t.Errorf("tenant-consistent FK %q is not in the merge inventory", identity)
		}
		if !deferrable || initiallyDeferred {
			t.Errorf("tenant-consistent FK %q deferrable/initially-deferred = %t/%t, want true/false",
				identity, deferrable, initiallyDeferred)
		}
		if !catalog[child] {
			t.Errorf("tenant-consistent FK %q has unclassified child table %q", identity, child)
		}
		if !catalog[parent] {
			t.Errorf("tenant-consistent FK %q has unclassified parent table %q", identity, parent)
		}
	}
	if err := fkRows.Err(); err != nil {
		t.Fatalf("iterate tenant-consistent foreign keys: %v", err)
	}
	for identity := range tenantMergeTenantFKInventory {
		if !seenFKs[identity] {
			t.Errorf("tenant-merge FK inventory contains %q but the migrated schema does not", identity)
		}
	}

	rlsRows, err := tdb.Super.Query(ctx, `
		SELECT manifest.table_name::text,
		       class.relrowsecurity,
		       coalesce(
		           array_agg(policy.polname ORDER BY policy.polname)
		               FILTER (WHERE policy.polname IS NOT NULL),
		           '{}'::name[]
		       )
		FROM tenant_merge_manifest manifest
		JOIN pg_class class ON class.oid = manifest.table_name::regclass
		LEFT JOIN pg_policy policy ON policy.polrelid = class.oid
		GROUP BY manifest.table_name, class.relrowsecurity
		ORDER BY manifest.table_name`)
	if err != nil {
		t.Fatalf("inspect tenant-merge RLS policies: %v", err)
	}
	defer rlsRows.Close()
	seenRLSTables := make(map[string]bool)
	for rlsRows.Next() {
		var table string
		var enabled bool
		var policies []string
		if err := rlsRows.Scan(&table, &enabled, &policies); err != nil {
			t.Fatalf("scan tenant-merge RLS policy: %v", err)
		}
		seenRLSTables[table] = true
		if exception, ok := tenantMergeRLSExceptions[table]; ok {
			switch exception {
			case "global_principal_catalog":
				if enabled || len(policies) != 0 {
					t.Errorf("global tenant-merge table %q RLS/policies = %t/%v, want false/none",
						table, enabled, policies)
				}
			case "rls_enabled_no_policy_security_definer_only":
				if !enabled || len(policies) != 0 {
					t.Errorf("deny-by-default tenant-merge table %q RLS/policies = %t/%v, want true/none",
						table, enabled, policies)
				}
			default:
				t.Errorf("tenant-merge RLS exception %q has unknown classification %q",
					table, exception)
			}
			continue
		}
		wantPolicy := table + "_rls"
		if override := tenantMergeRLSPolicyNameExceptions[table]; override != "" {
			wantPolicy = override
		}
		if !enabled || len(policies) != 1 || policies[0] != wantPolicy {
			t.Errorf("tenant-merge table %q RLS/policies = %t/%v, want true/[%s]",
				table, enabled, policies, wantPolicy)
		}
	}

	var appHasDirectQueueAccess bool
	if err := tdb.Super.QueryRow(ctx, `
		SELECT has_table_privilege(
			'manyforge_app', 'mailing_campaign_rollup_queue', 'SELECT'
		) OR has_table_privilege(
			'manyforge_app', 'mailing_campaign_rollup_queue', 'INSERT'
		) OR has_table_privilege(
			'manyforge_app', 'mailing_campaign_rollup_queue', 'UPDATE'
		) OR has_table_privilege(
			'manyforge_app', 'mailing_campaign_rollup_queue', 'DELETE'
		)`,
	).Scan(&appHasDirectQueueAccess); err != nil {
		t.Fatalf("inspect mailing campaign rollup queue grants: %v", err)
	}
	if appHasDirectQueueAccess {
		t.Error("mailing campaign rollup queue must remain security-definer-only")
	}
	// Consent history is read-only to the app, and its HMAC key is not a
	// dictionary oracle. Broadening table grants could otherwise forge a start
	// balance or recover erased identities despite the aggregate-only HTTP API.
	for _, table := range []string{"mailing_reporting_business", "mailing_reporting_list", "mailing_reporting_membership"} {
		var writable bool
		if err := tdb.Super.QueryRow(ctx, `SELECT
			has_table_privilege('manyforge_app',$1,'INSERT')
			OR has_table_privilege('manyforge_app',$1,'UPDATE')
			OR has_table_privilege('manyforge_app',$1,'DELETE')`, table).Scan(&writable); err != nil {
			t.Fatal(err)
		}
		if writable {
			t.Errorf("application can forge or erase consent history in %s", table)
		}
	}
	var keyReadable bool
	if err := tdb.Super.QueryRow(ctx, `SELECT has_column_privilege(
		'manyforge_app','mailing_reporting_state','identity_key','SELECT')`).Scan(&keyReadable); err != nil {
		t.Fatal(err)
	}
	if keyReadable {
		t.Error("application can read the consent history identity key")
	}
	if err := rlsRows.Err(); err != nil {
		t.Fatalf("iterate tenant-merge RLS policies: %v", err)
	}
	for table := range tenantMergeTableInventory {
		if !seenRLSTables[table] {
			t.Errorf("tenant-merge RLS inventory omitted table %q", table)
		}
	}

	immutabilityRows, err := tdb.Super.Query(ctx, `
		WITH trigger_functions AS MATERIALIZED (
		    SELECT class.relname,
		           trigger.tgname,
		           proc.oid,
		           proc.proname
		    FROM tenant_merge_manifest manifest
		    JOIN pg_class class ON class.oid = manifest.table_name::regclass
		    JOIN pg_trigger trigger
		      ON trigger.tgrelid = class.oid
		     AND NOT trigger.tgisinternal
		    JOIN pg_proc proc ON proc.oid = trigger.tgfoid
		    WHERE proc.prokind = 'f'
		      AND proc.proname <> 'tenant_merge_write_fence'
		)
		SELECT relname, tgname, proname
		FROM trigger_functions
		WHERE
		  (
		      proname = 'membership_agent_guard'
		      OR position(
		          'tenant_root_id' IN pg_get_functiondef(oid)
		      ) > 0
		  )
		ORDER BY relname, tgname`)
	if err != nil {
		t.Fatalf("inspect tenant-root immutability triggers: %v", err)
	}
	defer immutabilityRows.Close()
	seenImmutability := make(map[string]bool)
	for immutabilityRows.Next() {
		var table, trigger, function string
		if err := immutabilityRows.Scan(&table, &trigger, &function); err != nil {
			t.Fatalf("scan tenant-root immutability trigger: %v", err)
		}
		identity := table + "." + trigger
		seenImmutability[identity] = true
		if want, ok := tenantMergeImmutabilityInventory[identity]; !ok {
			t.Errorf("tenant-root immutability trigger %q (%s) is not in the merge inventory",
				identity, function)
		} else if function != want {
			t.Errorf("tenant-root immutability trigger %q uses %q, want %q",
				identity, function, want)
		}
	}
	if err := immutabilityRows.Err(); err != nil {
		t.Fatalf("iterate tenant-root immutability triggers: %v", err)
	}
	for identity := range tenantMergeImmutabilityInventory {
		if !seenImmutability[identity] {
			t.Errorf("tenant-merge immutability inventory contains %q but the migrated schema does not",
				identity)
		}
	}

	for table, topics := range tenantMergeRootPayloadInventory {
		if !catalog[table] {
			t.Errorf("root-bearing payload inventory refers to unclassified table %q", table)
		}
		var preflightDefinition, cutoverDefinition, outboxRewriteDefinition string
		for signature, destination := range map[string]*string{
			"tenant_merge_preflight_inventory_v1(uuid,uuid)": &preflightDefinition,
			"tenant_merge_cutover(uuid)":                     &cutoverDefinition,
			"tenant_merge_event_outbox_root_rewrite()":       &outboxRewriteDefinition,
		} {
			if err := tdb.Super.QueryRow(ctx,
				"SELECT pg_get_functiondef($1::regprocedure)", signature,
			).Scan(destination); err != nil {
				t.Fatalf("inspect root-bearing payload consumer %s: %v", signature, err)
			}
		}
		for _, topic := range topics {
			if !strings.Contains(preflightDefinition, "'"+topic+"'") {
				t.Errorf("tenant_merge_preflight_inventory_v1 does not represent %s root-bearing payload topic %q",
					table, topic)
			}
			if !strings.Contains(cutoverDefinition+outboxRewriteDefinition, "'"+topic+"'") {
				t.Errorf("tenant merge cutover path does not rewrite %s root-bearing payload topic %q",
					table, topic)
			}
		}
		if !strings.Contains(preflightDefinition, "tenant_root_id") ||
			!strings.Contains(cutoverDefinition+outboxRewriteDefinition, "tenant_root_id") {
			t.Errorf("tenant merge does not inspect and rewrite the %s tenant_root_id payload field",
				table)
		}
	}

	for signature, wantExecutable := range map[string]bool{
		"tenant_merge_begin_fence(uuid,uuid)":                                       true,
		"tenant_merge_capacity_enforce()":                                           false,
		"tenant_merge_capacity_findings(bigint,bigint,bigint,bigint,bigint,bigint)": false,
		"tenant_merge_capacity_limits()":                                            false,
		"tenant_merge_cancel_fence(uuid,uuid)":                                      true,
		"tenant_merge_confirm(uuid,uuid,text,text,text)":                            true,
		"tenant_merge_cutover(uuid)":                                                true,
		"tenant_merge_release_fence(uuid,uuid)":                                     true,
		"tenant_merge_event_outbox_root_rewrite()":                                  false,
		"tenant_merge_root_rewrite_allowed(oid,uuid,uuid)":                          false,
		"tenant_merge_root_write_allowed(uuid)":                                     true,
		"tenant_merge_jsonb_hash(jsonb)":                                            false,
		"tenant_merge_mark_attachments_staged(uuid,uuid,bigint,bigint)":             true,
		"tenant_merge_preflight_inventory_v1(uuid,uuid)":                            false,
		"tenant_merge_reconciliation_plan(uuid)":                                    false,
		"tenant_merge_reconciliation_table_allowed(oid,uuid,uuid)":                  false,
		"tenant_merge_reconciliation_transition_audit()":                            false,
		"tenant_merge_role_permission_fence()":                                      false,
		"tenant_merge_running_requires_confirmation()":                              false,
		"tenant_merge_running_requires_reconciliation()":                            false,
		"tenant_merge_running_requires_fence()":                                     false,
		"tenant_merge_audit_manifest_immutable()":                                   false,
		"tenant_merge_write_success_manifest()":                                     false,
		"tenant_merge_write_fence()":                                                false,
		"tenant_merge_authorized(uuid,uuid,uuid)":                                   false,
		"tenant_merge_schema_state()":                                               false,
		"tenant_merge_root_snapshot(uuid)":                                          false,
		"tenant_merge_operation_json(uuid)":                                         false,
		"tenant_merge_preflight_clears_confirmation()":                              false,
		"tenant_merge_validate_preflight_inventory_v1(uuid,uuid)":                   false,
		"tenant_merge_validate_preflight(uuid,uuid)":                                true,
		"tenant_merge_verify(uuid)":                                                 false,
		"tenant_merge_create(uuid,uuid,uuid,text)":                                  true,
		"tenant_merge_get(uuid,uuid)":                                               true,
		"tenant_merge_preflight(uuid,uuid)":                                         true,
	} {
		var executable bool
		if err := tdb.Super.QueryRow(ctx,
			"SELECT has_function_privilege('manyforge_app', $1, 'EXECUTE')",
			signature,
		).Scan(&executable); err != nil {
			t.Fatalf("inspect function grant %s: %v", signature, err)
		}
		if executable != wantExecutable {
			t.Errorf("manyforge_app execute %s = %t, want %t",
				signature, executable, wantExecutable)
		}
	}

	var cutoverArgs int
	if err := tdb.Super.QueryRow(ctx, `
		SELECT pronargs
		FROM pg_proc
		WHERE oid = 'tenant_merge_cutover(uuid)'::regprocedure`,
	).Scan(&cutoverArgs); err != nil {
		t.Fatalf("inspect cutover signature: %v", err)
	}
	if cutoverArgs != 1 {
		t.Errorf("tenant_merge_cutover argument count = %d, want operation ID only", cutoverArgs)
	}

	var maxBusinesses, maxDepth, maxRows, maxBytes int64
	var maxAttachments, maxAttachmentBytes int64
	var maxLockWaitMS, maxStatementMS, releaseGateP95MS int64
	if err := tdb.Super.QueryRow(ctx, `
		SELECT max_source_businesses,
		       max_resulting_depth,
		       max_relational_rows,
		       max_relational_bytes,
		       max_attachment_objects,
		       max_attachment_bytes,
		       max_lock_wait_ms,
		       max_cutover_statement_ms,
		       release_gate_p95_ms
		FROM tenant_merge_capacity_policy
		WHERE singleton`,
	).Scan(
		&maxBusinesses,
		&maxDepth,
		&maxRows,
		&maxBytes,
		&maxAttachments,
		&maxAttachmentBytes,
		&maxLockWaitMS,
		&maxStatementMS,
		&releaseGateP95MS,
	); err != nil {
		t.Fatalf("inspect tenant-merge capacity policy: %v", err)
	}
	if maxBusinesses != 1000 || maxDepth != 10 ||
		maxRows != 250000 || maxBytes != 1073741824 ||
		maxAttachments != 10000 || maxAttachmentBytes != 1073741824 ||
		maxLockWaitMS != 10000 || maxStatementMS != 60000 ||
		releaseGateP95MS != 30000 {
		t.Errorf("tenant-merge capacity policy = businesses=%d depth=%d rows=%d bytes=%d attachments=%d attachment_bytes=%d lock_ms=%d statement_ms=%d p95_ms=%d",
			maxBusinesses, maxDepth, maxRows, maxBytes, maxAttachments,
			maxAttachmentBytes, maxLockWaitMS, maxStatementMS,
			releaseGateP95MS)
	}
	var cutoverDefinition string
	if err := tdb.Super.QueryRow(ctx,
		"SELECT pg_get_functiondef('tenant_merge_cutover(uuid)'::regprocedure)",
	).Scan(&cutoverDefinition); err != nil {
		t.Fatalf("inspect cutover timeout policy: %v", err)
	}
	if !strings.Contains(cutoverDefinition, "'lock_timeout', '10s'") ||
		!strings.Contains(cutoverDefinition, "'statement_timeout', '60s'") {
		t.Error("tenant_merge_cutover timeout settings drifted from the published capacity policy")
	}
	t.Run("MF-TENANT-MERGE-OUTBOX-001-and-MF-TENANT-MERGE-DELIVERY-FENCE-002", func(t *testing.T) {
		assertMailingTenantMergeRewrite(t, ctx, tdb)
	})

	var guardedTables int
	if err := tdb.Super.QueryRow(ctx, `
		SELECT count(*)
		FROM tenant_merge_manifest manifest
		JOIN pg_trigger trigger
		  ON trigger.tgrelid = manifest.table_name::regclass
		 AND trigger.tgname = 'tenant_merge_write_fence'
		 AND NOT trigger.tgisinternal`,
	).Scan(&guardedTables); err != nil {
		t.Fatalf("inspect tenant write-fence triggers: %v", err)
	}
	if guardedTables != len(tenantMergeTableInventory) {
		t.Errorf("tenant write-fence triggers = %d, want %d",
			guardedTables, len(tenantMergeTableInventory))
	}

	var cutoverFenceTrigger bool
	if err := tdb.Super.QueryRow(ctx, `
		SELECT EXISTS (
		    SELECT 1
		    FROM pg_trigger
		    WHERE tgrelid = 'tenant_merge_operation'::regclass
		      AND tgname = 'tenant_merge_running_requires_fence'
		      AND NOT tgisinternal
		)`,
	).Scan(&cutoverFenceTrigger); err != nil {
		t.Fatalf("inspect cutover fence trigger: %v", err)
	}
	if !cutoverFenceTrigger {
		t.Error("tenant_merge_operation lacks the cutover fence trigger")
	}

	var reconciliationTrigger, rolePermissionFence bool
	if err := tdb.Super.QueryRow(ctx, `
			SELECT
			    EXISTS (
			        SELECT 1 FROM pg_trigger
			        WHERE tgrelid = 'tenant_merge_operation'::regclass
			          AND tgname = 'tenant_merge_running_requires_reconciliation'
			          AND NOT tgisinternal
			    ),
			    EXISTS (
			        SELECT 1 FROM pg_trigger
			        WHERE tgrelid = 'role_permission'::regclass
			          AND tgname = 'tenant_merge_role_permission_fence'
			          AND NOT tgisinternal
			    )`,
	).Scan(&reconciliationTrigger, &rolePermissionFence); err != nil {
		t.Fatalf("inspect reconciliation triggers: %v", err)
	}
	if !reconciliationTrigger {
		t.Error("tenant_merge_operation lacks the reconciliation-plan trigger")
	}
	if !rolePermissionFence {
		t.Error("role_permission lacks the indirect tenant write fence")
	}

	var confirmationTrigger, preflightResetTrigger bool
	var manifestImmutableTrigger, successManifestTrigger bool
	if err := tdb.Super.QueryRow(ctx, `
		SELECT
		    EXISTS (
		        SELECT 1 FROM pg_trigger
		        WHERE tgrelid = 'tenant_merge_operation'::regclass
		          AND tgname = 'tenant_merge_preflight_clears_confirmation'
		          AND NOT tgisinternal
		    ),
		    EXISTS (
		        SELECT 1 FROM pg_trigger
		        WHERE tgrelid = 'tenant_merge_operation'::regclass
		          AND tgname = 'tenant_merge_running_requires_confirmation'
		          AND NOT tgisinternal
		    ),
		    EXISTS (
		        SELECT 1 FROM pg_trigger
		        WHERE tgrelid = 'tenant_merge_audit_manifest'::regclass
		          AND tgname = 'tenant_merge_audit_manifest_immutable'
		          AND NOT tgisinternal
		    ),
		    EXISTS (
		        SELECT 1 FROM pg_trigger
		        WHERE tgrelid = 'tenant_merge_operation_event'::regclass
		          AND tgname = 'tenant_merge_write_success_manifest'
		          AND NOT tgisinternal
		    )`,
	).Scan(
		&confirmationTrigger,
		&preflightResetTrigger,
		&manifestImmutableTrigger,
		&successManifestTrigger,
	); err != nil {
		t.Fatalf("inspect confirmation/manifest triggers: %v", err)
	}
	if !confirmationTrigger || !preflightResetTrigger ||
		!manifestImmutableTrigger || !successManifestTrigger {
		t.Errorf("confirmation/preflight-reset/manifest triggers = %t/%t/%t/%t, want all true",
			confirmationTrigger, preflightResetTrigger,
			manifestImmutableTrigger, successManifestTrigger)
	}

	for signature, requiredFragment := range map[string]string{
		"tenant_merge_preflight(uuid,uuid)":                        "tenant_merge_reconciliation_plan",
		"tenant_merge_validate_preflight(uuid,uuid)":               "tenant_merge_reconciliation_plan",
		"tenant_merge_reconciliation_table_allowed(oid,uuid,uuid)": "pg_partition_root",
		"tenant_merge_write_fence()":                               "tenant_merge_reconciliation_table_allowed",
	} {
		var definition string
		if err := tdb.Super.QueryRow(ctx,
			"SELECT pg_get_functiondef($1::regprocedure)", signature,
		).Scan(&definition); err != nil {
			t.Fatalf("inspect reconciliation function %s: %v", signature, err)
		}
		if !strings.Contains(definition, requiredFragment) {
			t.Errorf("%s does not consume %s", signature, requiredFragment)
		}
	}

	var appCanReadFence bool
	if err := tdb.Super.QueryRow(ctx,
		"SELECT has_table_privilege('manyforge_app', 'tenant_merge_fence', 'SELECT')",
	).Scan(&appCanReadFence); err != nil {
		t.Fatalf("inspect tenant_merge_fence grants: %v", err)
	}
	if appCanReadFence {
		t.Error("manyforge_app must not read tenant_merge_fence directly")
	}

	for _, signature := range []string{
		"list_connectors_due_for_reconcile(interval)",
		"claim_outbox_batch(integer)",
		"claim_outbound_ops(integer,interval)",
		"claim_next_queued_agent_run()",
		"expire_stale_approvals()",
		"reap_stale_agent_runs(double precision)",
		"claim_code_reviews(integer,integer)",
		"codex_claim_for_refresh(timestamp with time zone,text[])",
	} {
		var definition string
		if err := tdb.Super.QueryRow(ctx,
			"SELECT pg_get_functiondef($1::regprocedure)", signature,
		).Scan(&definition); err != nil {
			t.Fatalf("inspect fenced worker function %s: %v", signature, err)
		}
		if !strings.Contains(definition, "tenant_merge_root_write_allowed") {
			t.Errorf("worker function %s does not use the shared tenant-merge guard",
				signature)
		}
	}

	for _, signature := range []string{
		"create_due_partitions()",
		"drop_expired_partitions()",
	} {
		var definition string
		if err := tdb.Super.QueryRow(ctx,
			"SELECT pg_get_functiondef($1::regprocedure)", signature,
		).Scan(&definition); err != nil {
			t.Fatalf("inspect partition function %s: %v", signature, err)
		}
		if !strings.Contains(definition, "tenant_merge_fence") ||
			!strings.Contains(definition, "partition_maintenance") {
			t.Errorf("partition function %s is not serialized with merge fencing",
				signature)
		}
	}
}

func assertMailingTenantMergeRewrite(
	t *testing.T,
	ctx context.Context,
	tdb *testdb.TestDB,
) {
	t.Helper()

	accountID := uuid.New()
	actorID := uuid.New()
	sourceRootID := uuid.New()
	destinationRootID := uuid.New()
	listID := uuid.New()
	subscriberID := uuid.New()
	campaignID := uuid.New()
	deliveryID := uuid.New()
	claimToken := uuid.New()

	var ownerRoleID uuid.UUID
	if err := tdb.Super.QueryRow(ctx, `
		SELECT id
		FROM role
		WHERE tenant_root_id IS NULL
		  AND key = 'owner'
		  AND is_locked`,
	).Scan(&ownerRoleID); err != nil {
		t.Fatalf("find built-in owner role: %v", err)
	}

	mustExec(t, ctx, tdb.Super, `
		INSERT INTO account (
			id, email, email_verified_at, display_name, status, created_at, updated_at
		) VALUES ($1, $2, now(), 'Merge Queue Owner', 'active', now(), now())`,
		accountID, "merge-queue-"+accountID.String()+"@example.test")
	mustExec(t, ctx, tdb.Super, `
		INSERT INTO principal (id, kind, account_id, created_at)
		VALUES ($1, 'human', $2, now())`,
		actorID, accountID)
	mustExec(t, ctx, tdb.Super, `
		INSERT INTO business (
			id, parent_id, tenant_root_id, name, status, created_at, updated_at
		) VALUES
			($1, NULL, $1, 'Merge Queue Source', 'active', now(), now()),
			($2, NULL, $2, 'Merge Queue Destination', 'active', now(), now())`,
		sourceRootID, destinationRootID)
	mustExec(t, ctx, tdb.Super, `
		INSERT INTO business_closure (
			ancestor_id, descendant_id, depth, tenant_root_id
		) VALUES
			($1, $1, 0, $1),
			($2, $2, 0, $2)`,
		sourceRootID, destinationRootID)
	mustExec(t, ctx, tdb.Super, `
		INSERT INTO membership (
			principal_id, business_id, tenant_root_id, role_id, granted_at
		) VALUES
			($1, $2, $2, $4, now()),
			($1, $3, $3, $4, now())`,
		actorID, sourceRootID, destinationRootID, ownerRoleID)
	mustExec(t, ctx, tdb.Super, `
		INSERT INTO mailing_list (
			id, business_id, tenant_root_id, slug, name, double_opt_in, status
		) VALUES ($1, $2, $2, 'merge-queue', 'Merge Queue', false, 'active')`,
		listID, sourceRootID)
	mustExec(t, ctx, tdb.Super, `
		INSERT INTO list_subscriber (
			id, business_id, tenant_root_id, list_id, email, status,
			consent_source, confirmed_at
		) VALUES (
			$1, $2, $2, $3, 'merge-delivery@example.test', 'active',
			'public_form', now()
		)`,
		subscriberID, sourceRootID, listID)
	mustExec(t, ctx, tdb.Super, `
		INSERT INTO campaign (
			id, business_id, tenant_root_id, list_id, name, subject,
			body_markdown, status
		) VALUES (
			$1, $2, $2, $3, 'Merge Queue Campaign', 'Subject',
			'Body', 'draft'
		)`,
		campaignID, sourceRootID, listID)
	mustExec(t, ctx, tdb.Super, `
		INSERT INTO mailing_delivery (
			id, business_id, tenant_root_id, source_kind, source_id, campaign_id,
			subscriber_id, email, status, message_id
		) VALUES (
			$1, $2, $2, 'campaign', $3, $3,
			$4, 'merge-delivery@example.test', 'sent', $5
		)`,
		deliveryID, sourceRootID, campaignID, subscriberID,
		"merge-delivery-"+deliveryID.String())
	mustExec(t, ctx, tdb.Super, `
		INSERT INTO mailing_campaign_rollup_queue (
			campaign_id, business_id, tenant_root_id, claim_token, lease_until
		) VALUES ($1, $2, $2, $3, now() + interval '5 minutes')
		ON CONFLICT (campaign_id) DO UPDATE SET
			claim_token = EXCLUDED.claim_token,
			lease_until = EXCLUDED.lease_until`,
		campaignID, sourceRootID, claimToken)
	mustExec(t, ctx, tdb.Super, `
		INSERT INTO outbox (tenant_root_id, topic, payload)
		SELECT $1::uuid, topic, jsonb_build_object(
			'tenant_root_id', ($1::uuid)::text,
			'merge_probe', ($2::uuid)::text
		)
		FROM unnest(ARRAY[
			'mailing.subscriber.activated',
			'mailing.subscriber.tag_added',
			'mailing.subscriber.status_changed',
			'automation.event.received'
		]) AS topic`,
		sourceRootID, campaignID)
	mustExec(t, ctx, tdb.Super, `
		INSERT INTO outbox (tenant_root_id, topic, payload)
		VALUES (
			$1::uuid,
			'automation.event.received',
			jsonb_build_object('merge_contract_probe', ($2::uuid)::text)
		)`,
		sourceRootID, campaignID)

	rewriteErr := tdb.App.WithPrincipal(ctx, actorID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE outbox
			SET tenant_root_id = $1
			WHERE payload->>'merge_probe' = ($2::uuid)::text`,
			destinationRootID, campaignID)
		return err
	})
	if rewriteErr == nil {
		t.Fatal("ordinary app outbox root rewrite unexpectedly succeeded")
	}

	rewriteErr = tdb.App.WithPrincipal(ctx, actorID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE mailing_delivery
			SET tenant_root_id = $1
			WHERE id = $2`,
			destinationRootID, deliveryID)
		return err
	})
	if rewriteErr == nil ||
		!strings.Contains(rewriteErr.Error(), "mailing delivery authorization identity is immutable") {
		t.Fatalf("ordinary delivery root rewrite error = %v, want authorization identity immutability failure",
			rewriteErr)
	}

	var operationID uuid.UUID
	if err := tdb.App.WithPrincipal(ctx, actorID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT (value->>'id')::uuid
			FROM tenant_merge_create($1, $2, $3, $4) AS created(value)`,
			actorID, sourceRootID, destinationRootID,
			"rollup-queue-"+campaignID.String(),
		).Scan(&operationID)
	}); err != nil {
		t.Fatalf("create queue merge operation: %v", err)
	}

	var status string
	if err := tdb.App.WithPrincipal(ctx, actorID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT value->>'status'
			FROM tenant_merge_preflight($1, $2) AS result(value)`,
			actorID, operationID,
		).Scan(&status)
	}); err != nil {
		t.Fatalf("preflight malformed mailing event merge: %v", err)
	}
	if status != "preflight_required" {
		t.Fatalf("malformed mailing event preflight status = %q, want preflight_required", status)
	}

	mustExec(t, ctx, tdb.Super, `
		UPDATE outbox
		SET payload = payload || jsonb_build_object('tenant_root_id', ($1::uuid)::text)
		WHERE payload->>'merge_contract_probe' = ($2::uuid)::text`,
		sourceRootID, campaignID)

	if err := tdb.App.WithPrincipal(ctx, actorID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT value->>'status'
			FROM tenant_merge_preflight($1, $2) AS result(value)`,
			actorID, operationID,
		).Scan(&status)
	}); err != nil {
		t.Fatalf("preflight mailing merge: %v", err)
	}
	if status != "ready" {
		t.Fatalf("mailing merge preflight status = %q, want ready", status)
	}

	mustExec(t, ctx, tdb.Super, `
		UPDATE tenant_merge_operation
		SET confirmed_at = now(),
		    confirmation_method = 'password_and_typed_names',
		    confirmation_hash = repeat('a', 64),
		    confirmation_preflight_generation = preflight_generation
		WHERE id = $1`,
		operationID)

	var resultCount int
	if err := tdb.App.WithPrincipal(ctx, actorID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT count(*)
			FROM tenant_merge_begin_fence($1, $2)`,
			actorID, operationID,
		).Scan(&resultCount)
	}); err != nil {
		t.Fatalf("fence queue merge: %v", err)
	}
	var fenceCount int
	if err := tdb.Super.QueryRow(ctx, `
		SELECT status, (
			SELECT count(*) FROM tenant_merge_fence WHERE operation_id = $1
		)
		FROM tenant_merge_operation
		WHERE id = $1`,
		operationID,
	).Scan(&status, &fenceCount); err != nil {
		t.Fatalf("inspect fenced queue merge: %v", err)
	}
	if resultCount != 1 || status != "ready" || fenceCount != 2 {
		t.Fatalf(
			"fenced queue merge result/status/fences = %d/%q/%d, want 1/ready/2",
			resultCount, status, fenceCount,
		)
	}

	mergeTx, err := tdb.Super.Begin(ctx)
	if err != nil {
		t.Fatalf("begin authorized root rewrite probe: %v", err)
	}
	if _, err = mergeTx.Exec(ctx, `
		UPDATE tenant_merge_operation
		SET status = 'running'
		WHERE id = $1`,
		operationID,
	); err != nil {
		_ = mergeTx.Rollback(ctx)
		t.Fatalf("mark root rewrite probe running: %v", err)
	}
	if _, err = mergeTx.Exec(ctx, `
		SELECT set_config('manyforge.tenant_merge_operation', $1::text, true)`,
		operationID,
	); err != nil {
		_ = mergeTx.Rollback(ctx)
		t.Fatalf("authorize root rewrite probe: %v", err)
	}
	_, identityErr := mergeTx.Exec(ctx, `
		UPDATE mailing_delivery
		SET tenant_root_id = $1,
		    source_id = $2
		WHERE id = $3`,
		destinationRootID, uuid.New(), deliveryID)
	if identityErr == nil ||
		!strings.Contains(identityErr.Error(), "mailing delivery authorization identity is immutable") {
		_ = mergeTx.Rollback(ctx)
		t.Fatalf("authorized root plus identity rewrite error = %v, want identity immutability failure",
			identityErr)
	}
	if err = mergeTx.Rollback(ctx); err != nil {
		t.Fatalf("rollback authorized root rewrite probe: %v", err)
	}

	if err := tdb.App.WithPrincipal(ctx, actorID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT count(*)
			FROM tenant_merge_cutover($1)`,
			operationID,
		).Scan(&resultCount)
	}); err != nil {
		t.Fatalf("cut over queue merge: %v", err)
	}
	if err := tdb.Super.QueryRow(ctx, `
		SELECT status
		FROM tenant_merge_operation
		WHERE id = $1`,
		operationID,
	).Scan(&status); err != nil {
		t.Fatalf("inspect queue merge cutover: %v", err)
	}
	if resultCount != 1 || status != "succeeded" {
		t.Fatalf(
			"queue merge cutover result/status = %d/%q, want 1/succeeded",
			resultCount, status,
		)
	}

	var rewrittenRoot uuid.UUID
	var claimCleared, leaseCleared bool
	if err := tdb.Super.QueryRow(ctx, `
		SELECT tenant_root_id, claim_token IS NULL, lease_until IS NULL
		FROM mailing_campaign_rollup_queue
		WHERE campaign_id = $1`,
		campaignID,
	).Scan(&rewrittenRoot, &claimCleared, &leaseCleared); err != nil {
		t.Fatalf("inspect rewritten rollup queue row: %v", err)
	}
	if rewrittenRoot != destinationRootID || !claimCleared || !leaseCleared {
		t.Errorf(
			"rewritten rollup queue root/claim/lease = %s/%t/%t, want %s/true/true",
			rewrittenRoot, claimCleared, leaseCleared, destinationRootID,
		)
	}

	var deliveryRoot uuid.UUID
	if err := tdb.Super.QueryRow(ctx, `
		SELECT tenant_root_id
		FROM mailing_delivery
		WHERE id = $1`,
		deliveryID,
	).Scan(&deliveryRoot); err != nil {
		t.Fatalf("inspect rewritten mailing delivery: %v", err)
	}
	if deliveryRoot != destinationRootID {
		t.Errorf("rewritten mailing delivery root = %s, want %s",
			deliveryRoot, destinationRootID)
	}

	var rewrittenOutbox, sourceOutbox int
	if err := tdb.Super.QueryRow(ctx, `
		SELECT
			count(*) FILTER (
				WHERE tenant_root_id = $1::uuid
				  AND payload->>'tenant_root_id' = ($1::uuid)::text
			),
			count(*) FILTER (
				WHERE tenant_root_id = $2::uuid
				   OR payload->>'tenant_root_id' = ($2::uuid)::text
			)
		FROM outbox
		WHERE COALESCE(
			payload->>'merge_probe',
			payload->>'merge_contract_probe'
		) = ($3::uuid)::text`,
		destinationRootID, sourceRootID, campaignID,
	).Scan(&rewrittenOutbox, &sourceOutbox); err != nil {
		t.Fatalf("inspect rewritten mailing/automation outbox rows: %v", err)
	}
	if rewrittenOutbox != 5 || sourceOutbox != 0 {
		t.Errorf("rewritten/source mailing outbox rows = %d/%d, want 5/0",
			rewrittenOutbox, sourceOutbox)
	}
}
