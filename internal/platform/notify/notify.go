package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/manyforge/manyforge/internal/platform/db/dbgen"
	"github.com/manyforge/manyforge/internal/platform/mailer"
)

// Notification is an in-app notification to a member principal (SL-D).
type Notification struct {
	TenantRootID uuid.UUID
	PrincipalID  uuid.UUID
	Kind         string         // e.g. "ticket.new", "ticket.assigned", "ticket.replied"
	Ref          map[string]any // deep-link payload: {ticket_id, business_id, …}
}

// InApp writes an in-app notification in the given transaction (so it commits
// atomically with the outbox row that triggered it). The recipient reads it back
// under their own RLS scope (notification policy: principal_id = current_principal()).
func InApp(ctx context.Context, tx pgx.Tx, n Notification) error {
	raw, err := json.Marshal(n.Ref)
	if err != nil {
		return fmt.Errorf("marshal notification ref: %w", err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("notification id: %w", err)
	}
	return dbgen.New(tx).InsertNotification(ctx, dbgen.InsertNotificationParams{
		ID:           id,
		TenantRootID: n.TenantRootID,
		PrincipalID:  n.PrincipalID,
		Kind:         n.Kind,
		Ref:          raw,
	})
}

// Mail is a threaded, optionally domain-authenticated outbound message (FR-008/
// FR-013). It extends the foundation's minimal mailer.Message with the RFC822
// threading headers and the sending identity that make a support reply continue
// the customer's conversation and send as the business's brand.
type Mail struct {
	// Authorization scope for managed support sends. Never included in MIME.
	SupportBusinessID uuid.UUID
	SupportDomainID   uuid.UUID

	From       string // verified custom identity, else the system address (FR-013)
	To         string // the requester
	Subject    string // the reply subject ("Re: …"); the reply token rides ReplyTo, NOT the subject
	BodyText   string
	BodyHTML   string
	MessageID  string   // RFC822 Message-ID we mint for this outbound message
	InReplyTo  string   // the message being replied to
	References []string // the thread chain
	ReplyTo    string   // support+<reply_token>@<domain> (VERP threading fallback)

	EnvelopeFrom  string            // SMTP MAIL FROM (VERP/return-path); falls back to From if empty
	AutoSubmitted string            // RFC 3834 value, e.g. "auto-replied"; empty ⇒ header omitted (human reply)
	ExtraHeaders  map[string]string // optional additional headers; may be nil
	Attachments   []MailAttachment

	// DKIM is the per-message signing identity — the selection→sign seam (FR-013).
	// SendSubscriber.Handle sets it to the business's verified custom domain
	// (From + this DKIMConfig) when one exists, leaving it nil for the system
	// fallback. nil ⇒ no per-message custom signing; the Sender then signs with its
	// static process-wide SystemDKIM (if configured) or sends unsigned. When set, it
	// takes PRECEDENCE over that static key.
	DKIM *DKIMConfig
}

type MailAttachment struct {
	Filename    string
	ContentType string
	Content     []byte
}

var (
	// ErrSuppressed is returned when the recipient is hard-bounced/suppressed.
	ErrSuppressed = errors.New("recipient suppressed")
	// ErrNotAccepted marks development or disabled transports that performed no send.
	ErrNotAccepted = errors.New("outbound message was not accepted")
)

// Sender dispatches threaded outbound mail, refusing suppressed recipients.
type Sender interface {
	Send(ctx context.Context, m Mail) error
}

// DisabledSender rejects all outgoing messages without network access or logging.
type DisabledSender struct{}

// Send reports non-acceptance regardless of the message or context.
func (DisabledSender) Send(context.Context, Mail) error {
	return ErrNotAccepted
}

// LogSender is the development-only sink. It records non-content metadata,
// honors suppression, and always returns ErrNotAccepted so no caller can mark
// a message delivered by a provider.
type LogSender struct {
	Logger      *slog.Logger
	Suppression mailer.SuppressionChecker // optional; nil skips the check
}

// Send records safe metadata after a suppression check and reports non-acceptance.
func (s LogSender) Send(ctx context.Context, m Mail) error {
	if s.Suppression != nil {
		suppressed, err := s.Suppression.IsSuppressed(ctx, m.To)
		if err != nil {
			return fmt.Errorf("suppression check: %w", err)
		}
		if suppressed {
			return ErrSuppressed
		}
	}
	logger := s.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.InfoContext(ctx, "development mail sink declined outbound message",
		"message_id", m.MessageID,
		"threaded", m.InReplyTo != "",
		"has_reply_to", m.ReplyTo != "",
		"has_text", m.BodyText != "",
		"has_html", m.BodyHTML != "")
	return ErrNotAccepted
}
