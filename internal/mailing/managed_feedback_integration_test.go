//go:build integration

package mailing_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/go-chi/chi/v5"
	"github.com/manyforge/manyforge/internal/mailing"
	"github.com/manyforge/manyforge/internal/mailing/provider"
	"github.com/manyforge/manyforge/internal/mailing/snsverify"
	"github.com/manyforge/manyforge/internal/platform/db/testdb"
)

const managedTopic = "arn:aws:sns:us-east-1:123456789012:managed"

type managedClient struct {
	sent     []*sesv2.SendEmailInput
	onVerify func()
}

func (f *managedClient) SendEmail(_ context.Context, in *sesv2.SendEmailInput, _ ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error) {
	f.sent = append(f.sent, in)
	return &sesv2.SendEmailOutput{MessageId: aws.String("managed-1")}, nil
}
func (*managedClient) GetAccount(context.Context, *sesv2.GetAccountInput, ...func(*sesv2.Options)) (*sesv2.GetAccountOutput, error) {
	return &sesv2.GetAccountOutput{SendingEnabled: true}, nil
}
func (f *managedClient) GetEmailIdentity(context.Context, *sesv2.GetEmailIdentityInput, ...func(*sesv2.Options)) (*sesv2.GetEmailIdentityOutput, error) {
	if f.onVerify != nil {
		f.onVerify()
	}
	return &sesv2.GetEmailIdentityOutput{VerifiedForSendingStatus: true}, nil
}
func (*managedClient) GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput, ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	return &sts.GetCallerIdentityOutput{Account: aws.String("123456789012")}, nil
}
func (*managedClient) GetConfigurationSet(context.Context, *sesv2.GetConfigurationSetInput, ...func(*sesv2.Options)) (*sesv2.GetConfigurationSetOutput, error) {
	return &sesv2.GetConfigurationSetOutput{}, nil
}
func (*managedClient) GetConfigurationSetEventDestinations(context.Context, *sesv2.GetConfigurationSetEventDestinationsInput, ...func(*sesv2.Options)) (*sesv2.GetConfigurationSetEventDestinationsOutput, error) {
	return &sesv2.GetConfigurationSetEventDestinationsOutput{EventDestinations: []types.EventDestination{{Enabled: true, SnsDestination: &types.SnsDestination{TopicArn: aws.String(managedTopic)}, MatchingEventTypes: []types.EventType{types.EventTypeBounce, types.EventTypeComplaint}}}}, nil
}

func managedCampaignService(t *testing.T, ctx context.Context, tdb *testdb.TestDB) (mailingSeed, *mailing.Service, *managedClient) {
	t.Helper()
	seed := seedMailingTenant(ctx, t, tdb)
	svc, _ := campaignService(t, ctx, tdb, seed)
	client := &managedClient{}
	svc.ManagedSES = &provider.ManagedSES{DB: tdb.App, Client: client, Identity: client, Region: "us-east-1", ConfigurationSet: "managed", TopicARN: managedTopic, AccountRate: 10, BusinessRate: 5}
	factory := &provider.Factory{ManagedSES: svc.ManagedSES}
	svc.Providers = provider.NewCache(factory.Build, time.Minute)
	return seed, svc, client
}

