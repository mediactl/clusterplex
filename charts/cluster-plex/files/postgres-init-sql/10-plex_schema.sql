-- Made from plex_schema.sql by cluster-plex (pkg/plex/bootstrap.InitSQL). Do not edit:
-- it is what the manager's own start sends an empty database, for the server
-- that makes the database to run instead.
DO $clusterplex$ BEGIN
  PERFORM pg_catalog.set_config('clusterplex.found_search_path', pg_catalog.current_setting('search_path'), false);
  EXECUTE pg_catalog.format('SET ROLE %I', (SELECT pg_catalog.pg_get_userbyid(datdba) FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database()));
END $clusterplex$;
SET search_path TO "plex";
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$SET statement_timeout = 0$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 10: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$SET lock_timeout = 0$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 11: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$SET idle_in_transaction_session_timeout = 0$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 12: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$SET client_encoding = 'UTF8'$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 13: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$SET standard_conforming_strings = on$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 14: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$SELECT pg_catalog.set_config('search_path', '', false)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 15: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$SET check_function_bodies = false$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 16: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$SET xmloption = content$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 17: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$SET client_min_messages = warning$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 18: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$SET row_security = off$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 19: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SCHEMA plex$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 25: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA plex$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 37: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE EXTENSION IF NOT EXISTS unaccent WITH SCHEMA plex$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 44: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_collation c JOIN pg_namespace n ON n.oid = c.collnamespace
                   WHERE n.nspname = 'plex' AND c.collname = 'nocase') THEN
        BEGIN
            CREATE COLLATION plex.nocase (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
        EXCEPTION WHEN OTHERS THEN
            RAISE NOTICE 'plex.nocase not created (%: %); tags.tag, metadata_items.title_sort and library_sections.name_sort stay case-sensitive', SQLSTATE, SQLERRM;
        END;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_collation c JOIN pg_namespace n ON n.oid = c.collnamespace
                   WHERE n.nspname = 'plex' AND c.collname = 'icu_root') THEN
        BEGIN
            CREATE COLLATION plex.icu_root (provider = icu, locale = 'und-u-kn');
        EXCEPTION WHEN OTHERS THEN
            RAISE NOTICE 'plex.icu_root not created (%: %)', SQLSTATE, SQLERRM;
        END;
    END IF;
END $$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 59: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$DO $$
DECLARE
    ns text;
BEGIN
    SELECT n.nspname INTO ns FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
     WHERE e.extname = 'unaccent';
    IF ns IS NULL THEN
        RAISE EXCEPTION 'extension unaccent is not installed';
    END IF;
    EXECUTE format(
        'CREATE OR REPLACE FUNCTION plex.fold(text) RETURNS text LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS %L',
        format('SELECT %I.unaccent(%L::regdictionary, lower($1)) COLLATE "C"', ns, ns || '.unaccent'));
END $$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 92: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OR REPLACE FUNCTION plex.fts_lexemes(src text, prefix boolean)
RETURNS text
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
AS $$
    SELECT string_agg(
               '''' || replace(replace(l.lexeme, '\', '\\'), '''', '''''') || ''''
               || CASE WHEN prefix THEN ':*' ELSE '' END,
               ' & ' ORDER BY l.positions[1])
      FROM unnest(to_tsvector('simple', plex.fold(src))) AS l
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 114: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OR REPLACE FUNCTION plex.fts_phrase(src text, prefix boolean)
RETURNS text
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
AS $$
    WITH w AS (
        SELECT l.lexeme, p.pos
          FROM unnest(to_tsvector('simple', plex.fold(src))) AS l,
               unnest(l.positions) AS p(pos)
    ), o AS (
        SELECT lexeme, pos,
               pos - lag(pos) OVER (ORDER BY pos, lexeme) AS gap,
               row_number() OVER (ORDER BY pos DESC, lexeme DESC) AS from_end
          FROM w
    )
    SELECT string_agg(
               CASE WHEN gap IS NULL THEN '' ELSE ' <' || gap || '> ' END
               || '''' || replace(replace(lexeme, '\', '\\'), '''', '''''') || ''''
               || CASE WHEN prefix AND from_end = 1 THEN ':*' ELSE '' END,
               '' ORDER BY pos, lexeme)
      FROM o
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 128: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OR REPLACE FUNCTION plex.fts_term(tok text, is_phrase boolean)
RETURNS text
LANGUAGE plpgsql IMMUTABLE STRICT PARALLEL SAFE
AS $$
DECLARE
    neg    boolean := false;
    prefix boolean;
    piece  text;
BEGIN
    IF NOT is_phrase THEN
        IF left(tok, 1) = '-' THEN
            neg := true;
            tok := substr(tok, 2);
        END IF;
        tok := regexp_replace(tok, '^(title|title_sort|original_title|tag):', '');
    END IF;
    prefix := right(tok, 1) = '*';
    tok := rtrim(tok, '*');
    piece := CASE WHEN is_phrase THEN plex.fts_phrase(tok, prefix)
                  ELSE plex.fts_lexemes(tok, prefix) END;
    IF piece IS NULL OR piece = '' THEN
        RETURN NULL;
    END IF;
    IF position(' ' IN piece) > 0 THEN
        piece := '(' || piece || ')';
    END IF;
    IF neg THEN
        piece := '!' || piece;
    END IF;
    RETURN piece;
END
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 155: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OR REPLACE FUNCTION plex.fts_query(term text)
RETURNS tsquery
LANGUAGE plpgsql IMMUTABLE STRICT PARALLEL SAFE
AS $$
DECLARE
    s            text := btrim(term);
    n            int;
    i            int := 1;
    c            text;
    tok          text := '';
    in_phrase    boolean := false;
    do_flush     boolean;
    flush_phrase boolean := false;
    pending_or   boolean := false;
    piece        text;
    cur          text := NULL;      -- the OR group being built
    groups       text[] := '{}';    -- finished OR groups, joined by &
    q            text;
BEGIN
    WHILE length(s) >= 2 AND left(s, 1) = '(' AND right(s, 1) = ')' LOOP
        s := btrim(substr(s, 2, length(s) - 2));
    END LOOP;
    n := length(s);

    -- one past the end closes an open phrase, or ends the last term
    WHILE i <= n + 1 LOOP
        c := CASE WHEN i <= n THEN substr(s, i, 1)
                  WHEN in_phrase THEN '"'
                  ELSE ' ' END;
        do_flush := false;
        IF in_phrase THEN
            IF c = '"' THEN
                do_flush := true;
                flush_phrase := true;
                in_phrase := false;
            ELSE
                tok := tok || c;
            END IF;
        ELSIF c = '"' THEN
            do_flush := true;
            flush_phrase := false;
            in_phrase := true;
        ELSIF c ~ '^\s$' OR c IN ('(', ')') THEN
            do_flush := true;
            flush_phrase := false;
        ELSE
            tok := tok || c;
        END IF;

        IF do_flush AND tok <> '' THEN
            IF tok = 'OR' AND NOT flush_phrase THEN
                pending_or := cur IS NOT NULL;
            ELSE
                piece := plex.fts_term(tok, flush_phrase);
                IF piece IS NOT NULL THEN
                    IF cur IS NULL THEN
                        cur := piece;
                    ELSIF pending_or THEN
                        cur := cur || ' | ' || piece;
                    ELSE
                        groups := groups || cur;
                        cur := piece;
                    END IF;
                END IF;
                pending_or := false;
            END IF;
        END IF;
        IF do_flush THEN
            tok := '';
        END IF;
        i := i + 1;
    END LOOP;

    IF cur IS NOT NULL THEN
        groups := groups || cur;
    END IF;
    IF cardinality(groups) = 0 THEN
        -- a query no row matches, without the empty-tsquery notice
        RETURN '''plex.fts_query.nothing'' & !''plex.fts_query.nothing'''::tsquery;
    END IF;
    SELECT string_agg(CASE WHEN position(' | ' IN g) > 0 THEN '(' || g || ')' ELSE g END, ' & ')
      INTO q
      FROM unnest(groups) AS g;
    RETURN q::tsquery;
END
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 204: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OR REPLACE FUNCTION plex.spellfix_words(src text)
RETURNS SETOF text
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
AS $$
    SELECT DISTINCT w
      FROM regexp_split_to_table(plex.fold(src) COLLATE "C", '[\s[:punct:]]+') AS w
     WHERE length(w) >= 2
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 298: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OR REPLACE FUNCTION plex.spellfix_vocab_add()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    src text;
BEGIN
    IF TG_TABLE_NAME = 'tags' THEN
        src := NEW.tag;
    ELSE
        src := NEW.title;
    END IF;
    IF src IS NOT NULL AND src <> '' THEN
        INSERT INTO plex.spellfix_vocab (word)
        SELECT w FROM plex.spellfix_words(src) AS w
        ON CONFLICT DO NOTHING;
    END IF;
    RETURN NULL;
END
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 307: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.clean_old_statistics_bandwidth() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    cutoff_time BIGINT;
    deleted_count INTEGER;
BEGIN
    -- Only run cleanup every 1000 inserts (check using random)
    -- This prevents running on every single insert
    IF random() > 0.001 THEN
        RETURN NEW;
    END IF;
    
    -- Calculate cutoff: 7 days ago in unix timestamp
    cutoff_time := EXTRACT(EPOCH FROM (NOW() - INTERVAL '7 days'))::BIGINT;
    
    -- Delete old rows (limit to prevent long locks)
    DELETE FROM statistics_bandwidth 
    WHERE id IN (
        SELECT id FROM statistics_bandwidth 
        WHERE at < cutoff_time 
        LIMIT 10000
    );
    
    GET DIAGNOSTICS deleted_count = ROW_COUNT;
    
    IF deleted_count > 0 THEN
        RAISE NOTICE 'Cleaned % old statistics_bandwidth rows', deleted_count;
    END IF;
    
    RETURN NEW;
END;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 334: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.clean_old_statistics_resources() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    cutoff_time BIGINT;
BEGIN
    IF random() > 0.001 THEN
        RETURN NEW;
    END IF;
    
    cutoff_time := EXTRACT(EPOCH FROM (NOW() - INTERVAL '7 days'))::BIGINT;
    
    DELETE FROM statistics_resources 
    WHERE id IN (
        SELECT id FROM statistics_resources 
        WHERE at < cutoff_time 
        LIMIT 10000
    );
    
    RETURN NEW;
END;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 373: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.cleanup_statistics_bandwidth(days_to_keep integer DEFAULT 7) RETURNS integer
    LANGUAGE plpgsql
    AS $$
DECLARE
    cutoff_time BIGINT;
    total_deleted INTEGER := 0;
    batch_deleted INTEGER;
BEGIN
    cutoff_time := EXTRACT(EPOCH FROM (NOW() - (days_to_keep || ' days')::INTERVAL))::BIGINT;
    
    -- Delete in batches to prevent long locks
    LOOP
        DELETE FROM statistics_bandwidth 
        WHERE id IN (
            SELECT id FROM statistics_bandwidth 
            WHERE at < cutoff_time 
            LIMIT 50000
        );
        
        GET DIAGNOSTICS batch_deleted = ROW_COUNT;
        total_deleted := total_deleted + batch_deleted;
        
        EXIT WHEN batch_deleted = 0;
        
        -- Small pause between batches
        PERFORM pg_sleep(0.1);
    END LOOP;
    
    RETURN total_deleted;
END;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 401: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.group_concat(text, text) RETURNS text
    LANGUAGE sql IMMUTABLE
    AS $_$ 
  SELECT string_agg($1, $2) 
$_$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 438: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.group_concat_bigint(state text, val bigint) RETURNS text
    LANGUAGE plpgsql IMMUTABLE
    AS $$
BEGIN
    IF state IS NULL THEN
        RETURN val::text;
    ELSE
        RETURN state || ',' || val::text;
    END IF;
END;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 449: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.group_concat_int(state text, val integer) RETURNS text
    LANGUAGE plpgsql IMMUTABLE
    AS $$
BEGIN
    IF state IS NULL THEN
        RETURN val::text;
    ELSE
        RETURN state || ',' || val::text;
    END IF;
END;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 466: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.group_concat_text(state text, val text) RETURNS text
    LANGUAGE plpgsql IMMUTABLE
    AS $$
BEGIN
    IF state IS NULL THEN
        RETURN val;
    ELSE
        RETURN state || ',' || val;
    END IF;
END;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 483: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.iif(condition boolean, true_val anyelement, false_val anyelement) RETURNS anyelement
    LANGUAGE plpgsql IMMUTABLE
    AS $$
BEGIN
    IF condition THEN
        RETURN true_val;
    ELSE
        RETURN false_val;
    END IF;
END;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 500: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.integer_equals_text(integer, text) RETURNS boolean
    LANGUAGE sql IMMUTABLE
    AS $_$
    SELECT $1 = $2::integer;
$_$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 517: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.maybe_cleanup_statistics() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    ctrl maintenance_control%ROWTYPE;
    cutoff_time BIGINT;
    deleted_count INTEGER;
