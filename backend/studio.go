package main

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
)

// Customer renames and IST midnight change the view even without a ledger edit.
type studioSnapshot struct {
	Business string `json:"business_id"`
	Revision string `json:"revision"`
	Date     string `json:"date"`
	Stamp    string `json:"stamp"`
}

func (a *api) studioRead(r *http.Request, user actor) (*sql.Tx, studioSnapshot, error) {
	s := studioSnapshot{Business: user.BusinessID}
	tx, err := a.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, s, err
	}
	var directory string
	err = tx.QueryRowContext(r.Context(), `SELECT
        COALESCE((SELECT revision FROM ipo_pos.business_data_revisions WHERE business_id=$1),0)::text,
        COALESCE((SELECT revision FROM ipo_pos.contact_directory_revisions WHERE business_id=$1),0)::text,
        (now() AT TIME ZONE 'Asia/Kolkata')::date::text`, s.Business).Scan(&s.Revision, &directory, &s.Date)
	if err != nil {
		tx.Rollback()
		return nil, s, err
	}
	s.Stamp = s.Revision + "." + directory + "." + s.Date
	return tx, s, nil
}

type studioOverview struct {
	studioSnapshot
	Desk json.RawMessage `json:"desk"`
}

func (a *api) studioHome(w http.ResponseWriter, r *http.Request, user actor) {
	tx, s, err := a.studioRead(r, user)
	if err != nil {
		dbFailure(w, err)
		return
	}
	defer tx.Rollback()
	if r.URL.Query().Get("since") == s.Stamp {
		writeJSON(w, 200, struct {
			studioSnapshot
			Unchanged bool `json:"unchanged"`
		}{s, true})
		return
	}
	home, err := studioTotals(r, tx, s)
	if err != nil {
		dbFailure(w, err)
		return
	}
	writeJSON(w, 200, home)
}

func studioTotals(r *http.Request, tx *sql.Tx, s studioSnapshot) (studioOverview, error) {
	// Group once, returning one compact row per current or retained issue.
	var desk json.RawMessage
	err := tx.QueryRowContext(r.Context(), `WITH trades AS MATERIALIZED (
      SELECT ipo_id, count(*) AS trades,
        count(*) FILTER (WHERE today AND quantity>0) AS buys,
        count(*) FILTER (WHERE today AND quantity<0) AS sells,
        sum(total_amount) FILTER (WHERE today AND quantity>0) AS bought,
        sum(-total_amount) FILTER (WHERE today AND quantity<0) AS sold
      FROM (SELECT ipo_id,quantity,total_amount,
        (occurred_at AT TIME ZONE 'Asia/Kolkata')::date=$2::date AS today
        FROM ipo_pos.transactions WHERE business_id=$1 AND status='confirmed') t GROUP BY ipo_id
    ), recent AS (
      SELECT customer_id,max(occurred_at) AS last_trade FROM (
        SELECT customer_id,occurred_at FROM ipo_pos.transactions
        WHERE business_id=$1 AND status='confirmed' ORDER BY occurred_at DESC,id DESC LIMIT 100
      ) t GROUP BY customer_id
    ), favourites AS (
      SELECT id,name,phone_number FROM (
        SELECT c.id,c.name,c.phone_number,c.created_at,t.last_trade
        FROM recent t JOIN ipo_pos.customers c ON c.business_id=$1 AND c.id=t.customer_id
        WHERE c.archived_at IS NULL
        UNION ALL
        (SELECT c.id,c.name,c.phone_number,c.created_at,NULL
         FROM ipo_pos.customers c WHERE c.business_id=$1 AND c.archived_at IS NULL
           AND NOT EXISTS(SELECT 1 FROM recent t WHERE t.customer_id=c.id)
         ORDER BY c.created_at DESC,c.id DESC LIMIT 4)
      ) picks ORDER BY last_trade DESC NULLS LAST,created_at DESC,id DESC LIMIT 4
    ), issues AS (
      SELECT i.id,i.code,i.name,i.board,i.opens_on,i.closes_on,i.listing_on,i.lot_size,
        i.price_high::text AS price_high,a.gmp::text AS gmp, coalesce(t.trades,0) AS trades,
        hidden.archived, visibility.on_dashboard, art.identity_slot
      FROM ipo_pos.ipos i `+ipoLifecycleJoin+`
      LEFT JOIN ipo_pos.studio_identities art ON art.ipo_id=i.id
      CROSS JOIN LATERAL (SELECT i.archived_at IS NOT NULL OR coalesce(i.source_status,'') IN ('withdrawn','postponed') AS archived) hidden
      CROSS JOIN LATERAL (SELECT NOT hidden.archived AND (lifecycle.selectable_until IS NULL
          OR coalesce(ipo_dates.listing_day + 1,lifecycle.selectable_until) >= $2::date) AS on_dashboard) visibility
      LEFT JOIN trades t ON t.ipo_id=i.id
      LEFT JOIN LATERAL (SELECT gmp FROM ipo_pos.ipo_dashboard_assumption_versions
           WHERE business_id=$1 AND ipo_id=i.id ORDER BY version DESC LIMIT 1) a ON true
      WHERE t.ipo_id IS NOT NULL OR visibility.on_dashboard
    ) SELECT jsonb_build_object('buy',coalesce(sum(bought),0)::text,'sell',coalesce(sum(sold),0)::text,
       'buys',coalesce(sum(buys),0),'sells',coalesce(sum(sells),0),
       'favourites',coalesce((SELECT jsonb_agg(to_jsonb(f)) FROM favourites f),'[]'::jsonb),
       'ipos',coalesce((SELECT jsonb_agg(to_jsonb(i) ORDER BY trades DESC,name,id) FROM issues i),'[]'::jsonb))
       FROM trades`, s.Business, s.Date).Scan(&desk)
	return studioOverview{s, desk}, err
}

