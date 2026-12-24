import { HttpClient, HttpParams } from '@angular/common/http';
import { Injectable, inject } from '@angular/core';
import { EMPTY, Observable, expand, map, reduce } from 'rxjs';
import { Page } from './ticket.service';
import { routeSegmentUUID } from './route-id';

export type MailingListStatus = 'active' | 'archived';
export type SubscriberStatus = 'pending' | 'active' | 'unsubscribed' | 'bounced' | 'complained';
export type MailingSendingMode = 'relay' | 'resend' | 'ses';
export type MailingSendingProfileStatus = 'unverified' | 'verified' | 'error';
export type MailingCampaignStatus =
  | 'draft'
  | 'scheduled'
  | 'sending'
  | 'sent'
  | 'cancelled'
  | 'failed';
export type MailingDeliveryStatus =
  | 'queued'
  | 'sending'
  | 'sent'
  | 'delivered'
  | 'bounced'
  | 'complained'
  | 'failed'
  | 'suppressed'
  | 'cancelled';
export type MailingSuppressionReason = 'bounce' | 'complaint' | 'unsubscribe' | 'manual';

export interface MailingList {
  id: string;
  business_id: string;
  tenant_root_id: string;
  slug: string;
  name: string;
  description: string | null;
  double_opt_in: boolean;
  status: MailingListStatus;
  created_at: string;
  updated_at: string;
}

export interface MailingSubscriber {
  id: string;
  business_id: string;
  tenant_root_id: string;
  list_id: string;
  email: string;
  first_name: string | null;
  last_name: string | null;
  attributes: Record<string, unknown>;
  status: SubscriberStatus;
  contact_id: string | null;
  consent_source: 'public_form' | 'api' | 'csv_import' | 'crm' | 'manual';
  consent_attested_by: string | null;
  consent_at: string;
  confirmed_at: string | null;
  unsubscribed_at: string | null;
  status_reason: string | null;
  tags: string[];
  created_at: string;
  updated_at: string;
}

export interface MailingListKey {
  id: string;
  business_id: string;
  tenant_root_id: string;
  list_id: string;
  publishable_key: string;
  label: string | null;
  status: 'enabled' | 'revoked';
  has_secret: boolean;
  secret?: string;
  created_at: string;
  revoked_at: string | null;
}

export interface MailingTemplate {
  id: string;
  business_id: string;
  tenant_root_id: string;
  name: string;
  subject: string;
  preheader: string | null;
  body_markdown: string;
  track_opens: boolean;
  track_clicks: boolean;
  created_at: string;
  updated_at: string;
}

export interface MailingImportResult {
  imported: number;
  skipped: number;
  errors: Array<{ row: number; message: string }>;
}

export interface MailingSetupCheck {
  id: string;
  label: string;
  status: 'ready' | 'blocked';
  message: string;
  action: string;
  required_for: MailingSendingMode[];
}

export interface MailingLogoStorage {
  ready: boolean;
  message: string;
  action: string;
}

export interface MailingSetup {
  managed_ses?: boolean;
  checks: MailingSetupCheck[];
  logo_storage?: MailingLogoStorage;
}

export interface MailingSendingProfile {
  id: string;
  business_id: string;
  tenant_root_id: string;
  mode: MailingSendingMode;
  managed_ses?: boolean;
  from_email: string;
  from_name: string;
  reply_to: string | null;
  postal_address: string | null;
  email_domain_id: string | null;
  ses_region: string | null;
  ses_configuration_set: string | null;
  sns_topic_arn: string | null;
  status: MailingSendingProfileStatus;
  last_verified_at: string | null;
  verify_error: string | null;
  feedback_status: 'pending' | 'ready' | 'error';
  feedback_error: string | null;
  feedback_confirmed_at: string | null;
  has_credentials: boolean;
  created_at: string;
  updated_at: string;
}

export interface MailingSendingProfileInput {
  mode: MailingSendingMode;
  managed_ses?: boolean;
  from_email: string;
  from_name: string;
  reply_to?: string | null;
  postal_address?: string | null;
  email_domain_id?: string | null;
  resend?: { api_key: string };
  ses?: { access_key_id: string; secret_access_key: string };
  ses_region?: string | null;
  ses_configuration_set?: string | null;
  sns_topic_arn?: string | null;
}

