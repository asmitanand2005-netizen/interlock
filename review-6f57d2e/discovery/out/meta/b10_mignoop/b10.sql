-- Two-step constraint, as deployed.
SET lock_timeout = '750ms';
ALTER TABLE parcels ADD CONSTRAINT parcels_weight_ck CHECK (weight > 0) NOT VALID;
ALTER TABLE parcels VALIDATE CONSTRAINT parcels_weight_ck;

CREATE TABLE zz_after (id int);