type historyFilter struct{ side, day, ipo, form, subject, search string }

func studioFilter(r *http.Request) (historyFilter, bool) {
	q := r.URL.Query()
	side, day, ipo := q.Get("side"), q.Get("today"), q.Get("ipo")
	form, subject, search := q.Get("form"), q.Get("subject"), strings.TrimSpace(q.Get("search"))
	if side != "" && side != "buy" && side != "sell" || day != "" && day != "1" || ipo != "" && !validUUID(ipo) ||
		len(form) > 40 || len(search) > 384 || strings.ContainsRune(search, 0) ||
		subject != "" && subject != "none" && subject != "subject_1" && subject != "subject_2" {
		return historyFilter{}, false
	}
	return historyFilter{side, day, ipo, form, subject, search}, true
}

func (a *api) studioHistory(w http.ResponseWriter, r *http.Request, user actor) {
	p, ok := readPage(w, r)
	if !ok {
		return
	}
	filter, ok := studioFilter(r)
	if !ok {
		fail(w, 400, "invalid_filter", "Invalid transaction filters")
		return
	}
	tx, s, err := a.studioRead(r, user)
	if err != nil {
		dbFailure(w, err)
		return
	}
	defer tx.Rollback()
	if s.Stamp != r.URL.Query().Get("stamp") {
		fail(w, 409, "business_data_changed", "Refresh the desk before loading history")
		return
	}
	history, err := studioPage(r, tx, s, user, filter, p)
	if err != nil {
		dbFailure(w, err)
		return
	}
	writeJSON(w, 200, history)
}

