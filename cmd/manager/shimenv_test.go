package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	plexdb "github.com/mediactl/clusterplex/pkg/plex/db"
)

func pgConfig() plexdb.Config {
	return plexdb.Config{
		Host: "postgres", Port: 5432, Database: "plex", User: "plex", Password: "s3cret",
		Schema: "plex", PoolSize: 50, PoolMax: 100,
	}
}

func TestShimEnvPreloadsTheInterposerAndPassesTheSameDatabase(t *testing.T) {
	// The shim reads its own PLEX_PG_* variables, so they have to agree with
	// what the manager connects with or the two halves read different data.
	env := shimEnv([]string{"PATH=/bin"}, Config{ShimLibrary: "/lib/shim.so", Postgres: pgConfig()})

	assert.Contains(t, env, "PATH=/bin", "the process environment is preserved")
	assert.Contains(t, env, "LD_PRELOAD=/lib/shim.so")
	assert.Contains(t, env, "PLEX_PG_HOST=postgres")
	assert.Contains(t, env, "PLEX_PG_PORT=5432")
	assert.Contains(t, env, "PLEX_PG_DATABASE=plex")
	assert.Contains(t, env, "PLEX_PG_USER=plex")
	assert.Contains(t, env, "PLEX_PG_PASSWORD=s3cret")
}

// Plex's environment is fixed when it starts, and restarting it ends every
// stream: the shim is told where the password's file is, and reads it for
// each connection it opens. With no file configured the variable is not set
// at all, so a shim finds nothing to read.
func TestShimEnvNamesThePasswordsFileOnlyWhenThereIsOne(t *testing.T) {
	with := pgConfig()
	with.PasswordFile = "/var/run/secrets/clusterplex/postgres/password"
	env := shimEnv(nil, Config{ShimLibrary: "/lib/shim.so", Postgres: with})
	assert.Contains(t, env, "PLEX_PG_PASSWORD_FILE=/var/run/secrets/clusterplex/postgres/password")
	assert.Contains(t, env, "PLEX_PG_PASSWORD=s3cret", "the password it started with stands while the file holds none")
	assert.Contains(t, pgEnv(Config{Postgres: with}), "PLEX_PG_PASSWORD_FILE=/var/run/secrets/clusterplex/postgres/password")

	for _, v := range shimEnv(nil, Config{ShimLibrary: "/lib/shim.so", Postgres: pgConfig()}) {
		assert.NotContains(t, v, "PLEX_PG_PASSWORD_FILE")
	}
}

func TestShimEnvAlwaysPassesASchema(t *testing.T) {
	// The shim builds "SET search_path TO <schema>, public" unconditionally, so
	// an absent schema is not a fallback to the default search path: it sends
	// "SET search_path TO , public", which is a syntax error. Every connection
	// then fails and Plex dies partway through its migrations, complaining
	// that its own tables do not exist.
	env := shimEnv(nil, Config{ShimLibrary: "/lib/shim.so", Postgres: pgConfig()})
	assert.Contains(t, env, "PLEX_PG_SCHEMA=plex")
}

func TestShimEnvSizesTheConnectionPool(t *testing.T) {
	// Plex opens 20 sessions to the library per process, and every pod runs
	// one, so the pool has to be sized deliberately rather than left at
	// whatever the shim defaults to.
	env := shimEnv(nil, Config{ShimLibrary: "/lib/shim.so", Postgres: pgConfig()})
	assert.Contains(t, env, "PLEX_PG_POOL_SIZE=50")
	assert.Contains(t, env, "PLEX_PG_POOL_MAX=100")
}

func TestShimEnvSizesTheStatementCacheOnlyWhenAsked(t *testing.T) {
	// Unset, the shim's own default stands; the variable set to 0 would be
	// read as its floor.
	env := shimEnv(nil, Config{ShimLibrary: "/lib/shim.so", Postgres: pgConfig()})
	for _, e := range env {
		assert.NotContains(t, e, "PLEX_PG_STMT_CACHE_SIZE")
	}
	pg := pgConfig()
	pg.StatementCache = 64
	env = shimEnv(nil, Config{ShimLibrary: "/lib/shim.so", Postgres: pg})
	assert.Contains(t, env, "PLEX_PG_STMT_CACHE_SIZE=64")

	podIdentity(t)
	c, err := loadConfig([]string{"--postgres-statement-cache", "64"})
	require.NoError(t, err)
	assert.Equal(t, 64, c.Postgres.StatementCache)
}

