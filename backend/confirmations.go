package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/getsentry/sentry-go"
)

// Keep protocol session bindings private; return only POS confirmation details.
const confirmationJSON = `to_jsonb(q)-'business_id'-'sender_device_jid'`

func (a *api) getConfirmation(w http.ResponseWriter, r *http.Request, user actor) {
	id, ok := transactionID(w, r)
	if !ok {
		return
	}
	version, ok := confirmationVersion(w, r)
	if !ok {
		return
	}
	queryJSON(w, r, a.db, 200, `SELECT `+confirmationJSON+` FROM ipo_pos.transaction_confirmations q
        WHERE business_id=$1 AND transaction_id=$2 AND transaction_version=$3`, user.BusinessID, id, version)
}

func confirmationVersion(w http.ResponseWriter, r *http.Request) (int64, bool) {
	version := int64(1)
	if raw := r.URL.Query().Get("version"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || n < 1 {
			fail(w, 400, "invalid_version", "Supply a positive transaction version")
			return 0, false
		}
		version = n
	}
	return version, true
}

func (a *api) retryConfirmation(w http.ResponseWriter, r *http.Request, user actor) {
	id, ok := transactionID(w, r)
	if !ok {
		return
	}
	version, ok := confirmationVersion(w, r)
	if !ok {
		return
	}
	var data []byte
	if err := a.db.QueryRowContext(r.Context(),
		`SELECT ipo_pos.retry_transaction_confirmation($1,$2,$3,$4)`, user.BusinessID, id, version, user.UserID).Scan(&data); err != nil {
		dbFailure(w, err)
		return
	}
	if len(data) == 0 {
		fail(w, 409, "confirmation_not_retryable", "This WhatsApp message cannot be retried. Check the message status and original trade details.")
		return
	}
	writeJSON(w, 200, json.RawMessage(data))
}

const receiptBodySQL = `CASE WHEN t.status='cancelled' THEN 'Trade deleted: ' WHEN t.version=1 THEN '' ELSE 'Trade updated: ' END ||
        format('%s %s%s %s %s %s %s%s',
            upper(replace(replace(i.name,E'\n',' '),E'\r',' ')),
            CASE WHEN t.form_type_code='SHARES' THEN ''
                 WHEN t.form_type_code IN ('CE','PE') THEN format('%s %s ',trim_scale(t.ce_pe_value),t.form_type_code)
                 ELSE format('%s %s ',replace(t.form_type_code,'_',' '),
                     CASE t.category WHEN 'subject_1' THEN 'SUB 1' WHEN 'subject_2' THEN 'SUB 2' ELSE 'ALLOTTED' END)
            END,
            trim_scale(abs(t.quantity)),
            CASE WHEN t.form_type_code='SHARES' THEN 'SHARES'
                 WHEN t.form_type_code IN ('CE','PE') THEN 'shares' ELSE 'FROM' END,
            trim_scale(t.rate),
            CASE WHEN t.form_type_code IN ('SHARES','CE','PE') THEN 'na premium ma' ELSE 'MA' END,
            CASE WHEN t.quantity > 0 THEN 'BUY' ELSE 'SELL' END,
            CASE WHEN t.form_type_code IN ('CE','PE') THEN '' ELSE '.' END)`

func queueConfirmation(w http.ResponseWriter, r *http.Request, tx *sql.Tx, user actor, id, account string) bool {
	var jid sql.NullString
	err := tx.QueryRowContext(r.Context(), activeWhatsAppAccount, user.BusinessID, account, user.UserID).Scan(&jid)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 403, "invalid_sender", "Use your own active WhatsApp account in this business")
		return false
	}
	if err != nil {
		dbFailure(w, err)
		return false
	}
	if !jid.Valid {
		fail(w, 409, "sender_unpaired", "Pair the selected WhatsApp account first")
		return false
	}
	// Compose from the saved transaction; direction carries the quantity's sign.
	result, err := tx.ExecContext(r.Context(), `INSERT INTO ipo_pos.transaction_confirmations
        (business_id,transaction_id,transaction_version,whatsapp_account_id,created_by_user_id,
        sender_device_jid,recipient_phone_number,body)
        SELECT t.business_id,t.id,t.version,$3,$4,$5,c.phone_number,
        `+receiptBodySQL+`
        FROM ipo_pos.transactions t JOIN ipo_pos.customers c ON c.business_id=t.business_id AND c.id=t.customer_id
        JOIN ipo_pos.ipos i ON i.id=t.ipo_id WHERE t.business_id=$1 AND t.id=$2 AND c.phone_number IS NOT NULL AND c.archived_at IS NULL`,
		user.BusinessID, id, account, user.UserID, jid.String)
	if err != nil {
		dbFailure(w, err)
		return false
	}
	n, err := result.RowsAffected()
	if err != nil {
		dbFailure(w, err)
		return false
	}
	if n != 1 {
		fail(w, 409, "recipient_missing", "Save an international phone number on the selected customer first")
		return false
	}
	if span := sentry.SpanFromContext(r.Context()); span != nil {
		span.SetTag("job.key", performanceKey(id))
		span.SetTag("worker.key", performanceKey(user.BusinessID+"/"+account))
	}
	return true
}

func confirmationResponse(r *http.Request, tx *sql.Tx, user actor, id string, version int, data *json.RawMessage) error {
	return tx.QueryRowContext(r.Context(), `SELECT $1::jsonb || jsonb_build_object('whatsapp_confirmation',`+confirmationJSON+`)
        FROM ipo_pos.transaction_confirmations q WHERE q.business_id=$2 AND q.transaction_id=$3 AND q.transaction_version=$4`,
		string(*data), user.BusinessID, id, version).Scan(data)
}