export interface MailingCampaign {
  id: string;
  business_id: string;
  tenant_root_id: string;
  list_id: string;
  profile_id: string | null;
  name: string;
  subject: string;
  preheader: string | null;
  body_markdown: string;
  tag_filter: string[];
  track_opens: boolean;
  track_clicks: boolean;
  status: MailingCampaignStatus;
  scheduled_at: string | null;
  started_at: string | null;
  completed_at: string | null;
  recipient_count: number;
  sent_count: number;
  delivered_count: number;
  bounced_count: number;
  complained_count: number;
  opened_count: number;
  clicked_count: number;
  unsubscribed_count: number;
  failed_count: number;
  last_error: string | null;
  created_by: string | null;
  created_at: string;
  updated_at: string;
}

export interface MailingCampaignInput {
  list_id: string;
  name: string;
  subject: string;
  preheader?: string | null;
  body_markdown: string;
  tag_filter?: string[];
  track_opens?: boolean;
  track_clicks?: boolean;
}

export interface MailingDelivery {
  id: string;
  campaign_id: string | null;
  subscriber_id: string;
  email: string;
  status: MailingDeliveryStatus;
  attempts: number;
  not_before: string;
  lease_until: string | null;
  message_id: string;
  provider_message_id: string | null;
  opened_at: string | null;
  first_clicked_at: string | null;
  last_error: string | null;
  created_at: string;
}

export interface MailingCampaignLinkStat {
  url: string;
  click_count: number;
  unique_click_count: number;
}

export interface MailingCampaignStats {
  campaign: MailingCampaign;
  links: MailingCampaignLinkStat[];
}

export interface MailingReportRate {
  numerator: number;
  denominator: number;
  percent: number | null;
}

export interface MailingReport {
  as_of: string;
  window_start: string;
  subscriber_window_start: string;
  subscriber_window_complete: boolean;
  business_count: number;
  tenant_count: number;
  active_automations: number;
  active_enrollments: number;
  active_subscribers: number;
  subscriber_net_additions: number;
  open_rate: MailingReportRate;
  click_rate: MailingReportRate;
  unsubscribe_rate: MailingReportRate;
}

export interface MailingSuppression {
  id: string;
  business_id: string;
  tenant_root_id: string;
  email: string;
  reason: MailingSuppressionReason;
  source: string;
  created_at: string;
}

export type MailingBrandFontStack = 'system' | 'serif' | 'mono';

export interface MailingBrandColors {
  background: string;
  surface: string;
  text: string;
  accent: string;
  header_background: string;
  header_text: string;
}

export interface MailingBrandLogo {
  url: string;
  content_type: string;
}

export interface MailingBrand {
  id: string;
  business_id: string;
  tenant_root_id: string;
  name: string;
  logo: MailingBrandLogo | null;
  logo_width: number;
  colors: MailingBrandColors;
  font_stack: MailingBrandFontStack;
  footer_markdown: string;
  created_at: string;
  updated_at: string;
}

export interface MailingBrandInput {
  name: string;
  colors: MailingBrandColors;
  font_stack: MailingBrandFontStack;
  footer_markdown: string;
  logo_width?: number;
}

export interface PublicMailingBrand {
  name: string;
  logo_url: string | null;
  colors: MailingBrandColors;
}

export interface MailingPreviewInput {
  body_markdown: string;
  preheader?: string | null;
  from_name?: string | null;
  postal_address?: string | null;
  brand?: MailingBrandInput;
}

export interface MailingPreview {
  html: string;
  text: string;
}

export interface SubscriberFilters {
  q?: string;
  status?: SubscriberStatus;
  tag?: string;
  cursor?: string;
  limit?: number;
}

export interface CreateSubscriber {
  email: string;
  first_name?: string | null;
  last_name?: string | null;
  attributes?: Record<string, unknown>;
  tags?: string[];
  skip_confirmation?: boolean;
}

@Injectable({ providedIn: 'root' })
export class MailingService {
  private http = inject(HttpClient);

  private base(businessId: string): string {
    return `/api/v1/businesses/${routeSegmentUUID(businessId)}/mailing`;
  }

  reporting(businessId?: string): Observable<MailingReport> {
    const params = businessId
      ? new HttpParams().set('business_id', routeSegmentUUID(businessId))
      : undefined;
    return this.http.get<MailingReport>('/api/v1/mailing/reporting', { params });
  }

  listLists(businessId: string, cursor?: string): Observable<Page<MailingList>> {
    const params = cursor ? new HttpParams().set('cursor', cursor) : undefined;
    return this.http.get<Page<MailingList>>(`${this.base(businessId)}/lists`, { params });
  }