func TestShimEnvLeavesPlexAloneWhenNoShimIsConfigured(t *testing.T) {
	env := shimEnv([]string{"PATH=/bin"}, Config{Postgres: pgConfig()})
	assert.Equal(t, []string{"PATH=/bin"}, env)
}

func TestCheckShimFailsWhenTheInterposerIsMissing(t *testing.T) {
	// Plex starts happily without it and silently uses its own SQLite file, so
	// this would otherwise surface as an empty library rather than an error.
	err := checkShim(Config{ShimLibrary: filepath.Join(t.TempDir(), "absent.so")})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "absent.so")
}

func TestCheckShimPassesWhenTheInterposerIsPresent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shim.so")
	require.NoError(t, os.WriteFile(path, nil, 0o644))
	require.NoError(t, checkShim(Config{ShimLibrary: path}))
}

func TestCheckShimIsSatisfiedWhenNoShimIsConfigured(t *testing.T) {
	require.NoError(t, checkShim(Config{}))
}

func TestShimEnvLeavesSIGCHLDAloneSoPlexCanStartItsPlugIns(t *testing.T) {
	// The shim sets SIGCHLD to SIG_IGN by default, to keep Plex's
	// CrashUploader from raising it on every exit. With SIGCHLD ignored the
	// kernel reaps children itself and wait() fails with ECHILD, so Plex
	// cannot manage the Python processes its plug-ins run in: the System
	// bundle never reports its port, every /:/plugins request answers 503 and
	// the server never finishes starting. It gets as far as "Media provider
	// refresh complete" and stops there, which reads like a hang rather than a
	// misconfiguration.
	//
	// We do not need what it buys. Plex runs under our own subreaper, which is
	// what absorbs the vfork re-exec, and its CrashUploader is replaced by a
	// no-op binary.
	env := shimEnv(nil, Config{ShimLibrary: "/lib/shim.so", Postgres: pgConfig()})

	assert.Contains(t, env, "PLEX_PG_DISABLE_SIGCHLD_IGNORE=1")
}

func TestShimEnvSetsNoLocaleBecausePlexCannotParseOne(t *testing.T) {
	// Plex's bundled boost::locale takes the charset from the locale name and
	// does not recognise the one in "C.utf8". It falls back to ASCII, which
	// its own build rejects, and dies while loading translations:
	//
	//	libc++abi: terminating with uncaught exception of type
	//	  boost::locale::conv::invalid_charset_error:
	//	  Invalid or unsupported charset:Invalid simple encoding ASCII
	//
	// With no locale set at all it picks its own and runs. That is what the
	// image Plex ships in does, and it is what we do: the variables were added
	// here to stop it rejecting a glibc-style en_US.UTF-8 that nothing sets
	// any more.
	env := shimEnv(nil, Config{ShimLibrary: "/lib/shim.so", Postgres: pgConfig()})

	for _, v := range env {
		name, _, _ := strings.Cut(v, "=")
		assert.NotContains(t, []string{"LANG", "LANGUAGE", "LC_ALL", "LC_CTYPE"}, name,
			"Plex picks its own locale; naming one crashes it")
	}
}

func TestTheShimLogsOnlyErrorsUnlessAskedForMore(t *testing.T) {
	// The shim defaults to INFO, which is a column type, a pool slot and a
	// statement handle for every value Plex reads. It lands on the manager's
	// own stderr, so every other component's output is buried under it, and
	// the file it keeps reaches tens of megabytes on a single start.
	env := shimEnv([]string{"PATH=/bin"}, Config{ShimLibrary: "/lib/shim.so", Postgres: pgConfig()})

	assert.Contains(t, env, "PLEX_PG_LOG_LEVEL=ERROR")
}

