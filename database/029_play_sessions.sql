BEGIN;

ALTER TABLE ipo_pos.login_sessions
    ADD COLUMN play_session boolean NOT NULL DEFAULT false,
    DROP CONSTRAINT login_sessions_check1,
    ADD CONSTRAINT login_sessions_binding_check CHECK (
        (business_id IS NULL AND whatsapp_account_id IS NULL AND auth_generation IS NULL AND (
            (NOT play_session AND refresh_hash IS NULL AND refresh_expires_at IS NULL)
            OR (play_session AND refresh_hash IS NOT NULL AND refresh_expires_at IS NOT NULL AND refresh_expires_at > created_at)
        )) OR (
            NOT play_session AND business_id IS NOT NULL AND whatsapp_account_id IS NOT NULL
            AND auth_generation IS NOT NULL AND auth_generation > 0
            AND refresh_hash IS NOT NULL AND refresh_expires_at IS NOT NULL AND refresh_expires_at > created_at
        )
    );

CREATE OR REPLACE FUNCTION ipo_pos.revoke_linked_sessions() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE previous_reason text := current_setting('venweb.auth_reason',true);
BEGIN
    IF OLD.device_jid IS NOT NULL AND OLD.auth_generation <> NEW.auth_generation THEN
        PERFORM set_config('venweb.auth_reason','whatsapp_link_changed',true);
        DELETE FROM ipo_pos.login_sessions WHERE user_id=OLD.linked_by_user_id AND NOT play_session;
        PERFORM set_config('venweb.auth_reason',COALESCE(previous_reason,''),true);
        DELETE FROM ipo_pos.login_attempts WHERE business_id=OLD.business_id AND whatsapp_account_id=OLD.id;
        UPDATE ipo_pos.transaction_confirmations SET status='cancelled',error_code='sender_unlinked'
            WHERE business_id=OLD.business_id AND whatsapp_account_id=OLD.id AND status='pending';
    END IF;
    RETURN NEW;
END $$;

COMMIT;
