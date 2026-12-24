package mailing

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/manyforge/manyforge/internal/inbox"
	"github.com/manyforge/manyforge/internal/mailing/snsverify"
	"github.com/manyforge/manyforge/internal/platform/db"
)

func TestManagedFeedbackUnavailable(t *testing.T) {
	for _, h := range []*WebhookHandler{
		NewWebhookHandler(&db.DB{}, nil, nil),
		{ManagedTopic: managedTopic, DB: &db.DB{}},
		{ManagedTopic: managedTopic, SNS: snsverify.New()},
	} {
		rec := httptest.NewRecorder()
		h.handleManagedFeedback(rec, httptest.NewRequest(http.MethodPost, "/", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("missing feedback dependency returned %d", rec.Code)
		}
	}
}

const managedTopic = "arn:aws:sns:us-east-1:123456789012:receipts"

const managedReceipt = `{
  "notificationType":"Received",
  "mail":{"source":"sender@example.org","messageId":"msg1","timestamp":"2026-11-03T00:00:00.123Z",
          "destination":["spoof@another.test"]},
  "receipt":{
    "recipients":["support+AAAbbb@test.example","other@test.example"],
    "spfVerdict":{"status":"FAIL"}, "dkimVerdict":{"status":"PASS"},
    "dmarcVerdict":{"status":"GRAY"}, "virusVerdict":{"status":"PASS"},
    "action":{"type":"S3","bucketName":"private-mail","objectKey":"incoming/msg1","topicArn":"` + managedTopic + `"}
  }
}`

type managedReceiptStub struct {
	event       snsverify.Message
	confirmed   bool
	getObject   *s3.GetObjectInput
	data        *s3.GetObjectOutput
	downloadErr error
	receipt     inbox.SESReceipt
	raw         []byte
	ingestErr   error
	domains     []string
	throttled   bool
}

func (s *managedReceiptStub) Verify(_ context.Context, bytes []byte, topic string) (snsverify.Message, error) {
	if string(bytes) != "signed" || topic != managedTopic {
		return snsverify.Message{}, errors.New("unverified")
	}
	return s.event, nil
}

func (s *managedReceiptStub) Confirm(_ context.Context, url, topic string) error {
	s.confirmed = url == "signed-url" && topic == managedTopic
	if !s.confirmed {
		return errors.New("invalid confirmation")
	}
	return nil
}

func (s *managedReceiptStub) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	s.getObject = in
	return s.data, s.downloadErr
}

func (s *managedReceiptStub) Allow(domain string) bool {
	s.domains = append(s.domains, domain)
	return !s.throttled
}

func (s *managedReceiptStub) ReceiveSES(_ context.Context, receipt inbox.SESReceipt, load func() ([]byte, error)) error {
	s.receipt = receipt
	raw, err := load()
	if err != nil {
		return err
	}
	s.raw = raw
	return s.ingestErr
}

func newManagedReceiptStub() *managedReceiptStub {
	return &managedReceiptStub{
		event: snsverify.Message{Type: "Notification", Message: managedReceipt},
		data:  &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader("raw"))},
	}
}