  listAllLists(businessId: string): Observable<MailingList[]> {
    return this.listLists(businessId).pipe(
      expand((page) => (page.next_cursor ? this.listLists(businessId, page.next_cursor) : EMPTY)),
      map((page) => page.items ?? []),
      reduce((all, items) => [...all, ...items], [] as MailingList[]),
    );
  }

  getList(businessId: string, listId: string): Observable<MailingList> {
    return this.http.get<MailingList>(`${this.base(businessId)}/lists/${routeSegmentUUID(listId)}`);
  }

  createList(
    businessId: string,
    body: { name: string; slug?: string; description?: string | null; double_opt_in?: boolean },
  ): Observable<MailingList> {
    return this.http.post<MailingList>(`${this.base(businessId)}/lists`, body);
  }

  updateList(
    businessId: string,
    listId: string,
    body: Partial<{ name: string; description: string | null; double_opt_in: boolean }>,
  ): Observable<MailingList> {
    return this.http.patch<MailingList>(
      `${this.base(businessId)}/lists/${routeSegmentUUID(listId)}`,
      body,
    );
  }

  archiveList(businessId: string, listId: string): Observable<void> {
    return this.http.delete<void>(`${this.base(businessId)}/lists/${routeSegmentUUID(listId)}`);
  }

  listSubscribers(
    businessId: string,
    listId: string,
    filters: SubscriberFilters = {},
  ): Observable<Page<MailingSubscriber>> {
    let params = new HttpParams();
    if (filters.q) params = params.set('q', filters.q);
    if (filters.status) params = params.set('status', filters.status);
    if (filters.tag) params = params.set('tag', filters.tag);
    if (filters.cursor) params = params.set('cursor', filters.cursor);
    if (filters.limit != null) params = params.set('limit', String(filters.limit));
    return this.http.get<Page<MailingSubscriber>>(
      `${this.base(businessId)}/lists/${routeSegmentUUID(listId)}/subscribers`,
      { params },
    );
  }

  createSubscriber(
    businessId: string,
    listId: string,
    body: CreateSubscriber,
  ): Observable<MailingSubscriber> {
    return this.http.post<MailingSubscriber>(
      `${this.base(businessId)}/lists/${routeSegmentUUID(listId)}/subscribers`,
      body,
    );
  }

  updateSubscriber(
    businessId: string,
    listId: string,
    subscriberId: string,
    body: Partial<{
      first_name: string | null;
      last_name: string | null;
      attributes: Record<string, unknown>;
      tags: string[];
      status: SubscriberStatus;
      status_reason: string | null;
    }>,
  ): Observable<MailingSubscriber> {
    return this.http.patch<MailingSubscriber>(
      `${this.base(businessId)}/lists/${routeSegmentUUID(listId)}/subscribers/${routeSegmentUUID(subscriberId)}`,
      body,
    );
  }

  unsubscribeSubscriber(
    businessId: string,
    listId: string,
    subscriberId: string,
  ): Observable<void> {
    return this.http.delete<void>(
      `${this.base(businessId)}/lists/${routeSegmentUUID(listId)}/subscribers/${routeSegmentUUID(subscriberId)}`,
    );
  }

  addFromContacts(
    businessId: string,
    listId: string,
    contactIds: string[],
    skipConfirmation = false,
  ): Observable<MailingImportResult> {
    return this.http.post<MailingImportResult>(
      `${this.base(businessId)}/lists/${routeSegmentUUID(listId)}/subscribers/from-contacts`,
      { contact_ids: contactIds, skip_confirmation: skipConfirmation },
    );
  }

  importSubscribers(
    businessId: string,
    listId: string,
    file: File,
    consentAttested: boolean,
    skipConfirmation = false,
  ): Observable<MailingImportResult> {
    const form = new FormData();
    form.append('file', file);
    form.append('consent_attested', String(consentAttested));
    form.append('skip_confirmation', String(skipConfirmation));
    return this.http.post<MailingImportResult>(
      `${this.base(businessId)}/lists/${routeSegmentUUID(listId)}/subscribers/import`,
      form,
    );
  }

  exportSubscribers(businessId: string, listId: string): Observable<Blob> {
    return this.http.get(
      `${this.base(businessId)}/lists/${routeSegmentUUID(listId)}/subscribers/export`,
      {
        responseType: 'blob',
      },
    );
  }

  listKeys(businessId: string, listId: string): Observable<{ items: MailingListKey[] }> {
    return this.http.get<{ items: MailingListKey[] }>(
      `${this.base(businessId)}/lists/${routeSegmentUUID(listId)}/keys`,
    );
  }

