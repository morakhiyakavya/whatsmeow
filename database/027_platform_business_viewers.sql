BEGIN;

CREATE TABLE ipo_pos.platform_business_viewers (
    user_id uuid PRIMARY KEY REFERENCES ipo_pos.users(id) ON DELETE CASCADE
);

CREATE VIEW ipo_pos.business_access AS
SELECT m.user_id, b.id AS business_id, b.name, m.role
FROM ipo_pos.business_memberships m
JOIN ipo_pos.businesses b ON b.id=m.business_id
WHERE m.disabled_at IS NULL AND b.archived_at IS NULL
UNION ALL
SELECT v.user_id, b.id, b.name, 'viewer'
FROM ipo_pos.platform_business_viewers v
CROSS JOIN ipo_pos.businesses b
WHERE b.archived_at IS NULL AND NOT EXISTS (
    SELECT 1 FROM ipo_pos.business_memberships m
    WHERE m.business_id=b.id AND m.user_id=v.user_id AND m.disabled_at IS NULL
);

COMMIT;
