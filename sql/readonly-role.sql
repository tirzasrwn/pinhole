-- pinhole Layer 1: a role that can only read.
--
-- Run as a superuser or the database owner. Replace:
--   ai_readonly   -> the role pinhole will connect as
--   app_owner     -> the role that owns the application tables
--   yourdb        -> the application database
--   public        -> every schema the agent needs to inspect (repeat per schema)
--
-- The setup deliberately does NOT grant USAGE on sequences: pinhole never needs
-- nextval/currval, and startup verification refuses a role that can write one.

CREATE ROLE ai_readonly LOGIN PASSWORD 'use-a-secret-manager-generated-password'
  NOSUPERUSER NOCREATEDB NOCREATEROLE;

-- Start from an empty slate: PUBLIC grants are the usual accidental hole.
REVOKE ALL ON DATABASE yourdb FROM PUBLIC;
REVOKE ALL ON SCHEMA public FROM PUBLIC;

GRANT CONNECT ON DATABASE yourdb TO ai_readonly;
GRANT USAGE ON SCHEMA public TO ai_readonly;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO ai_readonly;

-- Future tables created by app_owner are readable too.
ALTER DEFAULT PRIVILEGES FOR ROLE app_owner IN SCHEMA public
  GRANT SELECT ON TABLES TO ai_readonly;

-- Belt and braces: make sure the role cannot create anything.
REVOKE CREATE ON SCHEMA public FROM ai_readonly;
REVOKE CREATE ON DATABASE yourdb FROM ai_readonly;

-- Dangerous functions default to EXECUTE for PUBLIC. Revoke them by name so
-- every overload is covered and missing functions/extensions do not abort the
-- script. Extensions (dblink) may live in another schema; add it if needed.
DO $$
DECLARE
  fn record;
BEGIN
  FOR fn IN
    SELECT p.oid::regprocedure AS signature
    FROM pg_proc p
    JOIN pg_namespace n ON n.oid = p.pronamespace
    WHERE n.nspname IN ('pg_catalog', 'public')
      AND p.proname IN (
        'pg_terminate_backend', 'pg_cancel_backend', 'pg_reload_conf',
        'pg_rotate_logfile', 'pg_switch_wal', 'pg_create_restore_point',
        'pg_start_backup', 'pg_stop_backup', 'pg_read_file',
        'pg_read_binary_file', 'pg_ls_dir', 'pg_stat_file',
        'pg_execute_server_program', 'lo_import', 'lo_export', 'dblink',
        'nextval', 'setval'
      )
  LOOP
    EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC', fn.signature::text);
  END LOOP;
END $$;

-- Sequences: no USAGE, no UPDATE.
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM ai_readonly;

-- Verify from a second session after connecting as ai_readonly:
--   SELECT current_user, rolsuper, rolcreatedb, rolcreaterole FROM pg_roles WHERE rolname = current_user;
--   SELECT has_table_privilege('public.some_table', 'INSERT');  -- must be false
-- pinhole itself repeats these checks at startup and refuses to run if any fail.
