BEGIN;

-- One permanent assignment per offering, independent of business, device and edition.
-- A side table keeps the backfill out of the ledger revision and notification triggers.
LOCK TABLE ipo_pos.ipos IN SHARE ROW EXCLUSIVE MODE;
CREATE TABLE ipo_pos.studio_identities (
    ipo_id uuid PRIMARY KEY REFERENCES ipo_pos.ipos(id) ON DELETE CASCADE,
    identity_slot smallint NOT NULL CHECK (identity_slot BETWEEN 0 AND 511)
);

CREATE FUNCTION ipo_pos.studio_identity_slot(offering uuid, ticker text) RETURNS smallint
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
    -- The order matches the Hybrid catalogue. Each colour spans 64 drawings.
    pinned integer := CASE ticker
        WHEN 'MERIDIAN' THEN 0 WHEN 'ASTER' THEN 72 WHEN 'KAVERI' THEN 160
        WHEN 'ORBIT' THEN 216 WHEN 'NEXA' THEN 296 WHEN 'BLOOM' THEN 329
        WHEN 'INDIGOBIO' THEN 432 WHEN 'ARAVALLI' THEN 481 END;
    seed bigint := 2166136261;
    bytes bytea := convert_to(offering::text, 'UTF8');
    today date := (now() AT TIME ZONE 'Asia/Kolkata')::date;
    pairs integer[];
    drawings integer[];
    candidate integer;
BEGIN
    -- Match Studio's FNV-1a first choice. Only the low nine bits affect the slot.
    FOR pos IN 0..length(bytes)-1 LOOP
        seed := ((seed # get_byte(bytes,pos)) * 16777619) & 511;
    END LOOP;
    seed := coalesce(pinned,seed);

    -- Serialize with the existing catalogue writer, including multi-row imports.
    PERFORM pg_advisory_xact_lock(hashtextextended('business-data-catalogue',0));
    SELECT coalesce(array_agg(DISTINCT s.identity_slot::integer),'{}'),
           coalesce(array_agg(DISTINCT s.identity_slot::integer % 64),'{}')
      INTO pairs, drawings
      FROM ipo_pos.studio_identities s JOIN ipo_pos.ipos i ON i.id=s.ipo_id
     WHERE i.archived_at IS NULL AND coalesce(i.source_status,'') NOT IN ('withdrawn','postponed')
       AND coalesce(i.listing_on + 1,
           CASE WHEN i.timeline#>>'{ipo listing,precision}'='date'
                AND pg_input_is_valid(i.timeline#>>'{ipo listing,value}','date')
                THEN (i.timeline#>>'{ipo listing,value}')::date + 1 END,
           CASE WHEN i.catalogue_source='filing' THEN (i.timeline#>>'{closing,value}')::date
                ELSE i.closes_on + 7 END, 'infinity'::date) >= today;
    IF (pinned IS NOT NULL AND NOT pinned = ANY(pairs)) OR cardinality(pairs)=512 THEN
        RETURN seed;
    END IF;
    FOR step IN 0..511 LOOP
        candidate := (seed + step) % 512;
        IF cardinality(drawings)<64 AND candidate % 64 = ANY(drawings) THEN CONTINUE; END IF;
        IF NOT candidate = ANY(pairs) THEN RETURN candidate; END IF;
    END LOOP;
    RETURN seed;
END $$;
REVOKE ALL ON FUNCTION ipo_pos.studio_identity_slot(uuid,text) FROM PUBLIC;

CREATE FUNCTION ipo_pos.assign_studio_identity() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    INSERT INTO ipo_pos.studio_identities(ipo_id,identity_slot)
        VALUES(NEW.id,ipo_pos.studio_identity_slot(NEW.id,NEW.code));
    RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION ipo_pos.assign_studio_identity() FROM PUBLIC;
CREATE TRIGGER studio_identity AFTER INSERT ON ipo_pos.ipos
    FOR EACH ROW EXECUTE FUNCTION ipo_pos.assign_studio_identity();

DO $$
DECLARE issue record;
BEGIN
    FOR issue IN SELECT id,code FROM ipo_pos.ipos
        ORDER BY code IN ('MERIDIAN','ASTER','KAVERI','ORBIT','NEXA','BLOOM','INDIGOBIO','ARAVALLI') DESC,
                 created_at,id
    LOOP
        INSERT INTO ipo_pos.studio_identities(ipo_id,identity_slot)
            VALUES(issue.id,ipo_pos.studio_identity_slot(issue.id,issue.code));
    END LOOP;
END $$;

COMMIT;
