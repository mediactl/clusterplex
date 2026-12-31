-- Made from pg_compat_functions.sql by cluster-plex (pkg/plex/bootstrap.InitSQL). Do not edit:
-- it is what the manager's own start sends an empty database, for the server
-- that makes the database to run instead.
DO $clusterplex$ BEGIN
  PERFORM pg_catalog.set_config('clusterplex.found_search_path', pg_catalog.current_setting('search_path'), false);
  EXECUTE pg_catalog.format('SET ROLE %I', (SELECT pg_catalog.pg_get_userbyid(datdba) FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database()));
END $clusterplex$;
SET search_path TO "plex";
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OR REPLACE FUNCTION public.jsonb_mergepatch(target jsonb, patch jsonb)
RETURNS jsonb
LANGUAGE plpgsql
IMMUTABLE
STRICT
PARALLEL SAFE
AS $fn$
DECLARE
    result jsonb;
    k text;
    v jsonb;
BEGIN
    -- RFC 7396: non-object patch replaces target entirely.
    IF jsonb_typeof(patch) <> 'object' THEN
        RETURN patch;
    END IF;

    -- RFC 7396: object patch against non-object target starts from {}.
    IF jsonb_typeof(target) <> 'object' THEN
        result := '{}'::jsonb;
    ELSE
        result := target;
    END IF;

    FOR k, v IN SELECT e.key, e.value FROM jsonb_each(patch) AS e(key, value) LOOP
        -- RFC 7396: null in patch means remove key.
        IF v = 'null'::jsonb THEN
            result := result - k;
        ELSIF (result ? k)
              AND jsonb_typeof(result -> k) = 'object'
              AND jsonb_typeof(v) = 'object' THEN
            result := jsonb_set(result, ARRAY[k], public.jsonb_mergepatch(result -> k, v), true);
        ELSE
            result := jsonb_set(result, ARRAY[k], v, true);
        END IF;
    END LOOP;

    RETURN result;
END;
$fn$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 4: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OR REPLACE FUNCTION public.json_valid(val text)
RETURNS boolean AS $$
BEGIN
  IF val IS NULL THEN
    RETURN NULL;
  END IF;
  PERFORM val::json;
  RETURN TRUE;
EXCEPTION WHEN OTHERS THEN
  RETURN FALSE;
END;
$$ LANGUAGE plpgsql IMMUTABLE$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 45: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OR REPLACE FUNCTION public.eq_bool_int(b boolean, i integer)
RETURNS boolean AS $$
BEGIN
  RETURN (b = (i <> 0));
END;
$$ LANGUAGE plpgsql IMMUTABLE$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 58: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OR REPLACE FUNCTION public.eq_int_bool(i integer, b boolean)
RETURNS boolean AS $$
BEGIN
  RETURN ((i <> 0) = b);
