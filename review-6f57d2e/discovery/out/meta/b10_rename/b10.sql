-- Two-step constraint, as deployed.
SET lock_timeout = '750ms';
ALTER TABLE zz_parcels ADD CONSTRAINT parcels_weight_ck CHECK (weight > 0) NOT VALID;
ALTER TABLE zz_parcels VALIDATE CONSTRAINT parcels_weight_ck;
