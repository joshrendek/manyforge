package mailing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/manyforge/manyforge/internal/inbox"
	"github.com/manyforge/manyforge/internal/mailing/provider"
	"github.com/manyforge/manyforge/internal/mailing/snsverify"
	"github.com/manyforge/manyforge/internal/platform/ratelimit"
)

// ManagedInboundHandler accepts notifications from the SES receipt rule's
// dedicated S3 action topic. Never use a campaign feedback topic here.
type ManagedInboundHandler struct {
	SNS interface {
		Verify(context.Context, []byte, string) (snsverify.Message, error)
		Confirm(context.Context, string, string) error
	}
	S3 interface {
		GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	}
	Inbound interface {
		ReceiveSES(context.Context, inbox.SESReceipt, func() ([]byte, error)) error
	}
	TopicARN         string
	Bucket           string
	Prefix           string
	MaxReceivedBytes int64
	DomainLimiter    ratelimit.Limiter
	Logger           *slog.Logger
}

type sesVerdict struct {
	Status string `json:"status"`
}

func (v sesVerdict) result() string {
	switch v.Status {
	case "PASS", "FAIL":
		return strings.ToLower(v.Status)
	default:
		return "" // gray, unavailable, or not scanned
	}
}

type sesReceived struct {
	NotificationType string `json:"notificationType"`
	Mail             struct {
		MessageID string    `json:"messageId"`
		Source    string    `json:"source"`
		Timestamp time.Time `json:"timestamp"`
	} `json:"mail"`
	Receipt struct {
		Recipients []string   `json:"recipients"`
		SPF        sesVerdict `json:"spfVerdict"`
		DKIM       sesVerdict `json:"dkimVerdict"`
		DMARC      sesVerdict `json:"dmarcVerdict"`
		Virus      sesVerdict `json:"virusVerdict"`
		Action     struct {
			Type      string `json:"type"`
			TopicARN  string `json:"topicArn"`
			Bucket    string `json:"bucketName"`
			ObjectKey string `json:"objectKey"`
		} `json:"action"`
	} `json:"receipt"`
}

var sesReceiptID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)

func (h *ManagedInboundHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	webhook := WebhookHandler{Logger: h.Logger}
	if h.SNS == nil || h.TopicARN == "" || h.Bucket == "" || h.S3 == nil || h.Inbound == nil {
		webhook.retryableFailure(w)
		return
	}
	body, ok := webhook.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	envelope, err := h.SNS.Verify(ctx, body, h.TopicARN)
	if err != nil {
		webhook.unauthorized(w)
		return
	}
	switch envelope.Type {
	case "SubscriptionConfirmation":
		if err := h.SNS.Confirm(ctx, envelope.SubscribeURL, h.TopicARN); err != nil {
			webhook.retryableFailure(w)
			return
		}
		webhook.authenticatedOK(w)
		return
	case "Notification":
		// Only the signed Message field contains the SES receipt.
	default:
		webhook.authenticatedOK(w)
		return
	}

	var n sesReceived
	if err := json.Unmarshal([]byte(envelope.Message), &n); err != nil {
		webhook.logger().ErrorContext(ctx, "mailing: cannot decode signed SES receipt")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if !h.validReceipt(n) {
		webhook.logger().ErrorContext(ctx, "mailing: rejected SES receipt or S3 destination")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	receipt := n.Receipt
	if receipt.Virus.Status == "FAIL" {
		webhook.logger().WarnContext(ctx, "mailing: skipped SES receipt with virus detection")
		webhook.authenticatedOK(w)
		return
	}
	if !h.allowDomains(receipt.Recipients) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	err = h.Inbound.ReceiveSES(ctx, inbox.SESReceipt{
		Recipients: receipt.Recipients,
		Sender:     n.Mail.Source,
		ReceivedAt: n.Mail.Timestamp,
		Auth: inbox.AuthResults{
			SPF: receipt.SPF.result(), DKIM: receipt.DKIM.result(), DMARC: receipt.DMARC.result(),
		},
	}, func() ([]byte, error) {
		return h.download(ctx, receipt.Action.ObjectKey)
	})
	switch {
	case errors.Is(err, provider.ErrReceivedEmailTooLarge):
		webhook.logger().WarnContext(ctx, "mailing: skipped oversized SES message")
	case err != nil:
		// S3 and parser errors can contain identifiers, addresses or message text.
		webhook.logger().ErrorContext(ctx, "mailing: SES receipt processing failed")
		webhook.retryableFailure(w)
		return
	}
	webhook.authenticatedOK(w)
}

func (h *ManagedInboundHandler) validReceipt(n sesReceived) bool {
	a := n.Receipt.Action
	recipients := n.Receipt.Recipients
	if n.NotificationType != "Received" || a.Type != "S3" || a.TopicARN != h.TopicARN ||
		a.Bucket != h.Bucket || !sesReceiptID.MatchString(n.Mail.MessageID) ||
		a.ObjectKey != h.Prefix+n.Mail.MessageID || n.Mail.Timestamp.IsZero() ||
		len(recipients) == 0 || len(recipients) > maxProviderEventRecipients {
		return false
	}
	for _, address := range recipients {
		// Validate without lowercasing the case-sensitive reply token.
		if _, err := normalizeEmail(address); err != nil {
			return false
		}
	}
	return true
}

func (h *ManagedInboundHandler) allowDomains(recipients []string) bool {
	if h.DomainLimiter == nil {
		return true
	}
	seen := make(map[string]bool)
	for _, address := range recipients {
		domain := strings.ToLower(strings.TrimSpace(address[strings.LastIndexByte(address, '@')+1:]))
		if !seen[domain] && !h.DomainLimiter.Allow(domain) {
			return false
		}
		seen[domain] = true
	}
	return true
}

func (h *ManagedInboundHandler) download(ctx context.Context, key string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	obj, err := h.S3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(h.Bucket), Key: aws.String(key),
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = obj.Body.Close() }()
	if obj.Metadata["x-amz-key-v2"] != "" || obj.Metadata["x-amz-key"] != "" {
		return nil, errors.New("mailing: SES client-side encryption is unsupported")
	}
	limit := h.MaxReceivedBytes
	if limit <= 0 {
		limit = provider.DefaultMaxReceivedBytes
	}
	limit = min(limit, 40<<20) // SES maximum for the S3 action
	if aws.ToInt64(obj.ContentLength) > limit {
		return nil, provider.ErrReceivedEmailTooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(obj.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, provider.ErrReceivedEmailTooLarge
	}
	if len(raw) == 0 || (obj.ContentLength != nil && int64(len(raw)) != *obj.ContentLength) {
		return nil, io.ErrUnexpectedEOF
	}
	return raw, nil
}
