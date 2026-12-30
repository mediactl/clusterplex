-- Made from the manager's start by cluster-plex (pkg/plex/bootstrap.InitSQL). Do not edit:
-- it is what the manager's own start sends an empty database, for the server
-- that makes the database to run instead.
DO $clusterplex$ BEGIN
  PERFORM pg_catalog.set_config('clusterplex.found_search_path', pg_catalog.current_setting('search_path'), false);
  EXECUTE pg_catalog.format('SET ROLE %I', (SELECT pg_catalog.pg_get_userbyid(datdba) FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database()));
END $clusterplex$;
SET search_path TO "plex";
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SCHEMA IF NOT EXISTS "plex"$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'the manager''s start line 1: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE EXTENSION IF NOT EXISTS pg_trgm$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'the manager''s start line 2: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SCHEMA IF NOT EXISTS "plex_fuzzy"$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'the manager''s start line 3: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE EXTENSION IF NOT EXISTS fuzzystrmatch WITH SCHEMA "plex_fuzzy"$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'the manager''s start line 4: %', SQLERRM; END $clusterplex_do$;
RESET ROLE;
DO $clusterplex$ DECLARE found text := pg_catalog.current_setting('clusterplex.found_search_path'); BEGIN
  RESET ALL;
  PERFORM pg_catalog.set_config('search_path', found, false);
END $clusterplex$;
