BEGIN;

-- Legacy rows keep the original shares-per-bid convention. A new selection
-- can be recorded before the business has a demand estimate.
ALTER TABLE ipo_pos.ipo_dashboard_assumption_versions
    ADD COLUMN shareholder_lots bigint CHECK (shareholder_lots > 0);

COMMIT;