BEGIN
    -- Get control record for this table
    SELECT * INTO ctrl FROM maintenance_control WHERE table_name = TG_TABLE_NAME;
    
    -- Skip if no control record or cleanup not due yet
    IF ctrl IS NULL OR ctrl.last_cleanup + ctrl.cleanup_interval > NOW() THEN
        RETURN NEW;
    END IF;
    
    -- Calculate cutoff
    cutoff_time := EXTRACT(EPOCH FROM (NOW() - (ctrl.retention_days || ' days')::INTERVAL))::BIGINT;
    
    -- Perform cleanup
    IF TG_TABLE_NAME = 'statistics_bandwidth' THEN
        DELETE FROM statistics_bandwidth WHERE at < cutoff_time;
    ELSIF TG_TABLE_NAME = 'statistics_resources' THEN
        DELETE FROM statistics_resources WHERE at < cutoff_time;
    END IF;
    
    GET DIAGNOSTICS deleted_count = ROW_COUNT;
    
    -- Update last cleanup time
    UPDATE maintenance_control SET last_cleanup = NOW() WHERE table_name = TG_TABLE_NAME;
    
    IF deleted_count > 0 THEN
        RAISE LOG 'Cleaned % rows from %', deleted_count, TG_TABLE_NAME;
    END IF;
    
    RETURN NEW;
END;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 528: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.run_statistics_cleanup(p_days_to_keep integer DEFAULT NULL::integer) RETURNS TABLE(table_name text, rows_deleted bigint)
    LANGUAGE plpgsql
    AS $$
DECLARE
    cutoff_time BIGINT;
    ctrl maintenance_control%ROWTYPE;
    del_count BIGINT;
BEGIN
    FOR ctrl IN SELECT * FROM maintenance_control LOOP
        -- Use parameter if provided, otherwise use table's retention setting
        cutoff_time := EXTRACT(EPOCH FROM (NOW() - (COALESCE(p_days_to_keep, ctrl.retention_days) || ' days')::INTERVAL))::BIGINT;
        
        IF ctrl.table_name = 'statistics_bandwidth' THEN
            DELETE FROM statistics_bandwidth WHERE at < cutoff_time;
        ELSIF ctrl.table_name = 'statistics_resources' THEN
            DELETE FROM statistics_resources WHERE at < cutoff_time;
        END IF;
        
        GET DIAGNOSTICS del_count = ROW_COUNT;
        
        -- Update last cleanup time
        UPDATE maintenance_control SET last_cleanup = NOW() WHERE maintenance_control.table_name = ctrl.table_name;
        
        table_name := ctrl.table_name;
        rows_deleted := del_count;
        RETURN NEXT;
    END LOOP;
END;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 572: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.set_available_at() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF NEW.available_at IS NULL AND NEW.added_at IS NOT NULL THEN
        NEW.available_at := NEW.added_at;
    END IF;
    RETURN NEW;
END;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 607: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.sqlite_typeof(val anyelement) RETURNS text
    LANGUAGE plpgsql IMMUTABLE
    AS $$
BEGIN
    IF val IS NULL THEN
        RETURN 'null';
    END IF;
    CASE pg_typeof(val)::text
        WHEN 'integer', 'bigint', 'smallint' THEN RETURN 'integer';
        WHEN 'real', 'double precision', 'numeric' THEN RETURN 'real';
        WHEN 'text', 'character varying', 'character' THEN RETURN 'text';
        WHEN 'bytea' THEN RETURN 'blob';
        ELSE RETURN 'text';
    END CASE;
END;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 623: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.text_equals_integer(text, integer) RETURNS boolean
    LANGUAGE sql IMMUTABLE
    AS $_$
    SELECT $1::integer = $2;
$_$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 645: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE FUNCTION plex.unixepoch(ts text DEFAULT 'now'::text, modifier text DEFAULT NULL::text) RETURNS bigint
    LANGUAGE plpgsql STABLE
    AS $$
DECLARE
    result TIMESTAMP;
BEGIN
    IF ts = 'now' THEN
        result := NOW();
    ELSE
        result := ts::timestamp;
    END IF;

    IF modifier IS NOT NULL THEN
        result := result + modifier::interval;
    END IF;

    RETURN EXTRACT(EPOCH FROM result)::bigint;