END;
$$ LANGUAGE plpgsql IMMUTABLE$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 65: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$DROP OPERATOR IF EXISTS public.= (boolean, integer)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 72: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OPERATOR public.= (
  PROCEDURE = public.eq_bool_int,
  LEFTARG = boolean,
  RIGHTARG = integer,
  COMMUTATOR = OPERATOR(public.=)
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 73: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$DROP OPERATOR IF EXISTS public.= (integer, boolean)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 80: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OPERATOR public.= (
  PROCEDURE = public.eq_int_bool,
  LEFTARG = integer,
  RIGHTARG = boolean,
  COMMUTATOR = OPERATOR(public.=)
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 81: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OR REPLACE FUNCTION public.integer_equals_text(integer, text)
RETURNS boolean
LANGUAGE sql
IMMUTABLE
AS $$
    SELECT $1 = $2::integer;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 94: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OR REPLACE FUNCTION public.text_equals_integer(text, integer)
RETURNS boolean
LANGUAGE sql
IMMUTABLE
AS $$
    SELECT $1::integer = $2;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 102: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$DROP OPERATOR IF EXISTS public.= (integer, text)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 110: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OPERATOR public.= (
  FUNCTION = public.integer_equals_text,
  LEFTARG = integer,
  RIGHTARG = text,
  COMMUTATOR = OPERATOR(public.=)
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 111: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$DROP OPERATOR IF EXISTS public.= (text, integer)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 118: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OPERATOR public.= (
  FUNCTION = public.text_equals_integer,
  LEFTARG = text,
  RIGHTARG = integer,
  COMMUTATOR = OPERATOR(public.=)
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 119: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$DO $drop_reject_empty$
DECLARE
    fn regprocedure;
BEGIN
    FOR fn IN
        SELECT p.oid::regprocedure FROM pg_proc p WHERE p.proname = 'reject_empty_statistics'
    LOOP
        EXECUTE format('DROP FUNCTION IF EXISTS %s CASCADE', fn);
    END LOOP;
END
$drop_reject_empty$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 136: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$DO $levenshtein$
DECLARE
    ext_schema name;
    wrapped boolean := false;
BEGIN
    BEGIN
        CREATE SCHEMA IF NOT EXISTS plex_fuzzy;
        CREATE EXTENSION IF NOT EXISTS fuzzystrmatch WITH SCHEMA plex_fuzzy;
    EXCEPTION WHEN OTHERS THEN
        RAISE NOTICE 'fuzzystrmatch not installed (%)', SQLERRM;
    END;

    -- The extension's own function, wherever an administrator put it.
    SELECT n.nspname INTO ext_schema
      FROM pg_proc p
      JOIN pg_namespace n ON n.oid = p.pronamespace
      JOIN pg_depend d ON d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e'
      JOIN pg_extension e ON e.oid = d.refobjid AND e.extname = 'fuzzystrmatch'
     WHERE p.proname = 'levenshtein' AND p.pronargs = 2
     LIMIT 1;

    IF ext_schema = 'public' THEN
        -- Already at the name PMS calls, where no wrapper can stand: it
        -- answers, case as written.
        RAISE NOTICE 'fuzzystrmatch is installed in public; its levenshtein() serves voice search as it is';
        RETURN;
    END IF;

    IF ext_schema IS NOT NULL THEN
        -- Refused when this role may not use the schema the extension is in
        -- (an administrator's, never granted): the PL/pgSQL one below then.
        BEGIN
            EXECUTE format($f$
                CREATE OR REPLACE FUNCTION public.levenshtein(a text, b text) RETURNS integer
                LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
                AS 'SELECT %I.levenshtein(left(lower(a), 255), left(lower(b), 255))'
            $f$, ext_schema);
            PERFORM public.levenshtein('a', 'b');
            wrapped := true;
        EXCEPTION WHEN OTHERS THEN
            RAISE NOTICE 'fuzzystrmatch in schema % cannot be used (%)', ext_schema, SQLERRM;
        END;
    END IF;

    IF NOT wrapped THEN
        RAISE NOTICE 'levenshtein() is the PL/pgSQL one';
        CREATE OR REPLACE FUNCTION public.levenshtein(a text, b text) RETURNS integer
        LANGUAGE plpgsql IMMUTABLE STRICT PARALLEL SAFE
        AS $fn$
        DECLARE
            s text[] := string_to_array(left(lower(a), 255), NULL);
            t text[] := string_to_array(left(lower(b), 255), NULL);
            n int := coalesce(array_length(s, 1), 0);
            m int := coalesce(array_length(t, 1), 0);
            prev int[];
            cur int[];
            c text;
            v int;
        BEGIN
            IF n = 0 THEN RETURN m; END IF;
            IF m = 0 THEN RETURN n; END IF;
            prev := array(SELECT generate_series(0, m));
            FOR i IN 1..n LOOP
                c := s[i];
                cur := ARRAY[i];
                FOR j IN 1..m LOOP
                    v := prev[j] + (c <> t[j])::int;
                    IF prev[j + 1] + 1 < v THEN v := prev[j + 1] + 1; END IF;
                    IF cur[j] + 1 < v THEN v := cur[j] + 1; END IF;
                    cur := cur || v;
                END LOOP;
                prev := cur;
            END LOOP;
            RETURN prev[m + 1];
        END
        $fn$;
    END IF;
END
$levenshtein$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 163: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$DO $icu_root_numeric$
DECLARE
    locale text;
BEGIN
    -- The locale's column is colliculocale from PostgreSQL 15, colllocale
    -- from 17, and collcollate before both.
    SELECT coalesce(to_jsonb(c) ->> 'colllocale', to_jsonb(c) ->> 'colliculocale', to_jsonb(c) ->> 'collcollate')
      INTO locale
      FROM pg_collation c JOIN pg_namespace n ON n.oid = c.collnamespace
     WHERE n.nspname = 'plex' AND c.collname = 'icu_root' AND c.collprovider = 'i';
    IF locale = 'und' THEN
        PERFORM set_config('lock_timeout', '10s', true);
        DROP COLLATION IF EXISTS plex.icu_root_und;
        ALTER COLLATION plex.icu_root RENAME TO icu_root_und;
        CREATE COLLATION plex.icu_root (provider = icu, locale = 'und-u-kn');
    END IF;
END
$icu_root_numeric$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 253: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$DO $auto_select_default$
DECLARE
    col name;
BEGIN
    FOR col IN
        SELECT column_name FROM information_schema.columns
         WHERE table_schema = 'plex' AND table_name = 'accounts'
           AND column_name IN ('auto_select_subtitle', 'auto_select_audio')
           AND column_default = '1'
    LOOP
        PERFORM set_config('lock_timeout', '10s', true);
        EXECUTE format('ALTER TABLE plex.accounts ALTER COLUMN %I SET DEFAULT 0', col);
    END LOOP;
END
$auto_select_default$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'pg_compat_functions.sql line 276: %', SQLERRM; END $clusterplex_do$;
RESET ROLE;
DO $clusterplex$ DECLARE found text := pg_catalog.current_setting('clusterplex.found_search_path'); BEGIN
  RESET ALL;
  PERFORM pg_catalog.set_config('search_path', found, false);
END $clusterplex$;