  createKey(businessId: string, listId: string, label?: string): Observable<MailingListKey> {
    return this.http.post<MailingListKey>(
      `${this.base(businessId)}/lists/${routeSegmentUUID(listId)}/keys`,
      {
        label: label?.trim() || null,
      },
    );
  }

  revokeKey(businessId: string, listId: string, keyId: string): Observable<void> {
    return this.http.delete<void>(
      `${this.base(businessId)}/lists/${routeSegmentUUID(listId)}/keys/${routeSegmentUUID(keyId)}`,
    );
  }

  getSetup(businessId: string): Observable<MailingSetup> {
    return this.http.get<MailingSetup>(`${this.base(businessId)}/setup`);
  }

  getSendingProfile(businessId: string): Observable<MailingSendingProfile> {
    return this.http.get<MailingSendingProfile>(`${this.base(businessId)}/sending-profile`);
  }

  putSendingProfile(
    businessId: string,
    body: MailingSendingProfileInput,
  ): Observable<MailingSendingProfile> {
    if (body.managed_ses) {
      const { from_email, from_name, reply_to, postal_address } = body;
      return this.http.put<MailingSendingProfile>(
        `${this.base(businessId)}/sending-profile/managed-ses`,
        { from_email, from_name, reply_to, postal_address },
      );
    }
    return this.http.put<MailingSendingProfile>(`${this.base(businessId)}/sending-profile`, body);
  }

  deleteSendingProfile(businessId: string): Observable<void> {
    return this.http.delete<void>(`${this.base(businessId)}/sending-profile`);
  }

  verifySendingProfile(businessId: string): Observable<MailingSendingProfile> {
    return this.http.post<MailingSendingProfile>(
      `${this.base(businessId)}/sending-profile/verify`,
      {},
    );
  }

  testSendingProfile(businessId: string, to: string): Observable<void> {
    return this.http.post<void>(`${this.base(businessId)}/sending-profile/test-send`, { to });
  }

  getBrand(businessId: string): Observable<MailingBrand> {
    return this.http.get<MailingBrand>(`${this.base(businessId)}/brand`);
  }

  putBrand(businessId: string, body: MailingBrandInput): Observable<MailingBrand> {
    return this.http.put<MailingBrand>(`${this.base(businessId)}/brand`, body);
  }

  deleteBrand(businessId: string): Observable<void> {
    return this.http.delete<void>(`${this.base(businessId)}/brand`);
  }

  uploadBrandLogo(businessId: string, file: File | Blob): Observable<MailingBrand> {
    const form = new FormData();
    form.append('file', file);
    return this.http.put<MailingBrand>(`${this.base(businessId)}/brand/logo`, form);
  }

  deleteBrandLogo(businessId: string): Observable<MailingBrand> {
    return this.http.delete<MailingBrand>(`${this.base(businessId)}/brand/logo`);
  }

  listTemplates(businessId: string, cursor?: string): Observable<Page<MailingTemplate>> {
    const params = cursor ? new HttpParams().set('cursor', cursor) : undefined;
    return this.http.get<Page<MailingTemplate>>(`${this.base(businessId)}/templates`, { params });
  }

  listAllTemplates(businessId: string): Observable<MailingTemplate[]> {
    return this.listTemplates(businessId).pipe(
      expand((page) =>
        page.next_cursor ? this.listTemplates(businessId, page.next_cursor) : EMPTY,
      ),
      map((page) => page.items ?? []),
      reduce((all, items) => [...all, ...items], [] as MailingTemplate[]),
    );
  }

  getTemplate(businessId: string, templateId: string): Observable<MailingTemplate> {
    return this.http.get<MailingTemplate>(
      `${this.base(businessId)}/templates/${routeSegmentUUID(templateId)}`,
    );
  }

  createTemplate(
    businessId: string,
    body: {
      name: string;
      subject: string;
      preheader?: string | null;
      body_markdown: string;
      track_opens?: boolean;
      track_clicks?: boolean;
    },
  ): Observable<MailingTemplate> {
    return this.http.post<MailingTemplate>(`${this.base(businessId)}/templates`, body);
  }

  updateTemplate(
    businessId: string,
    templateId: string,
    body: Partial<{
      name: string;
      subject: string;
      preheader: string | null;
      body_markdown: string;
      track_opens: boolean;
      track_clicks: boolean;
    }>,
  ): Observable<MailingTemplate> {
    return this.http.patch<MailingTemplate>(
      `${this.base(businessId)}/templates/${routeSegmentUUID(templateId)}`,
      body,
    );
  }