func TestManagedSESCampaignAndFeedback(t *testing.T) {
	ctx := context.Background()
	tdb, err := testdb.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tdb.Close(ctx)
	seed, svc, client := managedCampaignService(t, ctx, tdb)
	input := mailing.SendingProfileInput{Mode: "ses", ManagedSES: true, FromEmail: "test@example.test", FromName: "Test"}
	put := func() (mailing.SendingProfile, error) {
		return svc.PutSendingProfile(ctx, seed.principalID, seed.businessID, input)
	}
	if _, err = put(); err == nil {
		t.Fatal("unowned identity accepted")
	}
	if _, err = tdb.Super.Exec(ctx, `INSERT INTO email_domain(id,business_id,tenant_root_id,domain,mode,verify_token,verified_at,ses_region,ses_ready_at) VALUES(gen_random_uuid(),$1,$1,'example.test','provider_route','proof',now(),'us-east-1',now())`, seed.businessID); err != nil {
		t.Fatal(err)
	}
	input.SES = &mailing.SESCredentials{AccessKeyID: "override"}
	if _, err = put(); err == nil {
		t.Fatal("credential override accepted")
	}
	input.SES = nil
	profile, err := put()
	if err != nil {
		t.Fatal(err)
	}
	if !profile.ManagedSES || profile.HasCredentials || profile.SNSTopicARN != nil || profile.SESConfigurationSet != nil {
		t.Fatal("unexpected managed profile metadata")
	}
	verify := func() mailing.SendingProfile {
		p, err := svc.VerifySendingProfile(ctx, seed.principalID, seed.businessID)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if verify().FeedbackStatus == "ready" {
		t.Fatal("feedback ready without confirmation")
	}

	key, cert, roots := webhookSigningCertificate(t)
	h := mailing.NewWebhookHandler(tdb.App, svc.Sealer, nil)
	h.ManagedTopic = managedTopic
	h.SNS = &snsverify.Verifier{Roots: roots, Client: webhookDoer(func(r *http.Request) (*http.Response, error) {
		b := []byte("ok")
		if strings.HasSuffix(r.URL.Path, ".pem") {
			b = cert
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b)), Header: make(http.Header)}, nil
	})}
	router := chi.NewRouter()
	h.PublicRoutes(router)
	e := snsEnvelope{Type: "SubscriptionConfirmation", MessageID: "confirm", TopicARN: managedTopic, Message: "confirm", Timestamp: "2026-10-11T00:00:00Z", Token: "token", SubscribeURL: "https://sns.us-east-1.amazonaws.com/?Action=ConfirmSubscription&Token=token", SignatureVersion: "2", SigningCertURL: "https://sns.us-east-1.amazonaws.com/SimpleNotificationService-test.pem"}
	post := func(status int) {
		t.Helper()
		e.Signature = signSNSEnvelope(t, key, e)
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/inbound/managed-ses/feedback", bytes.NewReader(b))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: got %d, want %d", e.Type, w.Code, status)
		}
	}
	e.TopicARN = managedTopic + "-other"
	post(401)
	e.TopicARN = managedTopic
	post(200)
	client.onVerify = func() {
		if _, err := tdb.Super.Exec(ctx, "UPDATE email_domain SET ses_ready_at=NULL WHERE business_id=$1", seed.businessID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.VerifySendingProfile(ctx, seed.principalID, seed.businessID); err == nil {
		t.Fatal("accepted a domain that lost verification during the SES call")
	}
	client.onVerify = nil
	if _, err := tdb.Super.Exec(ctx, "UPDATE email_domain SET ses_ready_at=now() WHERE business_id=$1", seed.businessID); err != nil {
		t.Fatal(err)
	}
	if p := verify(); p.Status != "verified" || p.FeedbackStatus != "ready" {
		t.Fatalf("verification: %+v", p)
	}
	t.Run("managed_ses_authorize", func(t *testing.T) {
		tx, err := tdb.Super.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		authorize := func(from string, accountLimit, businessLimit int) string {
			t.Helper()
			var got string
			err := tx.QueryRow(ctx, `SELECT managed_ses_authorize($1,NULL,NULL,$2,'us-east-1',$3,'managed',$4,$5)`,
				profile.ID, from, managedTopic, accountLimit, businessLimit).Scan(&got)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		if got := authorize("wrong@example.test", 10, 5); got != "denied" {
			t.Fatalf("wrong sender: %q", got)
		}
		for _, limits := range [][2]int{{10, 1}, {1, 10}} {
			if _, err := tx.Exec(ctx, "DELETE FROM managed_ses_budget"); err != nil {
				t.Fatal(err)
			}
			send := func() string { return authorize(input.FromEmail, limits[0], limits[1]) }
			if got := send(); got != "allowed" {
				t.Fatalf("first send: %q", got)
			}
			// Allow one extra attempt if the second rolled over.
			got := send()
			if got == "allowed" {
				got = send()
			}
			if got != "throttled" {
				t.Fatalf("limits %v: %q", limits, got)
			}
		}
	})
	send := func() error { return svc.TestSendingProfile(ctx, seed.principalID, seed.businessID, "a@example.test") }
	if err = send(); err != nil {
		t.Fatal(err)
	}
	if len(client.sent) != 1 || len(client.sent[0].EmailTags) != 1 || aws.ToString(client.sent[0].EmailTags[0].Value) != profile.ID.String() {
		t.Fatal("missing SES profile tag")
	}
	e.Type = "Notification"
	e.MessageID = "feedback"
	e.SubscribeURL, e.Token = "", ""
	e.Message = fmt.Sprintf(`{"eventType":"Bounce","mail":{"messageId":"managed-1","tags":{"mf_route":[%q]}},"bounce":{"bounceType":"Permanent","bouncedRecipients":[{"emailAddress":"a@example.test"}]}}`, profile.ID.String())
	post(200)
	post(200)
	var n int
	if err = tdb.Super.QueryRow(ctx, "SELECT count(*) FROM mailing_provider_webhook_delivery WHERE profile_id=$1 AND external_event_id='feedback'", profile.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("feedback count %d: %v", n, err)
	}
	e.MessageID = "support-feedback"
	e.Message = strings.Replace(e.Message, profile.ID.String(), "support", 1)
	e.Message = strings.Replace(e.Message, "Permanent", "Transient", 1)
	post(200)
	if err := tdb.Super.QueryRow(ctx, "SELECT count(*) FROM email_suppression WHERE email='a@example.test'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("campaign or transient support bounce created a global suppression: %d, %v", n, err)
	}
	e.Message = strings.Replace(e.Message, "Transient", "Permanent", 1)
	post(200)
	if err = send(); err == nil || len(client.sent) != 1 {
		t.Fatal("support suppression bypassed")
	}
	if _, err = tdb.Super.Exec(ctx, "UPDATE email_domain SET verified_at=NULL WHERE business_id=$1", seed.businessID); err != nil {
		t.Fatal(err)
	}
	if err = svc.TestSendingProfile(ctx, seed.principalID, seed.businessID, "other@example.test"); err == nil || len(client.sent) != 1 {
		t.Fatal("lost ownership bypassed")
	}
}

func TestManagedSESResendOverlap(t *testing.T) {
	rh := newReceivedHarness(t)
	disable := func() error { return rh.fx.svc.DeleteSendingProfile(rh.ctx, rh.seed.principalID, rh.seed.businessID) }
	if err := disable(); err == nil {
		t.Fatal("deleted profile while support relies on Resend")
	}
	if _, err := rh.tdb.Super.Exec(rh.ctx, "UPDATE email_domain SET ses_region='us-east-1',ses_ready_at=now(),ses_receiving_at=now() WHERE business_id=$1", rh.seed.businessID); err != nil {
		t.Fatal(err)
	}
	if err := disable(); err == nil {
		t.Fatal("deleted profile while replies rely on Resend")
	}
	if _, err := rh.tdb.Super.Exec(rh.ctx, "UPDATE email_domain SET support_provider='managed_ses' WHERE business_id=$1", rh.seed.businessID); err != nil {
		t.Fatal(err)
	}
	if code := rh.post(t, "overlap", rh.key); code != http.StatusOK || rh.recorded(t, "overlap") != 1 {
		t.Fatalf("Resend callback during overlap: %d", code)
	}
}

func TestManagedSESWorkerReleasesThrottledDelivery(t *testing.T) {
	ctx := context.Background()
	tdb, err := testdb.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tdb.Close(ctx)
	seed, svc, client := managedCampaignService(t, ctx, tdb)
	if _, err := tdb.Super.Exec(ctx, `INSERT INTO email_domain(id,business_id,tenant_root_id,domain,mode,verify_token,verified_at,ses_region,ses_ready_at) VALUES(gen_random_uuid(),$1,$1,'example.test','provider_route','proof',now(),'us-east-1',now())`, seed.businessID); err != nil {
		t.Fatal(err)
	}
	if _, err := tdb.Super.Exec(ctx, "INSERT INTO managed_ses_topic VALUES($1,true,now())", managedTopic); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutSendingProfile(ctx, seed.principalID, seed.businessID, mailing.SendingProfileInput{Mode: "ses", ManagedSES: true, FromEmail: "test@example.test", FromName: "Test"}); err != nil {
		t.Fatal(err)
	}
	if p, err := svc.VerifySendingProfile(ctx, seed.principalID, seed.businessID); err != nil || p.Status != "verified" {
		t.Fatalf("profile verification: %s, %v", p.Status, err)
	}
	list, err := svc.CreateList(ctx, seed.principalID, seed.businessID, mailing.ListInput{Name: "Throttling"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateSubscriber(ctx, seed.principalID, seed.businessID, list.ID, mailing.SubscriberInput{Email: "customer@example.test", SkipConfirmation: true, ConsentSource: "manual"}); err != nil {
		t.Fatal(err)
	}
	campaign, err := svc.CreateCampaign(ctx, seed.principalID, seed.businessID, mailing.CampaignInput{ListID: list.ID, Name: "Throttling", Subject: "Test", BodyMarkdown: "Hello"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SendCampaign(ctx, seed.principalID, seed.businessID, campaign.ID, nil); err != nil {
		t.Fatal(err)
	}
	// Keep the account budget full until the first tick finishes.
	if _, err := tdb.Super.Exec(ctx, "INSERT INTO managed_ses_budget VALUES('account','infinity',10)"); err != nil {
		t.Fatal(err)
	}
	worker := mailing.SendWorker{Service: svc}
	if err := worker.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	var released bool
	if err := tdb.Super.QueryRow(ctx, `SELECT status='queued' AND attempts=0 AND claim_generation=1
        AND lease_until IS NULL AND not_before>updated_at FROM mailing_delivery WHERE campaign_id=$1`, campaign.ID).Scan(&released); err != nil || !released || len(client.sent) != 0 {
		t.Fatalf("released=%v, sends=%d, err=%v", released, len(client.sent), err)
	}
	if _, err := tdb.Super.Exec(ctx, "DELETE FROM managed_ses_budget WHERE scope='account'"); err != nil {
		t.Fatal(err)
	}
	if _, err := tdb.Super.Exec(ctx, "UPDATE mailing_delivery SET not_before=now() WHERE campaign_id=$1", campaign.ID); err != nil {
		t.Fatal(err)
	}
	if err := worker.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	var delivered bool
	if err := tdb.Super.QueryRow(ctx, "SELECT status='sent' AND attempts=1 FROM mailing_delivery WHERE campaign_id=$1", campaign.ID).Scan(&delivered); err != nil || !delivered || len(client.sent) != 1 {
		t.Fatalf("sent=%v, sends=%d, err=%v", delivered, len(client.sent), err)
	}
}
