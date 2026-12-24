package mailing

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/manyforge/manyforge/internal/platform/db/dbgen"
)

// Managed feedback uses a single instance subscription. The SES message tag
// selects the profile, never a tenant-supplied URL or From header.
func (h *WebhookHandler) handleManagedFeedback(w http.ResponseWriter, r *http.Request) {
	if h.ManagedTopic == "" || h.SNS == nil || h.DB == nil {
		h.retryableFailure(w)
		return
	}
	body, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	envelope, err := h.SNS.Verify(ctx, body, h.ManagedTopic)
	if err != nil {
		h.unauthorized(w)
		return
	}
	switch envelope.Type {
	case "SubscriptionConfirmation", "UnsubscribeConfirmation":
		confirmed := envelope.Type == "SubscriptionConfirmation"
		stamp, err := time.Parse(time.RFC3339Nano, envelope.Timestamp)
		if err != nil {
			h.unauthorized(w)
			return
		}
		if confirmed {
			if err = h.SNS.Confirm(ctx, envelope.SubscribeURL, h.ManagedTopic); err != nil {
				h.retryableFailure(w)
				return
			}
		}
		err = h.DB.WithTx(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO managed_ses_topic(arn,confirmed,changed_at) VALUES($1,$2,$3)
 ON CONFLICT(arn) DO UPDATE SET confirmed=excluded.confirmed,changed_at=excluded.changed_at
 WHERE managed_ses_topic.changed_at < excluded.changed_at`, h.ManagedTopic, confirmed, stamp)
			return err
		})
		if err != nil {
			h.retryableFailure(w)
			return
		}
		h.authenticatedOK(w)
		return
	case "Notification":
	default:
		h.authenticatedOK(w)
		return
	}
	var payload sesWebhook
	if json.Unmarshal([]byte(envelope.Message), &payload) != nil {
		h.authenticatedOK(w)
		return
	}
	routes := payload.Mail.Tags["mf_route"]
	events := mapSESEvent(payload)
	if len(routes) != 1 || len(events) == 0 {
		h.authenticatedOK(w)
		return
	}
	if routes[0] == "support" {
		// Like other support mail, permanent bounces and complaints enter
		// the global suppression list. Campaigns use the profile path below.
		err = h.DB.WithTx(ctx, func(tx pgx.Tx) error {
			for _, e := range events {
				if e.Kind != "bounce" && e.Kind != "complaint" {
					continue
				}
				if err := dbgen.New(tx).InsertSuppression(ctx, dbgen.InsertSuppressionParams{Email: e.Recipient, Reason: e.Kind}); err != nil {
					return err
				}
			}
			return nil
		})
	} else {
		id, parseErr := uuid.Parse(routes[0])
		if parseErr != nil {
			h.authenticatedOK(w)
			return
		}
		if !h.allowProfile(w, id) {
			return
		}
		wc, loadErr := h.loadContext(ctx, id)
		if loadErr != nil && !errors.Is(loadErr, errWebhookUnauthorized) {
			h.retryableFailure(w)
			return
		}
		if !wc.managedSES || wc.snsTopicARN == nil || *wc.snsTopicARN != h.ManagedTopic {
			h.authenticatedOK(w)
			return
		}
		err = h.recordAndApply(ctx, wc, "ses", envelope.MessageID, body, events)
	}
	if err != nil {
		h.retryableFailure(w)
		return
	}
	h.authenticatedOK(w)
}