func TestAnOperatorCanStillTurnTheShimLogBackUp(t *testing.T) {
	// Raising it is how most of the bugs in this repo were found, so the
	// quiet default has to stay a default rather than become a decision.
	env := shimEnv(
		[]string{"PATH=/bin", "PLEX_PG_LOG_LEVEL=DEBUG"},
		Config{ShimLibrary: "/lib/shim.so", Postgres: pgConfig()},
	)

	assert.Contains(t, env, "PLEX_PG_LOG_LEVEL=DEBUG")
	assert.NotContains(t, env, "PLEX_PG_LOG_LEVEL=ERROR",
		"two values for one variable leave it to whichever libc reads it first")
}

func TestTheShimsOwnIdleTimeoutIsLeftAlone(t *testing.T) {
	// This was pinned to a day for one build, to stop the pool reclaiming a
	// connection Plex was still using. The fork fixes that at the source as
	// of v1.3.17-clusterplex.14 — the pool counts the handles still holding a
	// slot instead of guessing from idle time and thread liveness.
	//
	// Keeping the workaround would have been worse than useless: disabling
	// the reclaim leaks the slots of threads that really did die, and it
	// would have hidden whether the real fix works.
	env := shimEnv([]string{"PATH=/bin"}, Config{ShimLibrary: "/lib/shim.so", Postgres: pgConfig()})

	for _, v := range env {
		assert.False(t, strings.HasPrefix(v, "PLEX_PG_IDLE_TIMEOUT="),
			"the shim's default is the right one now: %s", v)
	}
}

func TestTheShimLogsToStderrSoEachPodKeepsItsOwnLog(t *testing.T) {
	// The shim's default log file lands in Plex's state directory, which is
	// the plex-config claim every pod mounts. Three shims then append to one
	// file, and on a busy start their lines interleave mid-line, so a log
	// read from any pod is a shuffle of all of them -- one pod's restart
	// looked like another's, and a reaper run could not be attributed at
	// all. stderr is per pod and already wrapped into the manager's log.
	env := shimEnv([]string{"PATH=/bin"}, Config{ShimLibrary: "/lib/shim.so", Postgres: pgConfig()})

	assert.Contains(t, env, "PLEX_PG_LOG_FILE=stderr")
}

func TestAnOperatorCanStillPointTheShimLogAtAFile(t *testing.T) {
	env := shimEnv(
		[]string{"PATH=/bin", "PLEX_PG_LOG_FILE=/tmp/shim.log"},
		Config{ShimLibrary: "/lib/shim.so", Postgres: pgConfig()},
	)

	assert.Contains(t, env, "PLEX_PG_LOG_FILE=/tmp/shim.log")
	assert.NotContains(t, env, "PLEX_PG_LOG_FILE=stderr",
		"two values for one variable leave it to whichever libc reads it first")
}

func TestShimEnvNamesTheGuideSocket(t *testing.T) {
	cfg := Config{ShimLibrary: "/usr/local/lib/plex-postgresql/db_interpose_pg.so", GuideSocket: GuideSocket, Postgres: plexdb.Config{Schema: "plex"}}
	assert.Contains(t, shimEnv(nil, cfg), "PLEX_PG_GUIDE_SOCKET=/tmp/clusterplex-guides.sock")
	cfg.GuideSocket = ""
	assert.NotContains(t, strings.Join(shimEnv(nil, cfg), "\n"), "PLEX_PG_GUIDE_SOCKET", "no socket, and the poll copies every load")
}

func TestShimEnvTurnsGuideLoadsInPostgresOnOnlyWithTheSocket(t *testing.T) {
	cfg := Config{ShimLibrary: "/usr/local/lib/plex-postgresql/db_interpose_pg.so", GuideSocket: GuideSocket, Postgres: plexdb.Config{Schema: "plex"}}
	assert.NotContains(t, strings.Join(shimEnv(nil, cfg), "\n"), "PLEX_PG_GUIDE_LOADS", "off by default")
	cfg.LiveTV.GuideLoadsInPostgres = true
	assert.Contains(t, shimEnv(nil, cfg), "PLEX_PG_GUIDE_LOADS=1")
	cfg.GuideSocket = ""
	assert.NotContains(t, strings.Join(shimEnv(nil, cfg), "\n"), "PLEX_PG_GUIDE_LOADS", "a load can only be staged over the socket")
}
