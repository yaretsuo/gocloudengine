-- Run by the Docker deployment after application migrations. This schema is
-- independent of the RC1/A02 migration catalog and is included in backups.
BEGIN;
-- Match the lock in roles.sql while changing deployment schema and grants.
SELECT pg_catalog.pg_advisory_xact_lock(1717367941, 1);
SET LOCAL ROLE gce_migration;
CREATE SCHEMA IF NOT EXISTS gce_deploy AUTHORIZATION gce_migration;
REVOKE ALL ON SCHEMA gce_deploy FROM PUBLIC, gce_runtime;
GRANT USAGE ON SCHEMA gce_deploy TO gce_runtime;

CREATE TABLE IF NOT EXISTS gce_deploy.completed (
    done boolean PRIMARY KEY DEFAULT true CHECK (done)
);
REVOKE ALL ON gce_deploy.completed FROM PUBLIC, gce_runtime;
GRANT SELECT ON gce_deploy.completed TO gce_runtime;
INSERT INTO gce_deploy.completed (done) SELECT true WHERE EXISTS (SELECT FROM public.users)
ON CONFLICT DO NOTHING;

CREATE OR REPLACE FUNCTION gce_deploy.complete_setup() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    INSERT INTO gce_deploy.completed DEFAULT VALUES ON CONFLICT DO NOTHING;
    RETURN NULL;
END;
$$;
REVOKE ALL ON FUNCTION gce_deploy.complete_setup() FROM PUBLIC, gce_runtime;
CREATE OR REPLACE TRIGGER gce_complete_setup AFTER INSERT ON public.users
FOR EACH ROW EXECUTE FUNCTION gce_deploy.complete_setup();
COMMIT;