  deleteTemplate(businessId: string, templateId: string): Observable<void> {
    return this.http.delete<void>(
      `${this.base(businessId)}/templates/${routeSegmentUUID(templateId)}`,
    );
  }

  previewTemplate(businessId: string, body: MailingPreviewInput): Observable<MailingPreview> {
    return this.http.post<MailingPreview>(`${this.base(businessId)}/templates/preview`, body);
  }

  listCampaigns(businessId: string, cursor?: string): Observable<Page<MailingCampaign>> {
    const params = cursor ? new HttpParams().set('cursor', cursor) : undefined;
    return this.http.get<Page<MailingCampaign>>(`${this.base(businessId)}/campaigns`, { params });
  }

  getCampaign(businessId: string, campaignId: string): Observable<MailingCampaign> {
    return this.http.get<MailingCampaign>(
      `${this.base(businessId)}/campaigns/${routeSegmentUUID(campaignId)}`,
    );
  }

  createCampaign(businessId: string, body: MailingCampaignInput): Observable<MailingCampaign> {
    return this.http.post<MailingCampaign>(`${this.base(businessId)}/campaigns`, body);
  }

  updateCampaign(
    businessId: string,
    campaignId: string,
    body: Partial<MailingCampaignInput>,
  ): Observable<MailingCampaign> {
    return this.http.patch<MailingCampaign>(
      `${this.base(businessId)}/campaigns/${routeSegmentUUID(campaignId)}`,
      body,
    );
  }

  deleteCampaign(businessId: string, campaignId: string): Observable<void> {
    return this.http.delete<void>(
      `${this.base(businessId)}/campaigns/${routeSegmentUUID(campaignId)}`,
    );
  }

  previewCampaign(businessId: string, body: MailingPreviewInput): Observable<MailingPreview> {
    return this.http.post<MailingPreview>(`${this.base(businessId)}/campaigns/preview`, body);
  }

  testCampaign(businessId: string, campaignId: string, to: string[]): Observable<void> {
    return this.http.post<void>(
      `${this.base(businessId)}/campaigns/${routeSegmentUUID(campaignId)}/test-send`,
      {
        to,
      },
    );
  }

  sendCampaign(
    businessId: string,
    campaignId: string,
    scheduledAt: string | null,
  ): Observable<MailingCampaign> {
    return this.http.post<MailingCampaign>(
      `${this.base(businessId)}/campaigns/${routeSegmentUUID(campaignId)}/send`,
      { scheduled_at: scheduledAt },
    );
  }

  cancelCampaign(businessId: string, campaignId: string): Observable<MailingCampaign> {
    return this.http.post<MailingCampaign>(
      `${this.base(businessId)}/campaigns/${routeSegmentUUID(campaignId)}/cancel`,
      {},
    );
  }

  getCampaignStats(businessId: string, campaignId: string): Observable<MailingCampaignStats> {
    return this.http.get<MailingCampaignStats>(
      `${this.base(businessId)}/campaigns/${routeSegmentUUID(campaignId)}/stats`,
    );
  }

  listCampaignDeliveries(
    businessId: string,
    campaignId: string,
    filters: { status?: MailingDeliveryStatus; cursor?: string; limit?: number } = {},
  ): Observable<Page<MailingDelivery>> {
    let params = new HttpParams();
    if (filters.status) params = params.set('status', filters.status);
    if (filters.cursor) params = params.set('cursor', filters.cursor);
    if (filters.limit != null) params = params.set('limit', String(filters.limit));
    return this.http.get<Page<MailingDelivery>>(
      `${this.base(businessId)}/campaigns/${routeSegmentUUID(campaignId)}/deliveries`,
      { params },
    );
  }

  listSuppressions(
    businessId: string,
    cursor?: string,
    limit?: number,
  ): Observable<Page<MailingSuppression>> {
    let params = new HttpParams();
    if (cursor) params = params.set('cursor', cursor);
    if (limit != null) params = params.set('limit', String(limit));
    return this.http.get<Page<MailingSuppression>>(`${this.base(businessId)}/suppressions`, {
      params,
    });
  }

  createSuppression(
    businessId: string,
    email: string,
    reason: MailingSuppressionReason = 'manual',
  ): Observable<MailingSuppression> {
    return this.http.post<MailingSuppression>(`${this.base(businessId)}/suppressions`, {
      email,
      reason,
    });
  }

  deleteSuppression(businessId: string, suppressionId: string): Observable<void> {
    return this.http.delete<void>(
      `${this.base(businessId)}/suppressions/${routeSegmentUUID(suppressionId)}`,
    );
  }
}
