package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
)

func (a *api) validateTransactionDelivery(w http.ResponseWriter, sender, conversation *string, share bool) bool {
	if a.playEdition && (sender != nil || conversation != nil) || !a.playEdition && share {
		fail(w, 400, "unsupported_delivery", "This transaction references a messaging feature unavailable in this edition")
		return false
	}
	return true
}

// Build a draft from the saved revision. A reconciliation after a later edit must not reopen a stale receipt.
func receiptDraftResponse(r *http.Request, tx *sql.Tx, user actor, id string, version int, expectedPhone *string, data *json.RawMessage) error {
	return tx.QueryRowContext(r.Context(), `SELECT $1::jsonb || jsonb_build_object('whatsapp_draft',(
		SELECT jsonb_build_object('phone_number',c.phone_number,'body',`+receiptBodySQL+`)
		FROM ipo_pos.transactions t
		JOIN ipo_pos.customers c ON c.business_id=t.business_id AND c.id=t.customer_id
		JOIN ipo_pos.ipos i ON i.id=t.ipo_id
		WHERE t.business_id=$2 AND t.id=$3 AND t.version=$4
		AND c.phone_number IS NOT NULL AND c.archived_at IS NULL
		AND ($5::text IS NULL OR c.phone_number=$5)
	))`, string(*data), user.BusinessID, id, version, expectedPhone).Scan(data)
}
