-- TOPO-03 takes 0022; AFED-03 reserves 0019 and TOPO-04 0021. A platform
-- federation's name is unique, since 7.x's createFederation answers 409 for
-- a taken one; the index settles two creates that cannot see each other.
-- +up
CREATE UNIQUE INDEX platform_federations_name ON platform_federations (name);
-- +down
DROP INDEX platform_federations_name;