func studioPage(r *http.Request, tx *sql.Tx, s studioSnapshot, user actor, f historyFilter, p page) (map[string]any, error) {
	const where = ` FROM ipo_pos.transactions t
        JOIN ipo_pos.customers c ON c.business_id=t.business_id AND c.id=t.customer_id
        JOIN ipo_pos.ipos i ON i.id=t.ipo_id
        WHERE t.business_id=$1 AND t.status='confirmed'
        AND ($2='' OR ($2='buy')=(t.quantity>0))
        AND ($3='' OR (t.occurred_at>=($4::date::timestamp AT TIME ZONE 'Asia/Kolkata')
          AND t.occurred_at<(($4::date+1)::timestamp AT TIME ZONE 'Asia/Kolkata')))
        AND ($5='' OR t.ipo_id=nullif($5,'')::uuid)
        AND ($6='' OR t.form_type_code=$6) AND ($7='' OR t.category=$7)
        AND ($8='' OR strpos(lower(i.name||' '||i.code||' '||c.name),lower($8))>0)`
	args := []any{s.Business, f.side, f.day, s.Date, f.ipo, f.form, f.subject, f.search}
	var count *int64
	if p.After == nil {
		if err := tx.QueryRowContext(r.Context(), "SELECT count(*)"+where, args...).Scan(&count); err != nil {
			return nil, err
		}
	}
	at, id := p.args()
	rows, err := tx.QueryContext(r.Context(), `SELECT jsonb_build_object(
        'id',t.id,'version',t.version,'ipo_id',i.id,'issue',i.name,'customer',c.name,'form',t.form_type_code,
        'customer_id',t.customer_id,'phone_number',c.phone_number,'occurred_at',t.occurred_at,
        'mine',coalesce(t.created_by_user_id=$12::uuid,false),'salesperson_user_id',t.salesperson_user_id,
        'reason',CASE WHEN t.version>1 THEN t.change_reason END,
        'subject',t.category,'strike',t.ce_pe_value::text,'quantity',t.quantity::text,'rate',t.rate::text,
        'total',t.total_amount::text,'day',(t.occurred_at AT TIME ZONE 'Asia/Kolkata')::date,
        'time',to_char(t.occurred_at AT TIME ZONE 'Asia/Kolkata','FMHH12:MI AM')),t.occurred_at,t.id`+where+
		` AND ($9::timestamptz IS NULL OR (t.occurred_at,t.id)<($9,$10::uuid))
          ORDER BY t.occurred_at DESC,t.id DESC LIMIT $11`, append(args, at, id, p.Limit+1, user.UserID)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]json.RawMessage, 0, p.Limit)
	var last cursor
	var next *string
	for rows.Next() {
		if len(items) == p.Limit {
			raw, _ := json.Marshal(last)
			next = new(base64.RawURLEncoding.EncodeToString(raw))
			break
		}
		var data json.RawMessage
		if err = rows.Scan(&data, &last.At, &last.ID); err != nil {
			return nil, err
		}
		items = append(items, data)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{"business_id": s.Business, "stamp": s.Stamp, "items": items, "count": count, "next_cursor": next}, nil
}

// Read after commit so that aggregation never holds the business revision lock.
// The mutation is authoritative even when the optional cache refresh fails.
func (a *api) studioAfterWrite(r *http.Request, user actor, data json.RawMessage) map[string]any {
	response := map[string]any{"transaction": data}
	filter, ok := studioFilter(r)
	if !ok {
		return response
	}
	tx, s, err := a.studioRead(r, user)
	if err != nil {
		return response
	}
	defer tx.Rollback()
	home, err := studioTotals(r, tx, s)
	if err != nil {
		return response
	}
	response["home"] = home
	if history, err := studioPage(r, tx, s, user, filter, page{Limit: 50}); err == nil {
		response["history"] = history
	}
	return response
}

// The write has already committed. If either read fails, the client can
// refresh normally without resubmitting the saved assumption version.
func (a *api) studioAfterInputs(r *http.Request, user actor, ipo string, data json.RawMessage) any {
	tx, s, err := a.studioRead(r, user)
	if err != nil {
		return data
	}
	defer tx.Rollback()
	position, err := readLivePosition(tx.QueryRowContext(r.Context(), livePositionSQL, s.Business, ipo))
	if err != nil {
		return data
	}
	home, err := studioTotals(r, tx, s)
	if err != nil {
		return data
	}
	var response map[string]any
	if json.Unmarshal(data, &response) != nil {
		return data
	}
	response["home"], response["position"] = home, position
	return response
}
