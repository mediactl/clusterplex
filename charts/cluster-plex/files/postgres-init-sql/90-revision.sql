-- Made from the scripts before it by cluster-plex (pkg/plex/bootstrap.InitSQL). Do not edit:
-- it is what the manager's own start sends an empty database, for the server
-- that makes the database to run instead.
DO $clusterplex$ BEGIN
  PERFORM pg_catalog.set_config('clusterplex.found_search_path', pg_catalog.current_setting('search_path'), false);
  EXECUTE pg_catalog.format('SET ROLE %I', (SELECT pg_catalog.pg_get_userbyid(datdba) FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database()));
END $clusterplex$;
SET search_path TO "plex";
COMMENT ON SCHEMA "plex" IS 'clusterplex/schema-revision=87d1500afa2ed65e74ea9b3d5883e7deb41ed78e487bc868a07bdfd9bc39cecb';
RESET ROLE;
DO $clusterplex$ DECLARE found text := pg_catalog.current_setting('clusterplex.found_search_path'); BEGIN
  RESET ALL;
  PERFORM pg_catalog.set_config('search_path', found, false);
END $clusterplex$;
