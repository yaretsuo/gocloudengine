-- Run as the cluster administrator, on both new and existing databases.
-- Never REASSIGN OWNED by postgres: that can affect unrelated cluster objects.
\getenv runtime_password GCE_RUNTIME_PASSWORD
\getenv migration_password GCE_MIGRATION_PASSWORD
BEGIN;
-- Serialize the bootstrap and grants jobs before they update pg_authid.
SELECT pg_catalog.pg_advisory_xact_lock(1717367941, 1);
SELECT 'CREATE ROLE gce_runtime LOGIN' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname='gce_runtime') \gexec
SELECT 'CREATE ROLE gce_migration LOGIN' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname='gce_migration') \gexec
ALTER ROLE gce_runtime WITH LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'runtime_password';
ALTER ROLE gce_migration WITH LOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'migration_password';
-- Remove old inherited or SET ROLE privileges from the runtime identity.
SELECT format('REVOKE %I FROM gce_runtime',r.rolname) FROM pg_auth_members m JOIN pg_roles r ON r.oid=m.roleid
 WHERE m.member=(SELECT oid FROM pg_roles WHERE rolname='gce_runtime') \gexec
SELECT format('REVOKE ALL ON DATABASE %I FROM PUBLIC, gce_runtime',current_database()) \gexec
SELECT format('GRANT CONNECT ON DATABASE %I TO gce_runtime, gce_migration',current_database()) \gexec
SELECT format('GRANT CREATE ON DATABASE %I TO gce_migration',current_database()) \gexec
REVOKE ALL ON SCHEMA public FROM PUBLIC, gce_runtime;
ALTER SCHEMA public OWNER TO gce_migration;
GRANT USAGE ON SCHEMA public TO gce_runtime;

-- Transfer only this application's schema objects, including old-volume tables
-- and schema_migrations, to the non-superuser migration owner.
SELECT format('ALTER TABLE public.%I OWNER TO gce_migration',tablename) FROM pg_tables WHERE schemaname='public' \gexec
SELECT format('ALTER SEQUENCE public.%I OWNER TO gce_migration',sequencename) FROM pg_sequences WHERE schemaname='public' \gexec
SELECT format('ALTER FUNCTION %s OWNER TO gce_migration',p.oid::regprocedure) FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname='public' AND p.prokind='f'
 AND NOT EXISTS(SELECT 1 FROM pg_depend d WHERE d.classid='pg_proc'::regclass AND d.objid=p.oid AND d.deptype='e') \gexec

REVOKE ALL ON ALL TABLES IN SCHEMA public FROM PUBLIC, gce_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM PUBLIC, gce_runtime;
-- Future schema changes fail closed until this explicit grants step is rerun.
ALTER DEFAULT PRIVILEGES FOR ROLE gce_migration IN SCHEMA public REVOKE ALL ON TABLES FROM gce_runtime;
-- pg_restore --no-acl recreates functions with the restoring role's defaults.
ALTER DEFAULT PRIVILEGES FOR ROLE gce_migration REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
SELECT format('GRANT SELECT,INSERT,UPDATE,DELETE ON public.%I TO gce_runtime',tablename)
 FROM pg_tables WHERE schemaname='public' AND tablename IN ('refresh_tokens','folders','files','shares','file_versions','version_actions') \gexec
SELECT 'GRANT SELECT,INSERT,DELETE,UPDATE(last_used_at,revoked_at,revocation_reason) ON public.personal_api_keys TO gce_runtime',
       'GRANT INSERT(api_key_id,api_key_permissions) ON public.admin_audit TO gce_runtime'
 WHERE to_regclass('public.personal_api_keys') IS NOT NULL \gexec
SELECT 'GRANT SELECT,INSERT,UPDATE ON public.users TO gce_runtime'
 WHERE to_regclass('public.users') IS NOT NULL \gexec
SELECT 'GRANT SELECT,INSERT,UPDATE ON public.upload_operations TO gce_runtime'
 WHERE to_regclass('public.upload_operations') IS NOT NULL \gexec
SELECT 'GRANT SELECT ON public.schema_migrations TO gce_runtime'
 WHERE to_regclass('public.schema_migrations') IS NOT NULL \gexec
SELECT 'GRANT SELECT ON public.admin_audit TO gce_runtime',
       'GRANT INSERT (id,source,actor_id,target_id,action,old_email,new_email,old_role,new_role,old_blocked,new_blocked,old_quota_bytes,new_quota_bytes,family_id) ON public.admin_audit TO gce_runtime'
 WHERE to_regclass('public.admin_audit') IS NOT NULL \gexec
SELECT 'GRANT SELECT,INSERT,DELETE ON public.admin_confirmations TO gce_runtime'
 WHERE to_regclass('public.admin_confirmations') IS NOT NULL \gexec
SELECT 'REVOKE ALL ON FUNCTION public.prune_admin_audit(bigint,integer) FROM PUBLIC, gce_runtime',
       'GRANT EXECUTE ON FUNCTION public.prune_admin_audit(bigint,integer) TO gce_runtime'
 WHERE to_regprocedure('public.prune_admin_audit(bigint,integer)') IS NOT NULL \gexec
COMMIT;
