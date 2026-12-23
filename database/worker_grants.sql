-- Run as the application schema owner after provisioning the WhatsApp store.
-- worker_role is a separate runtime login, never the HTTP API login.
GRANT USAGE ON SCHEMA ipo_pos, whatsapp TO :"worker_role";
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA whatsapp TO :"worker_role";
REVOKE INSERT, UPDATE, DELETE ON whatsapp.whatsmeow_version FROM :"worker_role";

GRANT SELECT, UPDATE ON ipo_pos.ipo_import_runs TO :"worker_role";
GRANT SELECT, INSERT, UPDATE ON ipo_pos.ipos, ipo_pos.ipo_subscriptions,
    ipo_pos.ipo_reservations, ipo_pos.ipo_promoter_shareholdings,
    ipo_pos.ipo_anchor_lockins TO :"worker_role";
GRANT DELETE ON ipo_pos.ipo_reservations TO :"worker_role";
GRANT EXECUTE ON FUNCTION ipo_pos.capture_ipo_dashboard_basis(uuid) TO :"worker_role";

GRANT SELECT ON ipo_pos.businesses, ipo_pos.users, ipo_pos.business_memberships,
    ipo_pos.customers, ipo_pos.transactions TO :"worker_role";
-- PostgreSQL row locks require update privileges on at least one column.
GRANT UPDATE (id) ON ipo_pos.businesses, ipo_pos.users TO :"worker_role";
GRANT UPDATE (user_id) ON ipo_pos.business_memberships TO :"worker_role";
GRANT SELECT, INSERT, UPDATE ON ipo_pos.whatsapp_accounts, ipo_pos.whatsapp_number_checks,
    ipo_pos.contact_profile_revisions TO :"worker_role";
GRANT SELECT, UPDATE ON ipo_pos.transaction_confirmations TO :"worker_role";
GRANT SELECT, INSERT, UPDATE, DELETE ON ipo_pos.login_attempts, ipo_pos.profile_push_outbox TO :"worker_role";
GRANT SELECT, UPDATE, DELETE ON ipo_pos.directory_push_outbox, ipo_pos.business_push_outbox TO :"worker_role";
GRANT SELECT, DELETE ON ipo_pos.push_devices TO :"worker_role";
GRANT SELECT (id, user_id, business_id, whatsapp_account_id, auth_generation,
    play_session, refresh_expires_at, expires_at) ON ipo_pos.login_sessions TO :"worker_role";