END;
$$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 656: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE AGGREGATE plex.group_concat(integer) (
    SFUNC = plex.group_concat_int,
    STYPE = text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 681: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE AGGREGATE plex.group_concat(bigint) (
    SFUNC = plex.group_concat_bigint,
    STYPE = text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 691: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE AGGREGATE plex.group_concat(text) (
    SFUNC = plex.group_concat_text,
    STYPE = text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 701: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OPERATOR plex.= (
    FUNCTION = plex.integer_equals_text,
    LEFTARG = integer,
    RIGHTARG = text,
    COMMUTATOR = OPERATOR(plex.=)
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 711: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE OPERATOR plex.= (
    FUNCTION = plex.text_equals_integer,
    LEFTARG = text,
    RIGHTARG = integer,
    COMMUTATOR = OPERATOR(plex.=)
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 723: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$SET default_tablespace = ''$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 731: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$SET default_table_access_method = heap$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 733: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.accounts (
    id integer NOT NULL,
    name text,
    created_at bigint,
    updated_at bigint,
    default_audio_language text,
    default_subtitle_language text,
    auto_select_subtitle integer DEFAULT 0,
    auto_select_audio integer DEFAULT 0
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 739: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.accounts_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 755: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.accounts_id_seq OWNED BY plex.accounts.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 768: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.activities (
    id integer NOT NULL,
    parent_id integer,
    type text,
    title text,
    subtitle text,
    scheduled_at bigint,
    started_at bigint,
    finished_at bigint,
    cancelled integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 775: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.activities_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 792: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.activities_id_seq OWNED BY plex.activities.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 805: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.blobs (
    id integer NOT NULL,
    blob bytea,
    linked_type text,
    linked_id integer,
    linked_guid text,
    created_at bigint,
    blob_type integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 812: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.blobs_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 827: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.blobs_id_seq OWNED BY plex.blobs.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 840: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.custom_channels (
    id integer NOT NULL,
    name text,
    description text,
    playlist_id integer,
    start_time bigint,
    ordering integer,
    visibility integer,
    displayed_on integer,
    content_rating text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 849: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.custom_channels_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 866: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.custom_channels_id_seq OWNED BY plex.custom_channels.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 879: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.devices (
    id integer NOT NULL,
    identifier text,
    name text,
    created_at bigint,
    updated_at bigint,
    platform text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 886: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.devices_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 900: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.devices_id_seq OWNED BY plex.devices.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 913: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.directories (
    id integer NOT NULL,
    library_section_id integer,
    parent_directory_id integer,
    path text,
    created_at bigint,
    updated_at bigint,
    deleted_at bigint
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 920: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.directories_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 935: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.directories_id_seq OWNED BY plex.directories.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 948: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.download_queue_items (
    id integer NOT NULL,
    queue_id integer,
    key text,
    "order" integer,
    status integer,
    decision_params text,
    error text,
    decision_result text,
    metadata_item_id integer,
    media_part_id integer,
    expiration bigint,
    extra_data text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 955: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.download_queue_items_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 975: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.download_queue_items_id_seq OWNED BY plex.download_queue_items.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 988: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.download_queues (
    id integer NOT NULL,
    owner integer,
    client_identifier text,
    extra_data text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 995: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.download_queues_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1007: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.download_queues_id_seq OWNED BY plex.download_queues.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1020: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.external_metadata_items (
    id integer,
    external_metadata_source_id integer,
    library_section_id integer,
    metadata_type integer,
    guid text,
    title text,
    parent_title text,
    year integer,
    added_at integer,
    updated_at integer,
    extra_data text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1027: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.external_metadata_sources (
    id integer NOT NULL,
    uri text,
    source_title text,
    user_title text,
    online integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1046: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.external_metadata_sources_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1059: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.external_metadata_sources_id_seq OWNED BY plex.external_metadata_sources.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1072: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.metadata_items (
    id integer NOT NULL,
    library_section_id integer,
    parent_id integer,
    metadata_type integer,
    guid text,
    media_item_count integer,
    title text,
    title_sort text COLLATE plex.nocase,
    original_title text,
    studio text,
    rating double precision,
    rating_count integer,
    tagline text,
    summary text,
    trivia text,
    quotes text,
    content_rating text,
    content_rating_age integer,
    index integer,
    absolute_index integer,
    duration integer,
    user_thumb_url text,
    user_art_url text,
    user_banner_url text,
    user_music_url text,
    user_fields text,
    tags_genre text,
    tags_collection text,
    tags_director text,
    tags_writer text,
    tags_star text,
    originally_available_at bigint,
    available_at bigint,
    expires_at bigint,
    refreshed_at bigint,
    year integer,
    added_at bigint,
    created_at bigint,
    updated_at bigint,
    deleted_at bigint,
    tags_country text,
    extra_data text,
    hash text,
    audience_rating double precision,
    changed_at bigint DEFAULT 0,
    resources_changed_at bigint DEFAULT 0,
    remote integer,
    edition_title text,
    slug text,
    user_clear_logo_url text,
    user_square_art_url text,
    is_adult integer,
    metadata_agent_provider_group_id integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1079: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_items ALTER COLUMN library_section_id SET STATISTICS 200$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1134: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_items ALTER COLUMN metadata_type SET STATISTICS 200$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1135: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE VIEW plex.fts4_metadata_titles AS
 SELECT metadata_items.id AS rowid,
    metadata_items.id AS docid,
    metadata_items.title,
    metadata_items.title_sort,
    metadata_items.original_title
   FROM plex.metadata_items$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1149: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE VIEW plex.fts4_metadata_titles_icu AS
 SELECT metadata_items.id AS rowid,
    metadata_items.id AS docid,
    metadata_items.title,
    metadata_items.title_sort,
    metadata_items.original_title
   FROM plex.metadata_items$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1162: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.tags (
    id integer NOT NULL,
    metadata_item_id integer,
    tag text COLLATE plex.nocase,
    tag_type integer,
    user_thumb_url text,
    user_art_url text,
    user_music_url text,
    created_at bigint,
    updated_at bigint,
    tag_value integer,
    extra_data text,
    key text,
    parent_id integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1175: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE VIEW plex.fts4_tag_titles AS
 SELECT tags.id AS rowid,
    tags.id AS docid,
    tags.tag,
    tags.tag AS title
   FROM plex.tags$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1196: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE VIEW plex.fts4_tag_titles_icu AS
 SELECT tags.id AS rowid,
    tags.id AS docid,
    tags.tag,
    tags.tag AS title
   FROM plex.tags$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1208: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.spellfix_vocab (
    word text NOT NULL,
    CONSTRAINT spellfix_vocab_pkey PRIMARY KEY (word)
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1225: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$DO $$
DECLARE
    ns text;
BEGIN
    SELECT n.nspname INTO ns FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
     WHERE e.extname = 'pg_trgm';
    IF ns IS NULL THEN
        RAISE EXCEPTION 'extension pg_trgm is not installed';
    END IF;
    EXECUTE format('CREATE INDEX IF NOT EXISTS idx_spellfix_vocab_trgm ON plex.spellfix_vocab USING gin (word %I.gin_trgm_ops)', ns);
    -- plex.spellfix_suggest(term, n): the n vocabulary words most similar
    -- to term, as spellfix1's (word, distance, score): distance and score
    -- are 100 * (1 - trigram similarity), 0 for the word itself. The %
    -- operator keeps the lookup on the trigram index and under
    -- pg_trgm.similarity_threshold.
    EXECUTE format($f$
        CREATE OR REPLACE FUNCTION plex.spellfix_suggest(term text, n integer DEFAULT 5)
        RETURNS TABLE(word text, distance integer, score integer)
        LANGUAGE sql STABLE STRICT PARALLEL SAFE
        AS $b$
            SELECT v.word,
                   (100 * (1 - %I.similarity(v.word, q.w)))::integer,
                   (100 * (1 - %I.similarity(v.word, q.w)))::integer
              FROM (SELECT plex.fold(term) AS w) AS q
              JOIN plex.spellfix_vocab AS v ON v.word OPERATOR(%I.%%) q.w
             WHERE q.w <> ''
             ORDER BY %I.similarity(v.word, q.w) DESC, v.word
             LIMIT n
        $b$ $f$, ns, ns, ns, ns);
END $$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1235: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.hub_templates (
    id integer NOT NULL,
    section text,
    identifier text,
    title text,
    home_visibility integer,
    recommended_visibility integer,
    "order" double precision,
    extra_data text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1271: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.hub_templates_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1287: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.hub_templates_id_seq OWNED BY plex.hub_templates.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1300: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.library_section_permissions (
    id integer NOT NULL,
    library_section_id integer,
    account_id integer,
    permission integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1307: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.library_section_permissions_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1319: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.library_section_permissions_id_seq OWNED BY plex.library_section_permissions.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1332: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.library_sections (
    id integer NOT NULL,
    library_id bigint,
    name text,
    name_sort text COLLATE plex.nocase,
    section_type integer,
    language text,
    agent text,
    scanner text,
    user_thumb_url text,
    user_art_url text,
    user_theme_music_url text,
    public integer,
    created_at bigint,
    updated_at bigint,
    scanned_at bigint,
    display_secondary_level integer,
    user_fields text,
    query_xml text,
    query_type integer,
    uuid text,
    changed_at bigint DEFAULT 0,
    content_changed_at bigint DEFAULT 0,
    metadata_agent_provider_group_id integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1339: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.library_sections_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1370: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.library_sections_id_seq OWNED BY plex.library_sections.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1383: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.locatables (
    id integer NOT NULL,
    location_id integer NOT NULL,
    locatable_id integer NOT NULL,
    locatable_type text NOT NULL,
    created_at bigint,
    updated_at bigint,
    extra_data text,
    geocoding_version integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1390: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.locatables_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1406: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.locatables_id_seq OWNED BY plex.locatables.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1419: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.location_places (
    id integer NOT NULL,
    location_id integer,
    guid text NOT NULL
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1426: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.location_places_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1437: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.location_places_id_seq OWNED BY plex.location_places.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1450: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.locations (
    id integer NOT NULL,
    lat_min double precision,
    lat_max double precision,
    lon_min double precision,
    lon_max double precision
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1457: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.locations_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1470: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.locations_id_seq OWNED BY plex.locations.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1483: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.locations_node (
    nodeno integer,
    data bytea
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1490: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.locations_parent (
    nodeno integer,
    parentnode integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1500: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.locations_rowid (
    rowid integer,
    nodeno integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1510: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.maintenance_control (
    table_name text NOT NULL,
    last_cleanup timestamp without time zone DEFAULT '1970-01-01 00:00:00'::timestamp without time zone,
    cleanup_interval interval DEFAULT '01:00:00'::interval,
    retention_days integer DEFAULT 7
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1520: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.media_grabs (
    id integer NOT NULL,
    uuid text,
    status integer,
    error integer,
    metadata_item_id integer,
    media_subscription_id integer,
    extra_data text,
    created_at bigint,
    updated_at bigint
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1532: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.media_grabs_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1549: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.media_grabs_id_seq OWNED BY plex.media_grabs.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1562: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.media_item_settings (
    id integer NOT NULL,
    account_id integer,
    media_item_id integer,
    settings text,
    created_at bigint,
    updated_at bigint
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1569: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.media_item_settings_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1583: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.media_item_settings_id_seq OWNED BY plex.media_item_settings.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1596: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.media_items (
    id integer NOT NULL,
    library_section_id integer,
    section_location_id integer,
    metadata_item_id integer,
    type_id integer,
    width integer,
    height integer,
    size bigint,
    duration integer,
    bitrate integer,
    container text,
    video_codec text,
    audio_codec text,
    display_aspect_ratio double precision,
    frames_per_second double precision,
    audio_channels integer,
    interlaced integer,
    source text,
    hints text,
    display_offset integer,
    settings text,
    created_at bigint,
    updated_at bigint,
    optimized_for_streaming integer,
    deleted_at bigint,
    media_analysis_version integer DEFAULT 0,
    sample_aspect_ratio double precision,
    extra_data text,
    proxy_type integer,
    channel_id integer,
    begins_at bigint,
    ends_at bigint,
    color_trc text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1603: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.media_items_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1644: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.media_items_id_seq OWNED BY plex.media_items.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1657: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.media_part_settings (
    id integer NOT NULL,
    account_id integer,
    media_part_id integer,
    selected_audio_stream_id integer,
    selected_subtitle_stream_id integer,
    settings text,
    created_at bigint,
    updated_at bigint,
    changed_at bigint DEFAULT 0
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1664: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.media_part_settings_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1681: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.media_part_settings_id_seq OWNED BY plex.media_part_settings.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1694: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.media_parts (
    id integer NOT NULL,
    media_item_id integer,
    directory_id integer,
    hash text,
    open_subtitle_hash text,
    file text,
    index integer,
    size bigint,
    duration integer,
    created_at bigint,
    updated_at bigint,
    deleted_at bigint,
    extra_data text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1701: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.media_parts_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1722: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.media_parts_id_seq OWNED BY plex.media_parts.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1735: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.media_provider_resources (
    id integer NOT NULL,
    parent_id integer,
    type integer,
    status integer,
    state integer,
    identifier text,
    protocol text,
    uri text,
    uuid text,
    extra_data text,
    last_seen_at bigint,
    created_at bigint,
    updated_at bigint,
    data bytea
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1742: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.media_provider_resources_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1764: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.media_provider_resources_id_seq OWNED BY plex.media_provider_resources.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1777: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.media_stream_settings (
    id integer NOT NULL,
    account_id integer,
    media_stream_id integer,
    extra_data text,
    created_at bigint,
    updated_at bigint
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1784: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.media_stream_settings_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1798: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.media_stream_settings_id_seq OWNED BY plex.media_stream_settings.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1811: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.media_streams (
    id integer NOT NULL,
    stream_type_id integer,
    media_item_id integer,
    url text,
    codec text,
    language text,
    created_at bigint,
    updated_at bigint,
    index integer,
    media_part_id integer,
    channels integer,
    bitrate integer,
    url_index integer,
    "default" integer DEFAULT 0,
    forced integer DEFAULT 0,
    extra_data text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1818: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.media_streams_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1842: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.media_streams_id_seq OWNED BY plex.media_streams.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1855: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.media_subscriptions (
    id integer NOT NULL,
    "order" double precision,
    metadata_type integer,
    target_metadata_item_id integer,
    target_library_section_id integer,
    target_section_location_id integer,
    extra_data text,
    created_at bigint,
    updated_at bigint
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1862: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.media_subscriptions_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1879: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.media_subscriptions_id_seq OWNED BY plex.media_subscriptions.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1892: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.metadata_agent_provider_group_items (
    id integer NOT NULL,
    metadata_agent_provider_group_id integer NOT NULL,
    metadata_agent_provider_id integer NOT NULL,
    "order" double precision
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1899: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.metadata_agent_provider_group_items_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1911: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.metadata_agent_provider_group_items_id_seq OWNED BY plex.metadata_agent_provider_group_items.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1924: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.metadata_agent_provider_groups (
    id integer NOT NULL,
    title text,
    primary_identifier text,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    extra_data text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1931: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.metadata_agent_provider_groups_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1945: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.metadata_agent_provider_groups_id_seq OWNED BY plex.metadata_agent_provider_groups.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1958: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.metadata_agent_providers (
    id integer NOT NULL,
    identifier text,
    title text,
    uri text,
    agent_type integer,
    metadata_types text,
    online integer,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    extra_data text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1965: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.metadata_agent_providers_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1983: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.metadata_agent_providers_id_seq OWNED BY plex.metadata_agent_providers.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 1996: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.metadata_item_accounts (
    id integer NOT NULL,
    account_id integer,
    metadata_item_id integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2003: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.metadata_item_accounts_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2014: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.metadata_item_accounts_id_seq OWNED BY plex.metadata_item_accounts.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2027: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.metadata_item_clusterings (
    id integer NOT NULL,
    metadata_item_id integer,
    metadata_item_cluster_id integer,
    index integer,
    version integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2034: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.metadata_item_clusterings_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2047: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.metadata_item_clusterings_id_seq OWNED BY plex.metadata_item_clusterings.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2060: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.metadata_item_clusters (
    id integer NOT NULL,
    zoom_level integer,
    library_section_id integer,
    title text,
    count integer,
    starts_at bigint,
    ends_at bigint,
    extra_data text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2067: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.metadata_item_clusters_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2083: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.metadata_item_clusters_id_seq OWNED BY plex.metadata_item_clusters.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2096: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.metadata_item_setting_markers (
    id integer NOT NULL,
    marker_type integer NOT NULL,
    metadata_item_setting_id integer NOT NULL,
    start_time_offset integer NOT NULL,
    end_time_offset integer,
    title text,
    created_at bigint,
    updated_at bigint,
    extra_data text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2103: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.metadata_item_setting_markers_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2120: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.metadata_item_setting_markers_id_seq OWNED BY plex.metadata_item_setting_markers.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2133: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.metadata_item_settings (
    id integer NOT NULL,
    account_id integer,
    guid text,
    rating double precision,
    view_offset integer,
    view_count integer,
    last_viewed_at bigint,
    created_at bigint,
    updated_at bigint,
    skip_count integer DEFAULT 0,
    last_skipped_at bigint,
    changed_at bigint DEFAULT 0,
    extra_data text,
    last_rated_at bigint
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2140: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.metadata_item_settings_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2162: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.metadata_item_settings_id_seq OWNED BY plex.metadata_item_settings.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2175: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.metadata_item_views (
    id integer NOT NULL,
    account_id integer,
    guid text,
    metadata_type integer,
    library_section_id integer,
    grandparent_title text,
    parent_index integer,
    parent_title text,
    index integer,
    title text,
    thumb_url text,
    viewed_at bigint,
    grandparent_guid text,
    originally_available_at bigint,
    device_id integer,
    view_type integer DEFAULT 0
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2182: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.metadata_item_views_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2206: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.metadata_item_views_id_seq OWNED BY plex.metadata_item_views.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2219: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.metadata_items_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2226: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.metadata_items_id_seq OWNED BY plex.metadata_items.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2239: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.metadata_relations (
    id integer NOT NULL,
    metadata_item_id integer,
    related_metadata_item_id integer,
    relation_type integer,
    created_at bigint,
    updated_at bigint
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2248: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.metadata_relations_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2262: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.metadata_relations_id_seq OWNED BY plex.metadata_relations.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2275: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.metadata_subscription_desired_items (
    sub_id integer,
    remote_id text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2282: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.play_queue_generators (
    id integer NOT NULL,
    playlist_id integer,
    metadata_item_id integer,
    uri text,
    "limit" integer,
    continuous integer,
    "order" double precision,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    changed_at bigint DEFAULT 0,
    recursive integer,
    type integer,
    extra_data text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2292: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.play_queue_generators_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2313: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.play_queue_generators_id_seq OWNED BY plex.play_queue_generators.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2326: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.play_queue_items (
    id integer NOT NULL,
    play_queue_id integer,
    metadata_item_id integer,
    "order" double precision,
    up_next integer,
    play_queue_generator_id integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2333: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.play_queue_items_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2347: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.play_queue_items_id_seq OWNED BY plex.play_queue_items.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2360: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.play_queues (
    id integer NOT NULL,
    client_identifier text,
    account_id integer,
    playlist_id integer,
    sync_item_id integer,
    play_queue_generator_id integer,
    generator_start_index integer,
    generator_end_index integer,
    generator_items_count integer,
    generator_ids bytea,
    seed integer,
    current_play_queue_item_id integer,
    last_added_play_queue_item_id integer,
    version integer,
    created_at bigint,
    updated_at bigint,
    metadata_type integer,
    total_items_count integer,
    generator_generator_ids bytea,
    extra_data text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2367: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.play_queues_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2395: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.play_queues_id_seq OWNED BY plex.play_queues.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2408: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.plugin_prefixes (
    id integer NOT NULL,
    plugin_id integer,
    name text,
    prefix text,
    art_url text,
    thumb_url text,
    titlebar_url text,
    share integer,
    has_store_services integer,
    prefs integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2415: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.plugin_prefixes_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2433: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.plugin_prefixes_id_seq OWNED BY plex.plugin_prefixes.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2446: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.plugins (
    id integer NOT NULL,
    identifier text,
    framework_version integer,
    access_count integer,
    installed_at bigint,
    accessed_at bigint,
    modified_at bigint
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2453: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.plugins_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2468: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.plugins_id_seq OWNED BY plex.plugins.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2481: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.preferences (
    id integer NOT NULL,
    name text,
    value text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2488: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.preferences_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2499: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.preferences_id_seq OWNED BY plex.preferences.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2512: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.remote_id_translation (
    id integer NOT NULL,
    type integer,
    local_id integer,
    remote_id text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2519: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.remote_id_translation_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2531: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.remote_id_translation_id_seq OWNED BY plex.remote_id_translation.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2544: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.schema_migrations (
    version text NOT NULL,
    rollback_sql text,
    optimize_on_rollback integer,
    min_version text,
    id serial NOT NULL
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2551: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.section_locations (
    id integer NOT NULL,
    library_section_id integer,
    root_path text,
    available integer DEFAULT 1,
    scanned_at bigint,
    created_at bigint,
    updated_at bigint
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2564: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.section_locations_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2579: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.section_locations_id_seq OWNED BY plex.section_locations.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2592: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.statistics_bandwidth (
    id integer NOT NULL,
    account_id integer,
    device_id integer,
    timespan integer,
    at bigint,
    lan integer,
    bytes bigint
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2601: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.statistics_bandwidth_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2616: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.statistics_bandwidth_id_seq OWNED BY plex.statistics_bandwidth.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2629: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.statistics_media (
    id integer NOT NULL,
    account_id integer,
    device_id integer,
    timespan integer,
    at bigint,
    metadata_type integer,
    count integer,
    duration integer
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2636: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.statistics_media_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2652: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.statistics_media_id_seq OWNED BY plex.statistics_media.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2665: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.statistics_resources (
    id integer NOT NULL,
    timespan integer,
    at bigint,
    host_cpu_utilization double precision,
    process_cpu_utilization double precision,
    host_memory_utilization double precision,
    process_memory_utilization double precision
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2672: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.statistics_resources_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2687: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.statistics_resources_id_seq OWNED BY plex.statistics_resources.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2700: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.taggings (
    id integer NOT NULL,
    metadata_item_id integer,
    tag_id integer,
    index integer,
    text text,
    time_offset integer,
    end_time_offset integer,
    thumb_url text,
    created_at bigint,
    extra_data text
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2707: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.taggings ALTER COLUMN metadata_item_id SET STATISTICS 200$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2719: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.taggings ALTER COLUMN tag_id SET STATISTICS 200$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2720: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.taggings_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2727: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.taggings_id_seq OWNED BY plex.taggings.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2740: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.tags_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2747: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.tags_id_seq OWNED BY plex.tags.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2760: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.versioned_metadata_items (
    id integer NOT NULL,
    metadata_item_id integer,
    generator_id integer,
    target_tag_id integer,
    state integer,
    state_context integer,
    selected_media_id integer,
    version_media_id integer,
    media_decision integer,
    file_size bigint
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2769: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.versioned_metadata_items_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2787: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.versioned_metadata_items_id_seq OWNED BY plex.versioned_metadata_items.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2800: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TABLE plex.view_settings (
    id integer NOT NULL,
    account_id integer,
    client_type text,
    view_group text,
    view_id integer,
    sort_id integer,
    sort_asc integer,
    created_at bigint,
    updated_at bigint
)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2807: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE SEQUENCE plex.view_settings_id_seq
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2824: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER SEQUENCE plex.view_settings_id_seq OWNED BY plex.view_settings.id$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2837: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.accounts ALTER COLUMN id SET DEFAULT nextval('plex.accounts_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2844: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.activities ALTER COLUMN id SET DEFAULT nextval('plex.activities_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2851: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.blobs ALTER COLUMN id SET DEFAULT nextval('plex.blobs_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2858: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.custom_channels ALTER COLUMN id SET DEFAULT nextval('plex.custom_channels_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2865: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.devices ALTER COLUMN id SET DEFAULT nextval('plex.devices_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2872: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.directories ALTER COLUMN id SET DEFAULT nextval('plex.directories_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2879: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.download_queue_items ALTER COLUMN id SET DEFAULT nextval('plex.download_queue_items_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2886: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.download_queues ALTER COLUMN id SET DEFAULT nextval('plex.download_queues_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2893: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.external_metadata_sources ALTER COLUMN id SET DEFAULT nextval('plex.external_metadata_sources_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2900: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.hub_templates ALTER COLUMN id SET DEFAULT nextval('plex.hub_templates_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2907: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.library_section_permissions ALTER COLUMN id SET DEFAULT nextval('plex.library_section_permissions_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2914: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.library_sections ALTER COLUMN id SET DEFAULT nextval('plex.library_sections_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2921: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.locatables ALTER COLUMN id SET DEFAULT nextval('plex.locatables_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2928: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.location_places ALTER COLUMN id SET DEFAULT nextval('plex.location_places_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2935: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.locations ALTER COLUMN id SET DEFAULT nextval('plex.locations_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2942: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_grabs ALTER COLUMN id SET DEFAULT nextval('plex.media_grabs_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2949: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_item_settings ALTER COLUMN id SET DEFAULT nextval('plex.media_item_settings_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2956: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_items ALTER COLUMN id SET DEFAULT nextval('plex.media_items_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2963: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_part_settings ALTER COLUMN id SET DEFAULT nextval('plex.media_part_settings_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2970: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_parts ALTER COLUMN id SET DEFAULT nextval('plex.media_parts_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2977: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_provider_resources ALTER COLUMN id SET DEFAULT nextval('plex.media_provider_resources_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2984: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_stream_settings ALTER COLUMN id SET DEFAULT nextval('plex.media_stream_settings_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2991: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_streams ALTER COLUMN id SET DEFAULT nextval('plex.media_streams_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 2998: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_subscriptions ALTER COLUMN id SET DEFAULT nextval('plex.media_subscriptions_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3005: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_agent_provider_group_items ALTER COLUMN id SET DEFAULT nextval('plex.metadata_agent_provider_group_items_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3012: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_agent_provider_groups ALTER COLUMN id SET DEFAULT nextval('plex.metadata_agent_provider_groups_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3019: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_agent_providers ALTER COLUMN id SET DEFAULT nextval('plex.metadata_agent_providers_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3026: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_item_accounts ALTER COLUMN id SET DEFAULT nextval('plex.metadata_item_accounts_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3033: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_item_clusterings ALTER COLUMN id SET DEFAULT nextval('plex.metadata_item_clusterings_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3040: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_item_clusters ALTER COLUMN id SET DEFAULT nextval('plex.metadata_item_clusters_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3047: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_item_setting_markers ALTER COLUMN id SET DEFAULT nextval('plex.metadata_item_setting_markers_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3054: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_item_settings ALTER COLUMN id SET DEFAULT nextval('plex.metadata_item_settings_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3061: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_item_views ALTER COLUMN id SET DEFAULT nextval('plex.metadata_item_views_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3068: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_items ALTER COLUMN id SET DEFAULT nextval('plex.metadata_items_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3075: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_relations ALTER COLUMN id SET DEFAULT nextval('plex.metadata_relations_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3082: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.play_queue_generators ALTER COLUMN id SET DEFAULT nextval('plex.play_queue_generators_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3089: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.play_queue_items ALTER COLUMN id SET DEFAULT nextval('plex.play_queue_items_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3096: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.play_queues ALTER COLUMN id SET DEFAULT nextval('plex.play_queues_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3103: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.plugin_prefixes ALTER COLUMN id SET DEFAULT nextval('plex.plugin_prefixes_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3110: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.plugins ALTER COLUMN id SET DEFAULT nextval('plex.plugins_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3117: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.preferences ALTER COLUMN id SET DEFAULT nextval('plex.preferences_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3124: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.remote_id_translation ALTER COLUMN id SET DEFAULT nextval('plex.remote_id_translation_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3131: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.section_locations ALTER COLUMN id SET DEFAULT nextval('plex.section_locations_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3138: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.statistics_bandwidth ALTER COLUMN id SET DEFAULT nextval('plex.statistics_bandwidth_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3145: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.statistics_media ALTER COLUMN id SET DEFAULT nextval('plex.statistics_media_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3152: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.statistics_resources ALTER COLUMN id SET DEFAULT nextval('plex.statistics_resources_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3159: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.taggings ALTER COLUMN id SET DEFAULT nextval('plex.taggings_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3166: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.tags ALTER COLUMN id SET DEFAULT nextval('plex.tags_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3173: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.versioned_metadata_items ALTER COLUMN id SET DEFAULT nextval('plex.versioned_metadata_items_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3180: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.view_settings ALTER COLUMN id SET DEFAULT nextval('plex.view_settings_id_seq'::regclass)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3187: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.accounts
    ADD CONSTRAINT accounts_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3194: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.activities
    ADD CONSTRAINT activities_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3202: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.blobs
    ADD CONSTRAINT blobs_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3210: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.custom_channels
    ADD CONSTRAINT custom_channels_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3218: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.devices
    ADD CONSTRAINT devices_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3226: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.directories
    ADD CONSTRAINT directories_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3234: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.download_queue_items
    ADD CONSTRAINT download_queue_items_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3242: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.download_queues
    ADD CONSTRAINT download_queues_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3250: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.external_metadata_sources
    ADD CONSTRAINT external_metadata_sources_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3258: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.hub_templates
    ADD CONSTRAINT hub_templates_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3266: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.library_section_permissions
    ADD CONSTRAINT library_section_permissions_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3274: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.library_sections
    ADD CONSTRAINT library_sections_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3282: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.locatables
    ADD CONSTRAINT locatables_location_id_locatable_id_locatable_type_key UNIQUE (location_id, locatable_id, locatable_type)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3290: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.locatables
    ADD CONSTRAINT locatables_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3298: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.location_places
    ADD CONSTRAINT location_places_location_id_guid_key UNIQUE (location_id, guid)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3306: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.location_places
    ADD CONSTRAINT location_places_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3314: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.locations
    ADD CONSTRAINT locations_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3322: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.maintenance_control
    ADD CONSTRAINT maintenance_control_pkey PRIMARY KEY (table_name)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3330: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_grabs
    ADD CONSTRAINT media_grabs_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3338: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_item_settings
    ADD CONSTRAINT media_item_settings_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3346: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_items
    ADD CONSTRAINT media_items_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3354: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_part_settings
    ADD CONSTRAINT media_part_settings_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3362: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_parts
    ADD CONSTRAINT media_parts_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3370: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_provider_resources
    ADD CONSTRAINT media_provider_resources_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3378: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_stream_settings
    ADD CONSTRAINT media_stream_settings_media_stream_id_account_id_key UNIQUE (media_stream_id, account_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3386: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_stream_settings
    ADD CONSTRAINT media_stream_settings_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3394: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_streams
    ADD CONSTRAINT media_streams_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3402: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.media_subscriptions
    ADD CONSTRAINT media_subscriptions_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3410: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_agent_provider_group_items
    ADD CONSTRAINT metadata_agent_provider_group_items_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3418: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_agent_provider_groups
    ADD CONSTRAINT metadata_agent_provider_groups_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3426: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_agent_providers
    ADD CONSTRAINT metadata_agent_providers_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3434: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_item_accounts
    ADD CONSTRAINT metadata_item_accounts_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3442: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_item_clusterings
    ADD CONSTRAINT metadata_item_clusterings_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3450: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_item_clusters
    ADD CONSTRAINT metadata_item_clusters_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3458: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_item_setting_markers
    ADD CONSTRAINT metadata_item_setting_markers_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3466: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_item_settings
    ADD CONSTRAINT metadata_item_settings_account_guid_unique UNIQUE (account_id, guid)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3474: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_item_settings
    ADD CONSTRAINT metadata_item_settings_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3482: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_item_views
    ADD CONSTRAINT metadata_item_views_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3490: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_items
    ADD CONSTRAINT metadata_items_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3498: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.metadata_relations
    ADD CONSTRAINT metadata_relations_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3506: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.play_queue_generators
    ADD CONSTRAINT play_queue_generators_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3514: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.play_queue_items
    ADD CONSTRAINT play_queue_items_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3522: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.play_queues
    ADD CONSTRAINT play_queues_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3530: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.plugin_prefixes
    ADD CONSTRAINT plugin_prefixes_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3538: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.plugins
    ADD CONSTRAINT plugins_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3546: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.preferences
    ADD CONSTRAINT preferences_name_key UNIQUE (name)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3554: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.preferences
    ADD CONSTRAINT preferences_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3562: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.remote_id_translation
    ADD CONSTRAINT remote_id_translation_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3570: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.schema_migrations
    ADD CONSTRAINT schema_migrations_pkey PRIMARY KEY (version)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3578: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.section_locations
    ADD CONSTRAINT section_locations_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3586: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.sqlite_column_types
    ADD CONSTRAINT sqlite_column_types_pkey PRIMARY KEY (table_name, column_name)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3594: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.statistics_bandwidth
    ADD CONSTRAINT statistics_bandwidth_account_id_device_id_timespan_at_lan_key UNIQUE (account_id, device_id, timespan, at, lan)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3602: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.statistics_bandwidth
    ADD CONSTRAINT statistics_bandwidth_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3610: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.statistics_media
    ADD CONSTRAINT statistics_media_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3618: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.statistics_resources
    ADD CONSTRAINT statistics_resources_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3626: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.taggings
    ADD CONSTRAINT taggings_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3634: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.tags
    ADD CONSTRAINT tags_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3642: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.versioned_metadata_items
    ADD CONSTRAINT versioned_metadata_items_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3650: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$ALTER TABLE ONLY plex.view_settings
    ADD CONSTRAINT view_settings_pkey PRIMARY KEY (id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3658: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_activities_parent_id ON plex.activities USING btree (parent_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3666: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_activities_started_at ON plex.activities USING btree (started_at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3673: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_activities_type ON plex.activities USING btree (type)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3680: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_blobs_linked ON plex.blobs USING btree (linked_type, linked_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3687: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE UNIQUE INDEX idx_blobs_linked_type_id_blob_type ON plex.blobs USING btree (linked_type, linked_id, blob_type)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3694: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_devices_identifier ON plex.devices USING btree (identifier)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3701: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_directories_library_section ON plex.directories USING btree (library_section_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3708: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_directories_library_section_id ON plex.directories USING btree (library_section_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3715: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_directories_parent_directory_id ON plex.directories USING btree (parent_directory_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3722: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_directories_parent_id ON plex.directories USING btree (parent_directory_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3729: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_directories_path ON plex.directories USING btree (path)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3736: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_emi_source_id ON plex.external_metadata_items USING btree (external_metadata_source_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3743: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_library_sections_uuid ON plex.library_sections USING btree (uuid)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3750: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_locations_lat ON plex.locations USING btree (lat_min, lat_max)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3757: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_locations_lon ON plex.locations USING btree (lon_min, lon_max)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3764: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_item_settings_account_id ON plex.media_item_settings USING btree (account_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3771: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_item_settings_composite ON plex.media_item_settings USING btree (media_item_id, account_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3778: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_item_settings_media_item_id ON plex.media_item_settings USING btree (media_item_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3785: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_items_deleted_at ON plex.media_items USING btree (deleted_at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3792: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_items_library_section ON plex.media_items USING btree (library_section_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3799: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_items_library_section_id ON plex.media_items USING btree (library_section_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3806: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_items_metadata_item_id ON plex.media_items USING btree (metadata_item_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3813: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_items_section_id ON plex.media_items USING btree (library_section_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3820: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_part_settings_account_id ON plex.media_part_settings USING btree (account_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3827: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_part_settings_composite ON plex.media_part_settings USING btree (media_part_id, account_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3834: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_part_settings_media_part_id ON plex.media_part_settings USING btree (media_part_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3841: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_parts_deleted_at ON plex.media_parts USING btree (deleted_at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3848: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_parts_directory_id ON plex.media_parts USING btree (directory_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3855: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_parts_file ON plex.media_parts USING btree (file)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3862: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_parts_hash ON plex.media_parts USING btree (hash)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3869: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_parts_media_item_id ON plex.media_parts USING btree (media_item_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3876: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_streams_media_item_id ON plex.media_streams USING btree (media_item_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3883: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_streams_media_part_id ON plex.media_streams USING btree (media_part_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3890: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_media_streams_stream_type ON plex.media_streams USING btree (stream_type_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3897: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_item_settings_account_guid ON plex.metadata_item_settings USING btree (account_id, guid)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3904: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_item_settings_account_id ON plex.metadata_item_settings USING btree (account_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3911: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_item_settings_guid ON plex.metadata_item_settings USING btree (guid)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3918: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_item_settings_last_viewed ON plex.metadata_item_settings USING btree (last_viewed_at DESC NULLS LAST) WHERE (last_viewed_at IS NOT NULL)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3925: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_item_views_account_id ON plex.metadata_item_views USING btree (account_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3932: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_item_views_guid ON plex.metadata_item_views USING btree (guid)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3939: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_absolute_index ON plex.metadata_items USING btree (absolute_index)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3946: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_added_at ON plex.metadata_items USING btree (added_at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3953: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_changed_at ON plex.metadata_items USING btree (changed_at DESC)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3960: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_guid ON plex.metadata_items USING btree (guid)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3967: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_hash ON plex.metadata_items USING btree (hash)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3974: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_id_section ON plex.metadata_items USING btree (id, library_section_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3981: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_index ON plex.metadata_items USING btree (index)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3988: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_library_section ON plex.metadata_items USING btree (library_section_id, metadata_type)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 3995: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_library_section_id ON plex.metadata_items USING btree (library_section_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4002: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_metadata_type ON plex.metadata_items USING btree (metadata_type)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4009: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_originally_available_at ON plex.metadata_items USING btree (originally_available_at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4016: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_parent_id ON plex.metadata_items USING btree (parent_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4023: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_parent_type ON plex.metadata_items USING btree (parent_id, metadata_type)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4030: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_section_type ON plex.metadata_items USING btree (library_section_id, metadata_type)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4037: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_section_type_added ON plex.metadata_items USING btree (library_section_id, metadata_type, added_at DESC)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4044: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_section_type_sort ON plex.metadata_items USING btree (library_section_id, metadata_type, title_sort)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4051: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_title ON plex.metadata_items USING btree (title)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4058: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_title_lower ON plex.metadata_items USING btree (lower((title)::text))$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4065: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_title_sort ON plex.metadata_items USING btree (title_sort)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4072: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_title_trgm ON plex.metadata_items USING gin (title plex.gin_trgm_ops)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4079: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_type ON plex.metadata_items USING btree (metadata_type)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4086: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_relations_metadata_item_id ON plex.metadata_relations USING btree (metadata_item_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4093: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_relations_related ON plex.metadata_relations USING btree (related_metadata_item_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4100: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_relations_related_id ON plex.metadata_relations USING btree (related_metadata_item_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4107: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_mia_account_id ON plex.metadata_item_accounts USING btree (account_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4114: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_mia_metadata_item_id ON plex.metadata_item_accounts USING btree (metadata_item_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4121: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_mis_markers_setting_id ON plex.metadata_item_setting_markers USING btree (metadata_item_setting_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4128: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_play_queue_items_queue_id ON plex.play_queue_items USING btree (play_queue_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4135: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_plugins_identifier ON plex.plugins USING btree (identifier)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4142: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE UNIQUE INDEX idx_preferences_name ON plex.preferences USING btree (name)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4149: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_section_locations_library_section_id ON plex.section_locations USING btree (library_section_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4156: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_statistics_media_at ON plex.statistics_media USING btree (at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4163: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_statistics_media_lookup ON plex.statistics_media USING btree (account_id, device_id, timespan, at, metadata_type)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4170: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_statistics_media_timespan ON plex.statistics_media USING btree (timespan)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4177: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_statistics_resources_at ON plex.statistics_resources USING btree (at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4184: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_taggings_item_tag ON plex.taggings USING btree (metadata_item_id, tag_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4191: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_taggings_metadata_item_id ON plex.taggings USING btree (metadata_item_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4198: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_taggings_tag_id ON plex.taggings USING btree (tag_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4205: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_taggings_tag_metadata ON plex.taggings USING btree (tag_id, metadata_item_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4212: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_tags_key ON plex.tags USING btree (key)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4219: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_tags_metadata_item_id ON plex.tags USING btree (metadata_item_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4226: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_tags_tag ON plex.tags USING btree (tag)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4233: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_tags_tag_type ON plex.tags USING btree (tag_type)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4240: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TRIGGER metadata_items_set_available_at BEFORE INSERT ON plex.metadata_items FOR EACH ROW EXECUTE FUNCTION plex.set_available_at()$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4247: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TRIGGER trg_clean_statistics_resources AFTER INSERT ON plex.statistics_resources FOR EACH STATEMENT EXECUTE FUNCTION plex.maybe_cleanup_statistics()$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4254: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_title_fts
    ON plex.metadata_items USING gin (to_tsvector('simple', plex.fold(title)))$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4265: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_title_sort_fts
    ON plex.metadata_items USING gin (to_tsvector('simple', plex.fold(title_sort)))$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4267: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_metadata_items_original_title_fts
    ON plex.metadata_items USING gin (to_tsvector('simple', plex.fold(original_title)))$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4269: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX idx_tags_tag_fts
    ON plex.tags USING gin (to_tsvector('simple', plex.fold(tag)))$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4271: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX index_media_items_on_channel_id_and_begins_at ON plex.media_items (channel_id, begins_at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4284: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX index_media_items_on_begins_at ON plex.media_items (begins_at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4285: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX index_media_items_on_ends_at ON plex.media_items (ends_at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4286: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX index_media_items_on_channel_id ON plex.media_items (channel_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4287: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX index_media_items_on_media_analysis_version ON plex.media_items (media_analysis_version)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4288: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX index_metadata_items_on_deleted_at ON plex.metadata_items (deleted_at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4289: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX index_metadata_items_on_created_at ON plex.metadata_items (created_at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4290: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX index_metadata_items_on_resources_changed_at ON plex.metadata_items (resources_changed_at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4291: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX index_metadata_item_views_on_viewed_at ON plex.metadata_item_views (viewed_at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4292: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX index_metadata_item_views_on_library_section_id ON plex.metadata_item_views (library_section_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4293: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX index_tags_on_tag_type_and_tag ON plex.tags (tag_type, tag)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4294: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE INDEX index_directories_on_deleted_at ON plex.directories (deleted_at)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4295: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$DO $$
DECLARE
    ns text;
BEGIN
    SELECT n.nspname INTO ns FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
     WHERE e.extname = 'pg_trgm';
    EXECUTE format('CREATE INDEX IF NOT EXISTS idx_media_items_extra_data_trgm ON plex.media_items USING gin (extra_data %I.gin_trgm_ops)', ns);
END $$$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4304: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE UNIQUE INDEX index_play_queues_on_client_identifier_account_id_metadata_type ON plex.play_queues (client_identifier, account_id, metadata_type)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4322: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE UNIQUE INDEX media_grabs_on_uuid ON plex.media_grabs (uuid)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4323: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE UNIQUE INDEX media_provider_resources_on_uuid ON plex.media_provider_resources (uuid)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4324: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE UNIQUE INDEX index_external_metadata_sources_on_uri ON plex.external_metadata_sources (uri)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4325: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE UNIQUE INDEX index_blobs_on_linked_type_linked_guid_and_blob_type ON plex.blobs (linked_type, linked_guid, blob_type)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4338: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE UNIQUE INDEX index_metadata_agent_providers_on_identifier ON plex.metadata_agent_providers (identifier)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4339: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE UNIQUE INDEX index_metadata_agent_provider_group_items_on_group_and_provider ON plex.metadata_agent_provider_group_items (metadata_agent_provider_group_id, metadata_agent_provider_id)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4340: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TRIGGER spellfix_vocab_metadata_items_insert
    AFTER INSERT ON plex.metadata_items
    FOR EACH ROW WHEN (NEW.title IS NOT NULL)
    EXECUTE FUNCTION plex.spellfix_vocab_add()$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4347: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TRIGGER spellfix_vocab_metadata_items_update
    AFTER UPDATE OF title ON plex.metadata_items
    FOR EACH ROW WHEN (NEW.title IS DISTINCT FROM OLD.title)
    EXECUTE FUNCTION plex.spellfix_vocab_add()$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4351: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TRIGGER spellfix_vocab_tags_insert
    AFTER INSERT ON plex.tags
    FOR EACH ROW WHEN (NEW.tag IS NOT NULL)
    EXECUTE FUNCTION plex.spellfix_vocab_add()$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4355: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$CREATE TRIGGER spellfix_vocab_tags_update
    AFTER UPDATE OF tag ON plex.tags
    FOR EACH ROW WHEN (NEW.tag IS DISTINCT FROM OLD.tag)
    EXECUTE FUNCTION plex.spellfix_vocab_add()$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4359: %', SQLERRM; END $clusterplex_do$;
DO $clusterplex_do$ BEGIN EXECUTE $clusterplex_sql$INSERT INTO plex.schema_migrations (version, rollback_sql, optimize_on_rollback, min_version) VALUES
  ('pg_adapter_1.0.0', NULL, NULL, NULL),
  ('20090909023322', NULL, NULL, NULL),
  ('20090909023336', NULL, NULL, NULL),
  ('20090909023346', NULL, NULL, NULL),
  ('20090909023403', NULL, NULL, NULL),
  ('20090911050510', NULL, NULL, NULL),
  ('20090911050516', NULL, NULL, NULL),
  ('20090919073339', NULL, NULL, NULL),
  ('20090919204504', NULL, NULL, NULL),
  ('20091001173531', NULL, NULL, NULL),
  ('20091001174113', NULL, NULL, NULL),
  ('20091023094310', NULL, NULL, NULL),
  ('20091023095546', NULL, NULL, NULL),
  ('20100103201027', NULL, NULL, NULL),
  ('20100103201139', NULL, NULL, NULL),
  ('20100316084646', NULL, NULL, NULL),
  ('20100316084659', NULL, NULL, NULL),
  ('20100326085538', NULL, NULL, NULL),
  ('20100528200318', NULL, NULL, NULL),
  ('20100624074248', NULL, NULL, NULL),
  ('20101001034731', NULL, NULL, NULL),
  ('20101106014611', NULL, NULL, NULL),
  ('20101108123901', NULL, NULL, NULL),
  ('20101213214640', NULL, NULL, NULL),
  ('20110123005345', NULL, NULL, NULL),
  ('20110208224235', NULL, NULL, NULL),
  ('20110210210219', NULL, NULL, NULL),
  ('20110213224325', NULL, NULL, NULL),
  ('20110228205754', NULL, NULL, NULL),
  ('20110303103325', NULL, NULL, NULL),
  ('20110318010108', NULL, NULL, NULL),
  ('20110318042447', NULL, NULL, NULL),
  ('20110321192336', NULL, NULL, NULL),
  ('20110403060904', NULL, NULL, NULL),
  ('20110409010721', NULL, NULL, NULL),
  ('20110419033239', NULL, NULL, NULL),
  ('20110609004841', NULL, NULL, NULL),
  ('20110609004928', NULL, NULL, NULL),
  ('20110609004946', NULL, NULL, NULL),
  ('20110627212748', NULL, NULL, NULL),
  ('20110824001751', NULL, NULL, NULL),
  ('20111210074434', NULL, NULL, NULL),
  ('20120128005603', NULL, NULL, NULL),
  ('20120328011928', NULL, NULL, NULL),
  ('20120430195613', NULL, NULL, NULL),
  ('20120601092900', NULL, NULL, NULL),
  ('20120621065053', NULL, NULL, NULL),
  ('20120621223321', NULL, NULL, NULL),
  ('20120807024646', NULL, NULL, NULL),
  ('20120924061056', NULL, NULL, NULL),
  ('20120926052159', NULL, NULL, NULL),
  ('20121011035113', NULL, NULL, NULL),
  ('20130419192604', NULL, NULL, NULL),
  ('20130725054748', NULL, NULL, NULL),
  ('20130809052006', NULL, NULL, NULL),
  ('20130828040137', NULL, NULL, NULL),
  ('20131026213608', NULL, NULL, NULL),
  ('20131110155400', NULL, NULL, NULL),
  ('20131120000000', NULL, NULL, NULL),
  ('20140115061336', NULL, NULL, NULL),
  ('20140203073610', NULL, NULL, NULL),
  ('20140227213926', NULL, NULL, NULL),
  ('20140406023548', NULL, NULL, NULL),
  ('20140708200053', NULL, NULL, NULL),
  ('20140720200657', NULL, NULL, NULL),
  ('20140810002525', NULL, NULL, NULL),
  ('20140811001121', NULL, NULL, NULL),
  ('20140811002027', NULL, NULL, NULL),
  ('20140829040944', NULL, NULL, NULL),
  ('20140617214540', NULL, NULL, NULL),
  ('20150116180125', NULL, NULL, NULL),
  ('20150414163622', NULL, NULL, NULL),
  ('20150505122642', NULL, NULL, NULL),
  ('20150523204431', NULL, NULL, NULL),
  ('20150608182542', NULL, NULL, NULL),
  ('20150610165102', NULL, NULL, NULL),
  ('20150818011012', NULL, NULL, NULL),
  ('20150218161152', NULL, NULL, NULL),
  ('20151208182042', NULL, NULL, NULL),
  ('20151221000000', NULL, NULL, NULL),
  ('20160115145047', NULL, NULL, NULL),
  ('20160312202000', NULL, NULL, NULL),
  ('20151111185126', NULL, NULL, NULL),
  ('20150819235734', NULL, NULL, NULL),
  ('20160101152400', NULL, NULL, NULL),
  ('20160212000000', NULL, NULL, NULL),
  ('20160616000000', 'select 1', '0', NULL),
  ('20160610202642', 'select 1', '0', NULL),
  ('20161104000000', NULL, NULL, NULL),
  ('20161109175500', NULL, NULL, NULL),
  ('20161103000000', NULL, NULL, NULL),
  ('20151205173000', NULL, NULL, NULL),
  ('20160412152400', NULL, NULL, NULL),
  ('20160728152400', NULL, NULL, NULL),
  ('20160826152400', NULL, NULL, NULL),
  ('20160806152400', NULL, NULL, NULL),
  ('20170105152400', NULL, NULL, NULL),
  ('20170110000000', NULL, NULL, NULL),
  ('20170216152400', NULL, NULL, NULL),
  ('20161214000000', NULL, NULL, NULL),
  ('20170404000000', 'select 1', '1', NULL),
  ('20170618000000', NULL, NULL, NULL),
  ('20170705000000', NULL, NULL, NULL),
  ('20170617032400', NULL, NULL, NULL),
  ('20170629000000', NULL, NULL, NULL),
  ('20170630000000', NULL, NULL, NULL),
  ('20170707000000', NULL, NULL, NULL),
  ('20171018032400', NULL, NULL, NULL),
  ('20180220032400', NULL, NULL, NULL),
  ('20180324032400', 'update metadata_items set absolute_index=`index`,`index`=1 where metadata_type=18;update metadata_items set absolute_index=null where absolute_index is not null and metadata_type in (1,2)', '0', NULL),
  ('20180501000000', 'DROP index ''index_title_sort_naturalsort''', '1', NULL),
  ('20180531000000', 'select 1', '1', NULL),
  ('20180626000000', 'select 1', '0', NULL),
  ('20180703000000', NULL, NULL, NULL),
  ('20180924000000', NULL, NULL, NULL),
  ('20180928000000', NULL, NULL, NULL),
  ('20181029131300', 'select 1', '0', NULL),
  ('20181119190600', NULL, NULL, NULL),
  ('20181210190600', NULL, NULL, NULL),
  ('20161017000000', NULL, NULL, NULL),
  ('20170213173900', NULL, NULL, NULL),
  ('20170403201322', NULL, NULL, NULL),
  ('20170615000000', 'select 1', '1', NULL),
  ('20190130000000', 'select 1', '0', NULL),
  ('20190201190600', NULL, NULL, NULL),
  ('20190205190600', NULL, NULL, NULL),
  ('20190215190600', NULL, NULL, NULL),
  ('20190218032400', NULL, NULL, NULL),
  ('20190316132700', NULL, NULL, NULL),
  ('20190403100000', 'update media_provider_resources set uri=''https://podcasts.provider.plex.tv'' where uri=''provider://tv.plex.provider.podcasts'';update media_provider_resources set uri=''https://podcasts-staging.provider.plex.tv'' where uri=''provider://tv.plex.provider.podcasts-staging'';', '0', NULL),
  ('20190501100000', 'select 1', '0', NULL),
  ('20190528190600', 'select 1', '0', NULL),
  ('20190520131301', 'delete from media_provider_resources where identifier = ''tv.plex.providers.epg.cloud'';', '0', NULL),
  ('20190520131302', 'update media_provider_resources set parent_id = null where parent_id in (select parent_id from media_provider_resources where identifier = ''tv.plex.providers.epg.cloud'');', '0', NULL),
  ('20190520131303', 'delete from media_provider_resources where id in (select parent_id from media_provider_resources where identifier = ''tv.plex.providers.epg.cloud'');', '0', NULL),
  ('20190603140000', 'select 1', '0', NULL),
  ('20190612032400', NULL, NULL, NULL),
  ('20190614032400', NULL, NULL, NULL),
  ('20190708132500', NULL, NULL, NULL),
  ('20190430032400', NULL, NULL, NULL),
  ('20190111032400', 'select 1', '0', NULL),
  ('20190815130000', NULL, NULL, NULL),
  ('20190912140000', 'select 1', '0', NULL),
  ('20180330131300', NULL, NULL, NULL),
  ('20190801130200', 'select 1', '0', NULL),
  ('20190604032400', 'select 1', '1', NULL),
  ('20190919032400', 'UPDATE library_sections set agent=''com.plexapp.agents.plexmusic'', scanner=''Plex Premium Music Scanner'' where agent=''tv.plex.agents.music''', '0', NULL),
  ('20190920032400', NULL, NULL, NULL),
  ('20190616032400', 'select 1', '1', NULL),
  ('20191003131300', 'select 1', '0', NULL),
  ('20191213143300', 'select 1', '1', NULL),
  ('20200110143300', NULL, NULL, NULL),
  ('20200114193300', NULL, NULL, NULL),
  ('20200124193500', NULL, NULL, NULL),
  ('20200131193503', 'UPDATE metadata_items SET extra_data = replace(extra_data, ''pv%3AreadOnly='', ''at%3AreadOnly='') WHERE extra_data LIKE ''%pv^%3AreadOnly=%'' escape ''^''', '0', NULL),
  ('20191125131300', 'select 1', '0', NULL),
  ('20200224131300', 'select 1', '0', NULL),
  ('20200327131300', 'select 1', '0', NULL),
  ('20200401131300', 'UPDATE library_sections SET user_fields = replace(replace(user_fields, ''pr%3Ahidden=0'', ''pr%includeInGlobal=1''), ''pr%3Ahidden=1'', ''pr%3AincludeInGlobal=0'') WHERE user_fields LIKE ''%pr^%3Ahidden=%'' escape ''^''', '0', NULL),
  ('20200506172900', 'select 1', '0', NULL),
  ('20200515172900', 'select 1', '0', NULL),
  ('20200610150000', 'select 1', '0', NULL),
  ('20200615032400', NULL, NULL, NULL),
  ('20200701090000', 'select 1', '0', NULL),
  ('20200728130000', 'select 1', '0', NULL),
  ('20200731130000', 'select 1', '0', NULL),
  ('20200812130000', 'select 1', '0', NULL),
  ('20200921130000', NULL, NULL, NULL),
  ('20201103130000', 'select 1', '0', NULL),
  ('20201119130000', 'select 1', '0', NULL),
  ('20210304150000', NULL, NULL, NULL),
  ('500000000000', 'CREATE INDEX ''index_title_sort_naturalsort'' ON ''metadata_items'' (''title_sort'' COLLATE naturalsort)', '1', NULL),
  ('500000000000.011', 'DROP index if exists ''index_title_sort_naturalsort''', '0', NULL),
  ('500000000000.021', 'DROP index if exists ''index_title_sort_icu''', '0', NULL),
  ('500000000001', 'CREATE TRIGGER fts4_tag_titles_after_insert AFTER INSERT ON tags BEGIN INSERT INTO fts4_tag_titles(docid, tag) VALUES(new.rowid, new.tag); END', '0', NULL),
  ('500000000001.011', 'CREATE TRIGGER fts4_tag_titles_after_update AFTER UPDATE ON tags BEGIN INSERT INTO fts4_tag_titles(docid, tag) VALUES(new.rowid, new.tag); END', '0', NULL),
  ('500000000001.021', 'CREATE TRIGGER fts4_tag_titles_before_delete BEFORE DELETE ON tags BEGIN DELETE FROM fts4_tag_titles WHERE docid=old.rowid; END', '0', NULL),
  ('500000000001.031', 'CREATE TRIGGER fts4_tag_titles_before_update BEFORE UPDATE ON tags BEGIN DELETE FROM fts4_tag_titles WHERE docid=old.rowid; END', '0', NULL),
  ('500000000001.041', 'CREATE TRIGGER fts4_metadata_titles_after_insert AFTER INSERT ON metadata_items BEGIN INSERT INTO fts4_metadata_titles(docid, title, title_sort, original_title) VALUES(new.rowid, new.title, new.title_sort, new.original_title); END', '0', NULL),
  ('500000000001.051', 'CREATE TRIGGER fts4_metadata_titles_after_update AFTER UPDATE ON metadata_items BEGIN INSERT INTO fts4_metadata_titles(docid, title, title_sort, original_title) VALUES(new.rowid, new.title, new.title_sort, new.original_title); END', '0', NULL),
  ('500000000001.061', 'CREATE TRIGGER fts4_metadata_titles_before_delete BEFORE DELETE ON metadata_items BEGIN DELETE FROM fts4_metadata_titles WHERE docid=old.rowid; END', '0', NULL),
  ('500000000001.071', 'CREATE TRIGGER fts4_metadata_titles_before_update BEFORE UPDATE ON metadata_items BEGIN DELETE FROM fts4_metadata_titles WHERE docid=old.rowid; END', '0', NULL),
  ('500000000001.081', 'drop trigger if exists fts4_tag_titles_after_insert', '0', NULL),
  ('500000000001.091', 'drop trigger if exists fts4_tag_titles_after_update', '0', NULL),
  ('500000000001.101', 'drop trigger if exists fts4_tag_titles_before_delete', '0', NULL),
  ('500000000001.111', 'drop trigger if exists fts4_tag_titles_before_update', '0', NULL),
  ('500000000001.121', 'drop trigger if exists fts4_metadata_titles_after_insert', '0', NULL),
  ('500000000001.131', 'drop trigger if exists fts4_metadata_titles_after_update', '0', NULL),
  ('500000000001.141', 'drop trigger if exists fts4_metadata_titles_before_delete', '0', NULL),
  ('500000000001.151', 'drop trigger if exists fts4_metadata_titles_before_update', '0', NULL),
  ('500000000001.161', 'drop trigger if exists fts4_tag_titles_after_insert_icu', '0', NULL),
  ('500000000001.171', 'drop trigger if exists fts4_tag_titles_after_update_icu', '0', NULL),
  ('500000000001.181', 'drop trigger if exists fts4_tag_titles_before_delete_icu', '0', NULL),
  ('500000000001.191', 'drop trigger if exists fts4_tag_titles_before_update_icu', '0', NULL),
  ('500000000001.201', 'drop trigger if exists fts4_metadata_titles_after_insert_icu', '0', NULL),
  ('500000000001.211', 'drop trigger if exists fts4_metadata_titles_after_update_icu', '0', NULL),
  ('500000000001.221', 'drop trigger if exists fts4_metadata_titles_before_delete_icu', '0', NULL),
  ('500000000001.231', 'drop trigger if exists fts4_metadata_titles_before_update_icu', '0', NULL),
  ('20210628131300', 'select 1', '0', NULL),
  ('202107070000', 'select 1', '1', NULL),
  ('202107221100', 'update metadata_items set refreshed_at=NULL where id in (select DISTINCT metadata_items.id from metadata_items join media_items on media_items.metadata_item_id = metadata_items.id where media_items.id in ( select DISTINCT media_item_id from media_streams where language<>'''' and length(language)<>3 and url<>'''' and url<>''blob://''))', '0', NULL),
  ('202107221100.011', 'update media_items set media_analysis_version=0 where media_analysis_version>0 and id in (select distinct media_item_id from media_streams where language<>'''' and length(language)<>3)', '0', NULL),
  ('20210726150000', NULL, NULL, NULL),
  ('20210830032400', 'select 1', '0', NULL),
  ('202109061500', 'select 1', '1', NULL),
  ('20210922132300', NULL, NULL, NULL),
  ('20211027132200', NULL, NULL, NULL),
  ('20211116115800', 'select 1', '1', NULL),
  ('20211208163900', 'select 1', '0', NULL),
  ('202203040100', 'update metadata_items set originally_available_at = iif(typeof(originally_available_at) in (''integer'', ''real''), datetime(originally_available_at, ''unixepoch''), originally_available_at), available_at = iif(typeof(available_at) in (''integer'', ''real''), datetime(available_at, ''unixepoch'', ''localtime''), available_at), expires_at = iif(typeof(expires_at) in (''integer'', ''real''), datetime(expires_at, ''unixepoch'', ''localtime''), expires_at), refreshed_at = iif(typeof(refreshed_at) in (''integer'', ''real''), datetime(refreshed_at, ''unixepoch'', ''localtime''), refreshed_at), added_at = iif(typeof(added_at) in (''integer'', ''real''), datetime(added_at, ''unixepoch'', ''localtime''), added_at), created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at), deleted_at = iif(typeof(deleted_at) in (''integer'', ''real''), datetime(deleted_at, ''unixepoch'', ''localtime''), deleted_at)', '1', NULL),
  ('202203040100.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202203040100.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''metadata_items'' AND type = ''table''', '0', NULL),
  ('202203040100.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202209271322.011', 'CREATE INDEX ''index_synchronization_files_on_sync_item_id'' ON ''synchronization_files'' (''sync_item_id'' )', '0', NULL),
  ('202209271322.021', 'CREATE INDEX ''index_synchronization_files_on_sync_list_id'' ON ''synchronization_files'' (''sync_list_id'' )', '0', NULL),
  ('202203220200', 'update media_items set begins_at = iif(typeof(begins_at) in (''integer'', ''real''), datetime(begins_at, ''unixepoch''), begins_at), ends_at = iif(typeof(ends_at) in (''integer'', ''real''), datetime(ends_at, ''unixepoch''), ends_at), created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at), deleted_at = iif(typeof(deleted_at) in (''integer'', ''real''), datetime(deleted_at, ''unixepoch'', ''localtime''), deleted_at)', '1', NULL),
  ('202203220200.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202203220200.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''media_items'' AND type = ''table''', '0', NULL),
  ('202203220200.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202204252200', 'update media_parts set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at), deleted_at = iif(typeof(deleted_at) in (''integer'', ''real''), datetime(deleted_at, ''unixepoch'', ''localtime''), deleted_at)', '1', NULL),
  ('202204252200.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202204252200.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''media_parts'' AND type = ''table''', '0', NULL),
  ('202204252200.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202204252300', 'update media_streams set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202204252300.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202204252300.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''media_streams'' AND type = ''table''', '0', NULL),
  ('202204252300.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202204252330', 'update metadata_item_settings set last_viewed_at = iif(typeof(last_viewed_at) in (''integer'', ''real''), datetime(last_viewed_at, ''unixepoch'', ''localtime''), last_viewed_at), last_skipped_at = iif(typeof(last_skipped_at) in (''integer'', ''real''), datetime(last_skipped_at, ''unixepoch'', ''localtime''), last_skipped_at), last_rated_at = iif(typeof(last_rated_at) in (''integer'', ''real''), datetime(last_rated_at, ''unixepoch'', ''localtime''), last_rated_at), created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202204252330.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202204252330.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''metadata_item_settings'' AND type = ''table''', '0', NULL),
  ('202204252330.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202205090900', 'update media_item_settings set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202205090900.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202205090900.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''media_item_settings'' AND type = ''table''', '0', NULL),
  ('202205090900.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202205090930', 'update media_part_settings set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202205090930.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202205090930.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''media_part_settings'' AND type = ''table''', '0', NULL),
  ('202205090930.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202205090940', 'update media_stream_settings set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202205090940.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202205090940.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''media_stream_settings'' AND type = ''table''', '0', NULL),
  ('202205090940.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202205091600', 'update metadata_item_views set originally_available_at = iif(typeof(originally_available_at) in (''integer'', ''real''), datetime(originally_available_at, ''unixepoch'', ''localtime''), originally_available_at), viewed_at = iif(typeof(viewed_at) in (''integer'', ''real''), datetime(viewed_at, ''unixepoch'', ''localtime''), viewed_at)', '1', NULL),
  ('202205091600.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202205091600.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''metadata_item_views'' AND type = ''table''', '0', NULL),
  ('202205091600.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202205091700', 'update view_settings set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202205091700.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202205091700.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''view_settings'' AND type = ''table''', '0', NULL),
  ('202205091700.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202205181200', NULL, NULL, NULL),
  ('202206291100', NULL, NULL, NULL),
  ('20220818122500', 'delete from metadata_relations where relation_type = 100', '0', NULL),
  ('202209091100', 'CREATE INDEX ''index_cloudsync_files_on_device_identifier_and_original_url'' ON ''cloudsync_files'' (''device_identifier'', ''original_url'')', '0', NULL),
  ('202209091100.011', 'DROP INDEX IF EXISTS ''index_cloudsync_files_on_device_identifier_and_original_url''', '0', NULL),
  ('202209091100.021', 'CREATE TABLE ''cloudsync_files'' (''id'' INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, ''device_identifier'' varchar(255), ''original_url'' varchar(255), ''provider'' varchar(255), ''new_key'' varchar(255), ''query_string'' varchar(255), ''extra_data'' varchar(255))', '0', NULL),
  ('202209091100.031', 'DROP TABLE IF EXISTS cloudsync_files', '0', NULL),
  ('20220911115800', 'select 1', '1', NULL),
  ('202209271322', 'CREATE INDEX ''index_synchronization_files_on_item_uri'' ON ''synchronization_files'' (''item_uri'' )', '0', NULL),
  ('202209271322.031', 'CREATE INDEX ''index_synchronization_files_on_client_identifier'' ON ''synchronization_files'' (''client_identifier'' )', '0', NULL),
  ('202209271322.041', 'CREATE TABLE IF NOT EXISTS ''synchronization_files'' (''id'' INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, ''client_identifier'' varchar(255), ''sync_list_id'' integer(8), ''sync_item_id'' integer(8), ''item_uri'' varchar(255), ''num_parts'' integer, ''state'' integer, ''state_context'' integer, ''extra_data'' varchar(255))', '0', NULL),
  ('202209271322.051', 'DROP TABLE IF EXISTS ''synchronization_files''', '0', NULL),
  ('202209271322.061', 'CREATE UNIQUE INDEX ''index_synced_play_queue_generators_on_sync_list_id_and_play_queue_generator_id'' ON ''synced_play_queue_generators'' (''sync_list_id'', ''play_queue_generator_id'' )', '0', NULL),
  ('202209271322.071', 'CREATE INDEX ''index_synced_play_queue_generators_on_state'' ON ''synced_play_queue_generators'' (''state'' )', '0', NULL),
  ('202209271322.081', 'CREATE INDEX ''index_synced_play_queue_generators_on_changed_at'' ON ''synced_play_queue_generators'' (''changed_at'' )', '0', NULL),
  ('202209271322.091', 'CREATE INDEX ''index_synced_play_queue_generators_on_play_queue_generator_id'' ON ''synced_play_queue_generators'' (''play_queue_generator_id'' )', '0', NULL),
  ('202209271322.101', 'CREATE INDEX ''index_synced_play_queue_generators_on_playlist_id'' ON ''synced_play_queue_generators'' (''playlist_id'' )', '0', NULL),
  ('202209271322.111', 'CREATE INDEX ''index_synced_play_queue_generators_on_sync_item_id'' ON ''synced_play_queue_generators'' (''sync_item_id'' )', '0', NULL),
  ('202209271322.121', 'CREATE INDEX ''index_synced_play_queue_generators_on_sync_list_id'' ON ''synced_play_queue_generators'' (''sync_list_id'' )', '0', NULL),
  ('202209271322.131', 'CREATE TABLE IF NOT EXISTS ''synced_play_queue_generators'' (''id'' INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, ''sync_list_id'' integer(8), ''sync_item_id'' integer(8), ''playlist_id'' integer, ''play_queue_generator_id'' integer, ''changed_at'' integer(8), ''state'' integer, ''state_context'' integer, ''first_packaged_at'' integer(8))', '0', NULL),
  ('202209271322.141', 'DROP TABLE IF EXISTS ''synced_play_queue_generators''', '0', NULL),
  ('202209271322.151', 'CREATE UNIQUE INDEX ''index_synced_metadata_items_on_sync_list_id_and_metadata_item_id'' ON ''synced_metadata_items'' (''sync_list_id'', ''metadata_item_id'' )', '0', NULL),
  ('202209271322.161', 'CREATE INDEX ''index_synced_metadata_items_library_section_id'' ON ''synced_metadata_items'' (''library_section_id'')', '0', NULL),
  ('202209271322.171', 'CREATE INDEX ''index_synced_metadata_items_parent_id'' ON ''synced_metadata_items'' (''parent_id'')', '0', NULL),
  ('202209271322.181', 'CREATE INDEX ''index_synced_metadata_items_on_state'' ON ''synced_metadata_items'' (''state'' )', '0', NULL),
  ('202209271322.191', 'CREATE INDEX ''index_synced_metadata_items_on_first_packaged_at'' ON ''synced_metadata_items'' (''first_packaged_at'' )', '0', NULL),
  ('202209271322.201', 'CREATE INDEX ''index_synced_metadata_items_on_changed_at'' ON ''synced_metadata_items'' (''changed_at'' )', '0', NULL),
  ('202209271322.211', 'CREATE INDEX ''index_synced_metadata_items_on_metadata_item_id'' ON ''synced_metadata_items'' (''metadata_item_id'' )', '0', NULL),
  ('202209271322.221', 'CREATE INDEX ''index_synced_metadata_items_on_sync_item_id'' ON ''synced_metadata_items'' (''sync_item_id'' )', '0', NULL),
  ('202209271322.231', 'CREATE INDEX ''index_synced_metadata_items_on_sync_list_id'' ON ''synced_metadata_items'' (''sync_list_id'' )', '0', NULL),
  ('202209271322.241', 'CREATE TABLE IF NOT EXISTS ''synced_metadata_items'' (''id'' INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, ''sync_list_id'' integer(8), ''sync_item_id'' integer(8), ''metadata_item_id'' integer, ''changed_at'' integer(8), ''first_packaged_at'' integer(8), ''state'' integer, ''state_context'' integer, ''selected_media_id'' integer, ''selected_part_id'' integer, ''media_decision'' integer, ''file_size'' integer(8), ''media_analysis_extra_data'' varchar(255), ''parent_id'' integer, ''library_section_id'' integer)', '0', NULL),
  ('202209271322.251', 'DROP TABLE IF EXISTS ''synced_metadata_items''', '0', NULL),
  ('202209271322.261', 'CREATE UNIQUE INDEX ''index_synced_library_sections_on_sync_list_id_and_library_section_id'' ON ''synced_library_sections'' (''sync_list_id'', ''library_section_id'')', '0', NULL),
  ('202209271322.271', 'CREATE INDEX ''index_synced_library_sections_state'' ON ''synced_library_sections'' (''state'')', '0', NULL),
  ('202209271322.281', 'CREATE INDEX ''index_synced_library_sections_on_reference_count'' ON ''synced_library_sections'' (''reference_count'')', '0', NULL),
  ('202209271322.291', 'CREATE INDEX ''index_synced_library_sections_on_changed_at'' ON ''synced_library_sections'' (''changed_at'')', '0', NULL),
  ('202209271322.301', 'CREATE INDEX ''index_synced_library_sections_on_library_section_id'' ON ''synced_library_sections'' (''library_section_id'')', '0', NULL),
  ('202209271322.311', 'CREATE INDEX ''index_synced_library_sections_on_sync_list_id'' ON ''synced_library_sections'' (''sync_list_id'')', '0', NULL),
  ('202209271322.321', 'CREATE TABLE IF NOT EXISTS ''synced_library_sections'' (''id'' INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, ''sync_list_id'' integer(8), ''library_section_id'' integer, ''changed_at'' integer(8), ''reference_count'' integer, ''first_packaged_at'' integer(8), ''state'' integer)', '0', NULL),
  ('202209271322.331', 'DROP TABLE IF EXISTS ''synced_library_sections''', '0', NULL),
  ('202209271322.341', 'CREATE UNIQUE INDEX ''index_synced_ancestor_items_on_sync_list_id_and_metadata_item_id'' ON ''synced_ancestor_items'' (''sync_list_id'', ''metadata_item_id'')', '0', NULL),
  ('202209271322.351', 'CREATE INDEX ''index_synced_ancestor_items_state'' ON ''synced_ancestor_items'' (''state'')', '0', NULL),
  ('202209271322.361', 'CREATE INDEX ''index_synced_ancestor_items_parent_id'' ON ''synced_ancestor_items'' (''parent_id'')', '0', NULL),
  ('202209271322.371', 'CREATE INDEX ''index_synced_ancestor_items_on_reference_count'' ON ''synced_ancestor_items'' (''reference_count'')', '0', NULL),
  ('202209271322.381', 'CREATE INDEX ''index_synced_ancestor_items_on_changed_at'' ON ''synced_ancestor_items'' (''changed_at'')', '0', NULL),
  ('202209271322.391', 'CREATE INDEX ''index_synced_ancestor_items_on_metadata_item_id'' ON ''synced_ancestor_items'' (''metadata_item_id'')', '0', NULL),
  ('202209271322.401', 'CREATE INDEX ''index_synced_ancestor_items_on_sync_list_id'' ON ''synced_ancestor_items'' (''sync_list_id'')', '0', NULL),
  ('202209271322.411', 'CREATE TABLE IF NOT EXISTS ''synced_ancestor_items'' (''id'' INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, ''sync_list_id'' integer(8), ''metadata_item_id'' integer, ''changed_at'' integer(8), ''reference_count'' integer, ''first_packaged_at'' integer(8), ''parent_id'' integer, ''state'' integer)', '0', NULL),
  ('202209271322.421', 'DROP TABLE IF EXISTS synced_ancestor_items', '0', NULL),
  ('202209271322.431', 'CREATE INDEX ''index_sync_schema_versions_on_changed_at'' ON ''sync_schema_versions'' (''changed_at'')', '0', NULL),
  ('202209271322.441', 'CREATE TABLE IF NOT EXISTS ''sync_schema_versions'' (''id'' INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, ''version'' integer, ''changed_at'' integer(8))', '0', NULL),
  ('202209271322.451', 'DROP TABLE IF EXISTS ''sync_schema_versions''', '0', NULL),
  ('202309200914', 'UPDATE metadata_item_settings SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202210260000', 'update directories set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at), deleted_at = iif(typeof(deleted_at) in (''integer'', ''real''), datetime(deleted_at, ''unixepoch'', ''localtime''), deleted_at)', '1', NULL),
  ('202210260000.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202210260000.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''directories'' AND type = ''table''', '0', NULL),
  ('202210260000.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202210260100', 'update library_sections set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at), scanned_at = iif(typeof(scanned_at) in (''integer'', ''real''), datetime(scanned_at, ''unixepoch'', ''localtime''), scanned_at)', '1', NULL),
  ('202210260100.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202210260100.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''library_sections'' AND type = ''table''', '0', NULL),
  ('202210260100.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202210260200', 'update section_locations set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at), scanned_at = iif(typeof(scanned_at) in (''integer'', ''real''), datetime(scanned_at, ''unixepoch'', ''localtime''), scanned_at)', '1', NULL),
  ('202210260200.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202210260200.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''section_locations'' AND type = ''table''', '0', NULL),
  ('202210260200.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202212012200', 'update tags set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202212012200.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202212012200.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''tags'' AND type = ''table''', '0', NULL),
  ('202212012200.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202212012300', 'update taggings set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at)', '1', NULL),
  ('202212012300.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202212012300.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''taggings'' AND type = ''table''', '0', NULL),
  ('202212012300.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202212022100', 'update media_grabs set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202212022100.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202212022100.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''media_grabs'' AND type = ''table''', '0', NULL),
  ('202212022100.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202212022200', 'update media_provider_resources set last_seen_at = iif(typeof(last_seen_at) in (''integer'', ''real''), datetime(last_seen_at, ''unixepoch'', ''localtime''), last_seen_at), created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202212022200.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202212022200.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''media_provider_resources'' AND type = ''table''', '0', NULL),
  ('202212022200.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202212022300', 'update media_subscriptions set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at), updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202212022300.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202212022300.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''media_subscriptions'' AND type = ''table''', '0', NULL),
  ('202212022300.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202301280000', NULL, NULL, NULL),
  ('20230118160000', NULL, NULL, NULL),
  ('20230830160000', 'select 1', '0', NULL),
  ('202309200901', 'UPDATE external_metadata_items SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200902', 'UPDATE hub_templates SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200903', 'UPDATE locatables SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200904', 'UPDATE media_grabs SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200905', 'UPDATE media_provider_resources SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200906', 'UPDATE media_stream_settings SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200907', 'UPDATE media_subscriptions SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200908', 'UPDATE metadata_agent_providers SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200909', 'UPDATE metadata_item_clusters SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200910', 'UPDATE metadata_item_setting_markers SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200911', 'UPDATE media_items SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200912', 'UPDATE media_parts SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200913', 'UPDATE media_streams SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202402260801', NULL, NULL, NULL),
  ('202309200915', 'UPDATE metadata_items SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200916', 'UPDATE play_queue_generators SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200917', 'UPDATE play_queues SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200918', 'UPDATE taggings SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202309200919', 'UPDATE tags SET extra_data = extra_data ->> ''url'' WHERE extra_data IS NOT NULL and json_valid(extra_data)', '0', NULL),
  ('202311120800', 'select 1', '0', NULL),
  ('202311171400', 'select 1', '0', NULL),
  ('20231120161500', NULL, NULL, NULL),
  ('202312190800', 'update blobs set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at)', '1', NULL),
  ('202312190800.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202312190800.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''blobs'' AND type = ''table''', '0', NULL),
  ('202312190800.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202401290800', 'update locatables set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at),updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202401290800.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202401290800.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''locatables'' AND type = ''table''', '0', NULL),
  ('202401290800.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202401290801', 'update accounts set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at),updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202401290801.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202401290801.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''accounts'' AND type = ''table''', '0', NULL),
  ('202401290801.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202401290802', 'update metadata_item_clusters set starts_at = iif(typeof(starts_at) in (''integer'', ''real''), datetime(starts_at, ''unixepoch'', ''localtime''), starts_at),ends_at = iif(typeof(ends_at) in (''integer'', ''real''), datetime(ends_at, ''unixepoch'', ''localtime''), ends_at)', '1', NULL),
  ('202401290802.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202401290802.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''metadata_item_clusters'' AND type = ''table''', '0', NULL),
  ('202401290802.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202401290803', 'update metadata_relations set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at),updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202401290803.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202401290803.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''metadata_relations'' AND type = ''table''', '0', NULL),
  ('202401290803.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202401290804', 'update play_queues set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at),updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202401290804.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202401290804.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''play_queues'' AND type = ''table''', '0', NULL),
  ('202401290804.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202401290805', 'update play_queue_generators set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at),updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202401290805.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202401290805.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''play_queue_generators'' AND type = ''table''', '0', NULL),
  ('202401290805.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202401290806', 'update plugins set installed_at = iif(typeof(installed_at) in (''integer'', ''real''), datetime(installed_at, ''unixepoch'', ''localtime''), installed_at),accessed_at = iif(typeof(accessed_at) in (''integer'', ''real''), datetime(accessed_at, ''unixepoch'', ''localtime''), accessed_at),modified_at = iif(typeof(modified_at) in (''integer'', ''real''), datetime(modified_at, ''unixepoch'', ''localtime''), modified_at)', '1', NULL),
  ('202401290806.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202401290806.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''plugins'' AND type = ''table''', '0', NULL),
  ('202401290806.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202401290807', 'update devices set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at),updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202401290807.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202401290807.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''devices'' AND type = ''table''', '0', NULL),
  ('202401290807.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202401290808', 'update statistics_resources set at = iif(typeof(at) in (''integer'', ''real''), datetime(at, ''unixepoch'', ''localtime''), at)', '1', NULL),
  ('202401290808.011', 'update statistics_media set at = iif(typeof(at) in (''integer'', ''real''), datetime(at, ''unixepoch'', ''localtime''), at)', '0', NULL),
  ('202401290808.021', 'update statistics_bandwidth set at = iif(typeof(at) in (''integer'', ''real''), datetime(at, ''unixepoch'', ''localtime''), at)', '0', NULL),
  ('202401290808.031', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202401290808.041', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''statistics_resources'' AND type = ''table''', '0', NULL),
  ('202401290808.051', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''statistics_media'' AND type = ''table''', '0', NULL),
  ('202401290808.061', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''statistics_bandwidth'' AND type = ''table''', '0', NULL),
  ('202401290808.071', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202402260802', 'update library_timeline_entries set updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202402260802.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202402260802.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''library_timeline_entries'' AND type = ''table''', '0', NULL),
  ('202402260802.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202402260803', 'update media_metadata_mappings set created_at = iif(typeof(created_at) in (''integer'', ''real''), datetime(created_at, ''unixepoch'', ''localtime''), created_at),updated_at = iif(typeof(updated_at) in (''integer'', ''real''), datetime(updated_at, ''unixepoch'', ''localtime''), updated_at)', '1', NULL),
  ('202402260803.011', 'PRAGMA writable_schema = RESET', '0', NULL),
  ('202402260803.021', 'UPDATE sqlite_schema SET sql = replace(sql, ''dt_integer(8)'', ''datetime'') WHERE name = ''media_metadata_mappings'' AND type = ''table''', '0', NULL),
  ('202402260803.031', 'PRAGMA writable_schema = TRUE', '0', NULL),
  ('202403110800', 'select 1', '0', NULL),
  ('202403120800', NULL, NULL, NULL),
  ('202404300800', NULL, NULL, NULL),
  ('202406050800', NULL, NULL, NULL),
  ('202406250800', NULL, NULL, NULL),
  ('202407231422', NULL, NULL, NULL),
  ('20240718114400', 'UPDATE library_sections SET agent = ''com.plexapp.agents.none'', language = ''en'' WHERE agent = ''tv.plex.agents.none'' AND section_type = 13', '0', ''),
  ('202407301359', 'UPDATE library_sections SET agent = ''com.plexapp.agents.none'', scanner = ''Plex Music Scanner'', language = ''xn'' WHERE agent = ''tv.plex.agents.none'' AND scanner = ''Plex Music''', '0', ''),
  ('202407301359.011', 'UPDATE library_sections SET agent = ''com.plexapp.agents.none'', scanner = ''Plex Series Scanner'', language = ''xn'' WHERE agent = ''tv.plex.agents.none'' AND scanner = ''Plex TV Series''', '0', ''),
  ('202407301359.021', 'UPDATE library_sections SET agent = ''com.plexapp.agents.none'', scanner = ''Plex Movie Scanner'', language = ''xn'' WHERE agent = ''tv.plex.agents.none'' AND scanner = ''Plex Movie''', '0', ''),
  ('202409201238', 'select 1', '0', ''),
  ('20210207150001', 'select 1', '0', NULL),
  ('20210207150002', 'select 1', '1', NULL),
  ('20210207150000', 'select 1', '0', NULL),
  ('202302020000', 'select 1', '0', NULL),
  ('202502171508', NULL, NULL, NULL),
  ('202503041220', NULL, NULL, NULL),
  ('202503041514', NULL, NULL, NULL),
  ('202504160804', NULL, NULL, NULL),
  ('202504161541', 'CREATE INDEX ''index_accounts_on_name'' ON ''accounts'' (''name'')', '0', ''),
  ('202504161541.011', 'ALTER TABLE ''accounts'' ADD ''salt'' varchar(255)', '0', ''),
  ('202504161541.021', 'ALTER TABLE ''accounts'' ADD ''hashed_password'' varchar(255)', '0', ''),
  ('202504211423', NULL, NULL, NULL),
  ('202504241552', 'CREATE TABLE IF NOT EXISTS ''media_metadata_mappings'' (''id'' INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, ''media_guid'' varchar(255), ''metadata_guid'' varchar(255), ''created_at'' dt_integer(8), ''updated_at'' dt_integer(8));', '0', ''),
  ('202504301225', 'CREATE INDEX ''index_library_timeline_entries_on_updated_at'' ON ''library_timeline_entries'' (''updated_at'' )', '0', ''),
  ('202504301225.011', 'CREATE INDEX ''index_library_timeline_entries_on_state'' ON ''library_timeline_entries'' (''state'' )', '0', ''),
  ('202504301225.021', 'CREATE INDEX ''index_library_timeline_entries_on_metadata_item_id'' ON ''library_timeline_entries'' (''metadata_item_id'' )', '0', ''),
  ('202504301225.031', 'CREATE INDEX ''index_library_timeline_entries_on_library_section_id'' ON ''library_timeline_entries'' (''library_section_id'' )', '0', ''),
  ('202504301225.041', 'CREATE TABLE IF NOT EXISTS ''library_timeline_entries'' (''id'' INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, ''library_section_id'' integer, ''metadata_item_id'' integer, ''state'' integer, ''updated_at'' dt_integer(8))', '0', ''),
  ('202505261219', 'select 1', '1', ''),
  ('202507011200', NULL, NULL, NULL),
  ('202507311200', NULL, NULL, NULL)$clusterplex_sql$; EXCEPTION WHEN OTHERS THEN RAISE WARNING 'plex_schema.sql line 4369: %', SQLERRM; END $clusterplex_do$;
RESET ROLE;
DO $clusterplex$ DECLARE found text := pg_catalog.current_setting('clusterplex.found_search_path'); BEGIN
  RESET ALL;
  PERFORM pg_catalog.set_config('search_path', found, false);
END $clusterplex$;
