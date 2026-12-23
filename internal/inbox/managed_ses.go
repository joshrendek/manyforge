package inbox

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SESReceipt holds only fields covered by a verified SNS signature. A message
// can be addressed to multiple businesses. Neither MIME headers nor SES's
// mail.destination field say which recipients the receipt rule matched.
type SESReceipt struct {
	Recipients []string
	Sender     string
	ReceivedAt time.Time
	Auth       AuthResults
}

// ReceiveSES resolves the signed envelope first so unknown or disabled domains
// never trigger object downloads. Fetch and parse once outside DB transactions.
// A transient error may retry the entire delivery. The existing business-scoped
// Message-ID guard also covers overlap with Resend during DNS changes.
func (s *Service) ReceiveSES(ctx context.Context, receipt SESReceipt, load func() ([]byte, error)) error {
	var deliveries []RawMessage
	err := s.db.WithTx(ctx, func(tx pgx.Tx) error {
		seen := make(map[uuid.UUID]int)
		for _, recipient := range receipt.Recipients {
			addr, token := normalizeRecipient(recipient)
			r, err := resolveSESRecipient(ctx, tx, addr, receipt.ReceivedAt)
			if IsNoRoute(err) {
				continue
			}
			if err != nil {
				return err
			}
			if idx, ok := seen[r.businessID]; ok {
				// Reply-all can include both the plain support address and its
				// tagged version. Prefer the first authentic reply token.
				_, prior := normalizeRecipient(deliveries[idx].EnvelopeRecipient)
				if hintTicket(prior, s.cfg.ReplyTokenKey) == uuid.Nil && hintTicket(token, s.cfg.ReplyTokenKey) != uuid.Nil {
					deliveries[idx].EnvelopeRecipient = recipient
				}
				continue
			}
			seen[r.businessID] = len(deliveries)
			deliveries = append(deliveries, RawMessage{
				Provider:           "ses",
				EnvelopeRecipient:  recipient,
				EnvelopeSender:     receipt.Sender,
				ReceivedAt:         receipt.ReceivedAt,
				RestrictToBusiness: r.businessID,
			})
		}
		return nil
	})
	if err != nil || len(deliveries) == 0 {
		return err
	}
	raw, err := load()
	if err != nil {
		return err
	}
	parsed, err := Parse(raw)
	if err != nil {
		s.logger.WarnContext(ctx, "inbox: SES parse degraded")
	}
	for _, msg := range deliveries {
		if _, err := s.ingestParsed(ctx, msg, parsed, receipt.Auth); err != nil && !IsNoRoute(err) {
			return err
		}
	}
	return nil
}

// The lookup requires an active route and ownership at the signed receipt
// time. Repeat it in the write transaction to fence changes during download.
func resolveSESRecipient(ctx context.Context, tx pgx.Tx, address string, receivedAt time.Time) (route, error) {
	var r route
	err := tx.QueryRow(ctx,
		"SELECT business_id, tenant_root_id, email_domain_id FROM resolve_managed_ses_recipient($1, $2)",
		address, receivedAt,
	).Scan(&r.businessID, &r.tenantRootID, &r.emailDomainID)
	if errors.Is(err, pgx.ErrNoRows) {
		return route{}, errNoRoute
	}
	return r, err
}
