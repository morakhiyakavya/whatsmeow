BEGIN;

-- NULL identifies the existing self-chat and pairing flows.
ALTER TABLE ipo_pos.login_attempts ADD COLUMN otp_failures smallint
    CHECK (otp_failures IS NULL OR (otp_failures BETWEEN 0 AND 5 AND recovery_hash IS NOT NULL));

COMMIT;