func (s *managedReceiptStub) post(body string) int {
	h := ManagedInboundHandler{
		SNS: s, Inbound: s, S3: s, DomainLimiter: s, TopicARN: managedTopic,
		Prefix: "incoming/", Bucket: "private-mail", MaxReceivedBytes: 3,
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	return rec.Code
}

func TestManagedInboundVerifiedNotification(t *testing.T) {
	s := newManagedReceiptStub()
	if code := s.post("signed"); code != 200 {
		t.Fatalf("status = %d", code)
	}
	if s.getObject == nil || aws.ToString(s.getObject.Bucket) != "private-mail" || aws.ToString(s.getObject.Key) != "incoming/msg1" {
		t.Fatalf("unexpected S3 object: %v", s.getObject)
	}
	r := s.receipt
	if string(s.raw) != "raw" || len(r.Recipients) != 2 || r.Recipients[0] != "support+AAAbbb@test.example" ||
		r.Sender != "sender@example.org" || r.ReceivedAt.Nanosecond() != 123000000 ||
		r.Auth != (inbox.AuthResults{SPF: "fail", DKIM: "pass"}) {
		t.Fatalf("unexpected receipt: %+v", r)
	}
	if len(s.domains) != 1 || s.domains[0] != "test.example" {
		t.Fatalf("domain budgets = %v", s.domains)
	}
}

func TestManagedInboundRequiresSignedSubscription(t *testing.T) {
	s := newManagedReceiptStub()
	s.event = snsverify.Message{Type: "SubscriptionConfirmation", SubscribeURL: "signed-url"}
	if s.post("forged") != 401 || s.confirmed || s.getObject != nil {
		t.Error("accepted unsigned subscription")
	}
	if s.post("signed") != 200 || !s.confirmed || s.getObject != nil {
		t.Error("signed subscription confirmation failed")
	}
	s.event.SubscribeURL = "wrong"
	if s.post("signed") != 503 {
		t.Error("failed confirmation must retry")
	}
}

func TestManagedInboundRejectsBeforeLookup(t *testing.T) {
	for _, tc := range []struct {
		name, body, replace, with string
		status                    int
	}{
		{"invalid signature", "unsigned", "", "", 401},
		{"body too large", strings.Repeat("x", int(maxProviderWebhookBytes)+1), "", "", 413},
		{"feedback", "signed", "Received", "Bounce", 400},
		{"wrong action", "signed", "S3", "SNS", 400},
		{"wrong topic", "signed", managedTopic, managedTopic + "-other", 400},
		{"wrong bucket", "signed", "private-mail", "other", 400},
		{"wrong prefix", "signed", "incoming/", "other/", 400},
		{"wrong object", "signed", "incoming/msg1", "incoming/msg2", 400},
		{"path traversal", "signed", "msg1", "../msg1", 400},
		{"no receipt date", "signed", "2026-11-03T00:00:00.123Z", "invalid", 400},
		{"no matched recipients", "signed", "recipients", "invalid", 400},
		{"recipient limit", "signed", `"other@test.example"`, strings.Repeat(`"a@test.example",`, 50) + `"b@test.example"`, 400},
		{"virus", "signed", `"virusVerdict":{"status":"PASS"}`, `"virusVerdict":{"status":"FAIL"}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newManagedReceiptStub()
			s.event.Message = strings.ReplaceAll(managedReceipt, tc.replace, tc.with)
			if status := s.post(tc.body); status != tc.status || s.getObject != nil || len(s.domains) > 0 || len(s.receipt.Recipients) > 0 {
				t.Fatalf("status = %d, unexpected processing = %+v", status, s)
			}
		})
	}
	s := newManagedReceiptStub()
	s.throttled = true
	if s.post("signed") != 429 || s.getObject != nil {
		t.Fatal("domain budget did not block retrieval")
	}
}

func TestManagedInboundSizeCapAndRetries(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*managedReceiptStub)
		status int
	}{
		{"oversized length", func(s *managedReceiptStub) { s.data.ContentLength = aws.Int64(4) }, 200},
		{"oversized stream", func(s *managedReceiptStub) { s.data.Body = io.NopCloser(strings.NewReader("large")) }, 200},
		{"short stream", func(s *managedReceiptStub) {
			s.data.Body = io.NopCloser(strings.NewReader("x"))
			s.data.ContentLength = aws.Int64(3)
		}, 503},
		{"encrypted object", func(s *managedReceiptStub) { s.data.Metadata = map[string]string{"x-amz-key-v2": "opaque"} }, 503},
		{"download error", func(s *managedReceiptStub) { s.downloadErr = errors.New("temporary") }, 503},
		{"database error", func(s *managedReceiptStub) { s.ingestErr = errors.New("temporary") }, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newManagedReceiptStub()
			tc.change(s)
			if status := s.post("signed"); status != tc.status || (s.ingestErr == nil && s.raw != nil) {
				t.Fatalf("status = %d, ingested = %q", status, s.raw)
			}
		})
	}
}
