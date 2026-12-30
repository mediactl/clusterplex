package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/viper"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/clustarrwatch"
	plexprefs "github.com/mediactl/clusterplex/pkg/plex/prefs"
	plexprovision "github.com/mediactl/clusterplex/pkg/plex/provision"
)

// podIdentity sets the minimum a manager needs to start: who this pod is, and
// where the shared library lives.
func podIdentity(t *testing.T) {
	t.Helper()
	t.Setenv("POD_NAME", "plex-0")
	t.Setenv("POD_NAMESPACE", "media")
	t.Setenv("CLUSTERPLEX_POSTGRES_HOST", "postgres")
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	return p
}

func TestConfigDefaults(t *testing.T) {
	podIdentity(t)
	c, err := loadConfig(nil)
	require.NoError(t, err)

	assert.Equal(t, "/usr/lib/plexmediaserver/Plex Media Server", c.PMSBinary)
	assert.Equal(t, "/usr/lib/plexmediaserver", c.BinDir)
	assert.Equal(t, 32400, c.PMSPort)
	assert.Equal(t, "169.254.1.0/30", c.PlexSubnet.String())
	assert.Equal(t, 50051, c.WorkerPort)
	assert.Equal(t, "/var/run/clusterplex.sock", c.Socket)
	assert.Equal(t, "/var/lib/plexmediaserver/Library/Application Support/Plex Media Server", c.PlexDir)
	assert.Equal(t, "/var/lib/plexmediaserver/Library/Application Support/Plex Media Server/plexmediaserver.pid", c.PIDFile())
	assert.Equal(t, "cluster-plex-plextv", c.LeaseName)
	assert.Equal(t, "plex-workers", c.WorkersService)
	assert.Equal(t, "plex-0.plex-workers.media.svc.cluster.local:32400", c.PMSAddr())
	assert.Empty(t, c.Preferences)

	// Per-pod, because every pod runs Plex and a session's chunks are read
	// back by the pod that wrote them (ADR-0004).
	assert.Equal(t, "/transcode", c.TranscodeDir)
	assert.Equal(t, 2*time.Minute, c.DrainTimeout, "a stopping pod lets the streams it holds finish for this long")

	assert.Equal(t, 5432, c.Postgres.Port)
	assert.Equal(t, "plex", c.Postgres.Database)
	assert.Equal(t, "plex", c.Postgres.User)
}

func TestConfigRequiresALibraryDatabase(t *testing.T) {
	// There is no local database any more, so a missing host is fatal rather
	// than something discovered on the first query.
	t.Setenv("POD_NAME", "plex-0")
	t.Setenv("POD_NAMESPACE", "media")
	t.Setenv("CLUSTERPLEX_POSTGRES_HOST", "")

	_, err := loadConfig(nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "host")
}

func TestPlexNeverRunsItsOwnScheduler(t *testing.T) {
	// Not a setting: every pod runs its own copy of the scheduler with no
	// knowledge of the others, so there is no mode in which leaving it on is
	// right. There is deliberately no flag to turn it back on.
	podIdentity(t)
	c, err := loadConfig([]string{"--postgres-host", "postgres"})
	require.NoError(t, err)

	for _, task := range plexprefs.ButlerTasks {
		assert.Equal(t, "0", c.EnforcedPreferences("")[task], task)
	}
}

func TestLiveTVKeepsPlexsGuideRefreshOn(t *testing.T) {
	// The one scheduler task Live TV depends on: nothing else refreshes a
	// DVR's guide, and PMS's refresh is incremental (two-day chunks) where
	// a reload is the whole guide.
	c := Config{LiveTV: LiveTVConfig{Enabled: true}}
	assert.Equal(t, "1", c.EnforcedPreferences("")["ButlerTaskRefreshEpgGuides"])
	c.LiveTV.Enabled = false
	assert.Equal(t, "0", c.EnforcedPreferences("")["ButlerTaskRefreshEpgGuides"])
}

// TestLiveTVRefusesASecondPlexPod: every PMS refreshes the shared guide and
// records the shared recording rules on its own (the kind rig, 2026-11-09:
// a second pod's PMS refreshed the cloud guide at its boot), so with Live TV
// on, a pod past a StatefulSet's first refuses to start, and Plex never
// runs there. Without Live TV every pod serves.
func TestLiveTVRefusesASecondPlexPod(t *testing.T) {
	podIdentity(t)
	liveTV := writeConfig(t, `
plex:
  clustarr:
    namespace: clustarr-system
  liveTV:
    enabled: true
`)
	_, err := loadConfig([]string{"--config", liveTV})
	require.NoError(t, err, "plex-0 runs Live TV")

	t.Setenv("POD_NAME", "plex-1")
	_, err = loadConfig([]string{"--config", liveTV})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "plex.liveTV.enabled needs one Plex pod, and this is plex-1")

	_, err = loadConfig(nil)
	require.NoError(t, err, "plex-1 serves without Live TV")
}

func TestOnlyAStatefulSetsFirstPodMayRunLiveTV(t *testing.T) {
	for pod, refused := range map[string]bool{
		"plex-0":         false,
		"plex-1":         true,
		"cluster-plex-2": true,
		"plex-10":        true,
		"plex":           false, // not a StatefulSet pod: a manager run by hand
		"plex-local":     false,
		"plex-":          false,
	} {
		err := liveTVNeedsOnePod(pod, LiveTVConfig{Enabled: true})
		assert.Equal(t, refused, err != nil, "%s: %v", pod, err)
		assert.NoError(t, liveTVNeedsOnePod(pod, LiveTVConfig{}), "%s without Live TV", pod)
		assert.NoError(t, liveTVNeedsOnePod(pod, LiveTVConfig{Enabled: true, SeveralPods: true}), "%s with severalPods", pod)
	}
}

func TestTheExternalURLIsWhatPlexAdvertises(t *testing.T) {
	podIdentity(t)
	c, err := loadConfig([]string{
		"--postgres-host", "postgres",
		"--plex-external-url", "https://plex.example.com:443",
	})
	require.NoError(t, err)
	assert.Equal(t, "https://plex.example.com:443", c.EnforcedPreferences(c.ExternalURL)["customConnections"])
}

func TestConfigRefusesAdvertisingAnAddressThatIsNotAURL(t *testing.T) {
	// It goes straight to clients, which simply fail to connect, so a typo
	// here is otherwise only visible as "remote access does not work".
	podIdentity(t)
	_, err := loadConfig([]string{"--postgres-host", "postgres", "--plex-external-url", "plex.example.com"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "plex-external-url")
}

func TestUPnPAndRemoteAccessPublishingAreForcedOff(t *testing.T) {
	podIdentity(t)
	c, err := loadConfig([]string{"--postgres-host", "postgres"})
	require.NoError(t, err)

	prefs := c.EnforcedPreferences("")
	assert.Equal(t, "0", prefs["PublishServerOnPlexOnlineKey"])
	assert.Equal(t, "1", prefs["ManualPortMappingMode"])
	// GDM announces a pod's own address on the LAN. Every pod would announce
	// itself under one identity, and a client on the same network would reach
	// a pod directly rather than the proxy that pins its session.
	assert.Equal(t, "0", prefs["GdmEnabled"])
}

func TestTheTranscodeDirectoryIsForcedOntoPerPodStorage(t *testing.T) {
	// Every pod runs Plex (ADR-0004) and they share one volume for Metadata
	// and the identity. Transcode chunks must not go there: they are written
	// and read back by the one pod serving that session, which the proxy pins,
	// so shared storage would be a network round trip per chunk for nothing.
	// Left to itself Plex puts them under Cache, which is shared.
	podIdentity(t)
	c, err := loadConfig([]string{"--postgres-host", "postgres"})
	require.NoError(t, err)

	assert.Equal(t, "/transcode", c.EnforcedPreferences("")["TranscoderTempDirectory"])
}

func TestTheTranscodeDirectoryCanBeMovedButNotDeclared(t *testing.T) {
	// It has to match what the pod actually mounts, so it is a setting of its
	// own rather than a preference an operator writes by hand.
	podIdentity(t)
	c, err := loadConfig([]string{"--postgres-host", "postgres", "--plex-transcode-dir", "/fast/transcode"})
	require.NoError(t, err)
	assert.Equal(t, "/fast/transcode", c.EnforcedPreferences("")["TranscoderTempDirectory"])

	_, err = loadConfig([]string{"--plex-preference", "TranscoderTempDirectory=/tmp"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TranscoderTempDirectory")
}

func TestAForcedSettingCannotBeDeclaredAsAPreference(t *testing.T) {
	podIdentity(t)
	_, err := loadConfig([]string{"--plex-preference", "PublishServerOnPlexOnlineKey=1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "PublishServerOnPlexOnlineKey")
}

func TestOperatorPreferencesCannotOverrideTheForcedOnes(t *testing.T) {
	// Belt and braces: even if one slipped past validation, the manager's own
	// values are applied last.
	podIdentity(t)
	c, err := loadConfig([]string{"--postgres-host", "postgres", "--plex-preference", "FriendlyName=Cluster Plex"})
	require.NoError(t, err)

	prefs := c.EnforcedPreferences("")
	assert.Equal(t, "Cluster Plex", prefs["FriendlyName"])
	assert.Equal(t, "0", prefs["ButlerTaskAnalyzeMedia"])
}

func TestTheDefaultsAreWrittenUnderTheOperatorsPreferences(t *testing.T) {
	// cluster-plex's own choices reach Preferences.xml on every start, and
	// a declared value of one of them wins.
	podIdentity(t)
	c, err := loadConfig([]string{"--postgres-host", "postgres"})
	require.NoError(t, err)
	prefs := c.EnforcedPreferences("")
	assert.Equal(t, "0", prefs["sendCrashReports"])
	assert.Equal(t, "1", prefs["DvrIncrementalEpgLoader"])

	c, err = loadConfig([]string{"--postgres-host", "postgres", "--plex-preference", "sendCrashReports=1"})
	require.NoError(t, err)
	assert.Equal(t, "1", c.EnforcedPreferences("")["sendCrashReports"])
}

func TestConfigKeepsWorkingWithTheExistingEnvironmentVariableNames(t *testing.T) {
	podIdentity(t)
	t.Setenv("CLUSTERPLEX_WORKER_PORT", "1234")
	t.Setenv("CLUSTERPLEX_PMS_BINARY", "/opt/pms")

	c, err := loadConfig(nil)
	require.NoError(t, err)
	assert.Equal(t, 1234, c.WorkerPort)
	assert.Equal(t, "/opt/pms", c.PMSBinary)
}

func TestConfigReadsAYAMLFile(t *testing.T) {
	podIdentity(t)
	path := writeConfig(t, `
worker-port: 4321
plex-dir: /srv/plex
plex:
  preferences:
    - name: FriendlyName
      value: Cluster Plex
    - name: LogVerbose
      value: "1"
`)
	c, err := loadConfig([]string{"--config", path})
	require.NoError(t, err)

	assert.Equal(t, 4321, c.WorkerPort)
	assert.Equal(t, "/srv/plex", c.PlexDir)
	assert.Equal(t, map[string]string{"FriendlyName": "Cluster Plex", "LogVerbose": "1"}, c.Preferences)
}

func TestConfigPrecedenceIsFlagThenEnvThenFile(t *testing.T) {
	podIdentity(t)
	path := writeConfig(t, "probe-port: 1111\nworker-port: 2222\npostgres-port: 3333\n")
	t.Setenv("CLUSTERPLEX_PROBE_PORT", "4444")
	t.Setenv("CLUSTERPLEX_WORKER_PORT", "5555")

	c, err := loadConfig([]string{"--config", path, "--probe-port", "6666"})
	require.NoError(t, err)

	assert.Equal(t, 6666, c.ProbePort, "flag wins")
	assert.Equal(t, 5555, c.WorkerPort, "env beats file")
	assert.Equal(t, 3333, c.Postgres.Port, "file beats default")
}

func TestPreferencesComeFromFileEnvAndFlags(t *testing.T) {
	podIdentity(t)
	path := writeConfig(t, `
plex:
  preferences:
    - name: FromFile
      value: file
`)
	t.Setenv("CLUSTERPLEX_PLEX_PREFERENCE_FromEnv", "env")

	c, err := loadConfig([]string{"--config", path, "--plex-preference", "FromFlag=flag"})
	require.NoError(t, err)

	assert.Equal(t, map[string]string{"FromFile": "file", "FromEnv": "env", "FromFlag": "flag"}, c.Preferences)
}

func TestPreferenceEnvVariablesKeepTheirCaseBecausePlexKeysAreCaseSensitive(t *testing.T) {
	podIdentity(t)
	t.Setenv("CLUSTERPLEX_PLEX_PREFERENCE_FriendlyName", "Cluster Plex")

	c, err := loadConfig(nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"FriendlyName": "Cluster Plex"}, c.Preferences)
}

func TestPreferencePrecedenceIsFlagThenEnvThenFile(t *testing.T) {
	podIdentity(t)
	path := writeConfig(t, `
plex:
  preferences:
    - name: FriendlyName
      value: from-file
    - name: LogVerbose
      value: from-file
`)
	t.Setenv("CLUSTERPLEX_PLEX_PREFERENCE_FriendlyName", "from-env")
	t.Setenv("CLUSTERPLEX_PLEX_PREFERENCE_LogVerbose", "from-env")

	c, err := loadConfig([]string{"--config", path, "--plex-preference", "FriendlyName=from-flag"})
	require.NoError(t, err)

	assert.Equal(t, "from-flag", c.Preferences["FriendlyName"])
	assert.Equal(t, "from-env", c.Preferences["LogVerbose"])
}

func TestPreferenceValuesMayContainEqualsSigns(t *testing.T) {
	podIdentity(t)
	c, err := loadConfig([]string{"--plex-preference", "FriendlyName=a=b"})
	require.NoError(t, err)
	assert.Equal(t, "a=b", c.Preferences["FriendlyName"])
}

func TestConfigRejectsAPreferenceThatWouldOverwriteTheServerIdentity(t *testing.T) {
	podIdentity(t)
	_, err := loadConfig([]string{"--plex-preference", "MachineIdentifier=nope"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "MachineIdentifier")
}

func TestConfigRejectsAMalformedPreferenceFlag(t *testing.T) {
	podIdentity(t)
	_, err := loadConfig([]string{"--plex-preference", "NoEqualsSign"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "NoEqualsSign")
}

func TestConfigRejectsAMissingConfigFile(t *testing.T) {
	podIdentity(t)
	_, err := loadConfig([]string{"--config", "/nonexistent/config.yaml"})
	require.Error(t, err)
}

func TestConfigRejectsMalformedPort(t *testing.T) {
	podIdentity(t)
	t.Setenv("CLUSTERPLEX_WORKER_PORT", "abc")
	_, err := loadConfig(nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "worker-port")
}

func TestConfigRequiresPodIdentity(t *testing.T) {
	t.Setenv("POD_NAME", "")
	t.Setenv("POD_NAMESPACE", "")
	_, err := loadConfig(nil)
	require.Error(t, err)
}

func TestMachineIdentifierSettingPinsTheServerIdentity(t *testing.T) {
	podIdentity(t)
	const id = "9c67996e-8b08-44b9-9c83-a6d317322a2d"

	c, err := loadConfig([]string{"--plex-machine-identifier", id})
	require.NoError(t, err)
	assert.Equal(t, id, c.Preferences["MachineIdentifier"])
}

func TestMachineIdentifierSettingReadsTheConfigFileAndEnvironment(t *testing.T) {
	podIdentity(t)
	path := writeConfig(t, "plex:\n  machine-identifier: 9c67996e-8b08-44b9-9c83-a6d317322a2d\n")

	fromFile, err := loadConfig([]string{"--config", path})
	require.NoError(t, err)
	assert.Equal(t, "9c67996e-8b08-44b9-9c83-a6d317322a2d", fromFile.Preferences["MachineIdentifier"])

	t.Setenv("CLUSTERPLEX_PLEX_MACHINE_IDENTIFIER", "99999999-8888-7777-6666-555555555555")
	fromEnv, err := loadConfig([]string{"--config", path})
	require.NoError(t, err)
	assert.Equal(t, "99999999-8888-7777-6666-555555555555", fromEnv.Preferences["MachineIdentifier"], "env beats file")
}

func TestMachineIdentifierMustBeAUUID(t *testing.T) {
	podIdentity(t)
	_, err := loadConfig([]string{"--plex-machine-identifier", "not-a-uuid"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "UUID")
}

func TestMachineIdentifierConflictingWithAnExplicitPreferenceIsRejected(t *testing.T) {
	podIdentity(t)
	_, err := loadConfig([]string{
		"--plex-machine-identifier", "9c67996e-8b08-44b9-9c83-a6d317322a2d",
		"--plex-preference", "MachineIdentifier=99999999-8888-7777-6666-555555555555",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "machine-identifier")
}

func TestMachineIdentifierAgreeingWithAnExplicitPreferenceIsFine(t *testing.T) {
	podIdentity(t)
	const id = "9c67996e-8b08-44b9-9c83-a6d317322a2d"
	c, err := loadConfig([]string{"--plex-machine-identifier", id, "--plex-preference", "MachineIdentifier=" + id})
	require.NoError(t, err)
	assert.Equal(t, id, c.Preferences["MachineIdentifier"])
}

func TestPostgresSettingsComeFromTheEnvironmentLikeEverythingElse(t *testing.T) {
	podIdentity(t)
	t.Setenv("CLUSTERPLEX_POSTGRES_HOST", "db.media.svc")
	t.Setenv("CLUSTERPLEX_POSTGRES_PASSWORD", "s3cret")
	t.Setenv("CLUSTERPLEX_POSTGRES_PASSWORD_FILE", " /var/run/secrets/clusterplex/postgres/password\n")
	t.Setenv("CLUSTERPLEX_POSTGRES_DATABASE", "plexlib")

	c, err := loadConfig(nil)
	require.NoError(t, err)

	assert.Equal(t, "db.media.svc", c.Postgres.Host)
	assert.Equal(t, "plexlib", c.Postgres.Database)
	assert.Equal(t, "s3cret", c.Postgres.Password)
	assert.Equal(t, "/var/run/secrets/clusterplex/postgres/password", c.Postgres.PasswordFile)
}

// The link is link-local and invisible outside the pod, but it still has to
// not collide with anything the pod already routes, so it stays configurable.
func TestPlexSubnetIsConfigurable(t *testing.T) {
	podIdentity(t)
	c, err := loadConfig([]string{"--plex-subnet", "10.255.0.0/30"})
	require.NoError(t, err)
	assert.Equal(t, "10.255.0.0/30", c.PlexSubnet.String())
}

func TestConfigRejectsAPlexSubnetThatIsNotAPrefix(t *testing.T) {
	podIdentity(t)
	_, err := loadConfig([]string{"--plex-subnet", "169.254.1.1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "plex-subnet")
}

func TestProvisioningIsReadFromTheConfigFile(t *testing.T) {
	podIdentity(t)
	path := writeConfig(t, `
plex:
  metadataProviders:
    - uri: http://clustarr-ui.clustarr-system.svc:8080/plex/movies
  libraries:
    - name: Movies
      type: movie
      provider: tv.plex.agents.custom.clustarr.movies
      language: en-US
      locations: [/media/movies]
      switchAgent: true
      formerNames: [Clustarr Movies]
      preferences:
        - {name: useSeasonTitles, value: 0}
    - name: Music
      type: artist
      provider: tv.plex.agents.nfo.music
      locations: [/media/music]
      native: true
  clustarr:
    enabled: true
    namespace: clustarr-system
    pathMappings:
      - {clustarr: /data/media, plex: /media}
`)
	c, err := loadConfig([]string{"--config", path})
	require.NoError(t, err)
	assert.Equal(t, []plexprovision.ProviderRef{{URI: "http://clustarr-ui.clustarr-system.svc:8080/plex/movies"}}, c.Provision.Providers)
	require.Len(t, c.Provision.Libraries, 2)
	assert.True(t, c.Provision.Libraries[1].Native, "a music library is read as native")
	assert.Equal(t, []string{"Movies"}, c.Provision.LibraryNames(), "and is none the projection owns")
	assert.True(t, c.Provision.Libraries[0].SwitchAgent, "camelCase keys survive viper's lowercasing")
	assert.Equal(t, []string{"/media/movies"}, c.Provision.Libraries[0].Locations)
	assert.Equal(t, []string{"Clustarr Movies"}, c.Provision.Libraries[0].FormerNames, "a former name keeps its case")
	assert.Equal(t, []plexprovision.Preference{{Name: "useSeasonTitles", Value: "0"}}, c.Provision.Libraries[0].Preferences,
		"a library preference keeps its case, and an unquoted value reads as a string")
	assert.Equal(t, ClustarrConfig{
		Enabled: true, Namespace: "clustarr-system",
		PathMappings: []clustarrwatch.Mapping{{Clustarr: "/data/media", Plex: "/media"}},
	}, c.Clustarr)
}

func TestProvisioningIsOffWhenNothingIsDeclared(t *testing.T) {
	podIdentity(t)
	c, err := loadConfig(nil)
	require.NoError(t, err)
	assert.Empty(t, c.Provision.Providers)
	assert.Empty(t, c.Provision.Libraries)
	assert.False(t, c.Clustarr.Enabled)
}

func TestConfigRefusesAClustarrWatchItCannotUse(t *testing.T) {
	podIdentity(t)
	for name, body := range map[string]string{
		"no namespace":              "plex:\n  clustarr:\n    enabled: true\n    pathMappings: [{clustarr: /data, plex: /media}]\n",
		"no mappings":               "plex:\n  clustarr:\n    enabled: true\n    namespace: c\n",
		"relative mapping":          "plex:\n  clustarr:\n    enabled: true\n    namespace: c\n    pathMappings: [{clustarr: data, plex: /media}]\n",
		"duplicate clustarr side":   "plex:\n  clustarr:\n    enabled: true\n    namespace: c\n    pathMappings: [{clustarr: /data, plex: /a}, {clustarr: /data/, plex: /b}]\n",
		"library without type":      "plex:\n  libraries:\n    - {name: M, provider: p, locations: [/media]}\n",
		"former name twice":         "plex:\n  libraries:\n    - {name: M, type: movie, provider: p, locations: [/media], formerNames: [Old]}\n    - {name: T, type: show, provider: p, locations: [/tv], formerNames: [Old]}\n",
		"fixed library preference":  "plex:\n  libraries:\n    - {name: M, type: movie, provider: p, locations: [/media], preferences: [{name: enableBIFGeneration, value: 1}]}\n",
		"artist library not native": "plex:\n  libraries:\n    - {name: M, type: artist, provider: tv.plex.agents.nfo.music, locations: [/music]}\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadConfig([]string{"--config", writeConfig(t, body)})
			require.Error(t, err)
		})
	}
}

// The remux pool is on by default and found by its pods' label; an empty
// selector turns it off, leaving every browser stream to Plex's transcoder.
func TestTheRemuxPoolDefaults(t *testing.T) {
	podIdentity(t)
	c, err := loadConfig(nil)
	require.NoError(t, err)
	assert.Equal(t, "app=plex-remux", c.RemuxSelector)
	assert.Equal(t, 50052, c.RemuxPort)
	c, err = loadConfig([]string{"--remux-selector="})
	require.NoError(t, err)
	assert.Empty(t, c.RemuxSelector)
}

// The Secret clustarr reads the server's token from is named in the
// clustarr section, beside the namespace it lives in.
func TestTheClustarrSectionNamesTheTokenSecret(t *testing.T) {
	podIdentity(t)
	c, err := loadConfig([]string{"--config", writeConfig(t, `
plex:
  clustarr:
    enabled: true
    namespace: clustarr-system
    tokenSecret: plex-token
    pathMappings:
      - {clustarr: /data/media, plex: /media}
`)})
	require.NoError(t, err)
	assert.Equal(t, "plex-token", c.Clustarr.TokenSecret)
}

// The ui's address is what collection images under its /art/ are
// fetched from (clustarr's 2026-11-10 plex-collections design).
func TestTheClustarrSectionNamesTheUIURL(t *testing.T) {
	podIdentity(t)
	c, err := loadConfig([]string{"--config", writeConfig(t, `
plex:
  clustarr:
    enabled: true
    namespace: clustarr-system
    uiURL: https://clustarr.k8s.appkins.io
    pathMappings:
      - {clustarr: /data/media, plex: /media}
`)})
	require.NoError(t, err)
	assert.Equal(t, "https://clustarr.k8s.appkins.io", c.Clustarr.UIURL)

	for _, bad := range []string{"clustarr.k8s.appkins.io", "ftp://clustarr/", "https://"} {
		_, err := loadConfig([]string{"--config", writeConfig(t, "plex:\n  clustarr:\n    enabled: true\n    namespace: c\n    uiURL: "+bad+"\n    pathMappings: [{clustarr: /data, plex: /media}]\n")})
		require.Error(t, err, bad)
	}
}

func TestClustarrsRefreshesArePacedOneAtATimeUnlessToldOtherwise(t *testing.T) {
	podIdentity(t)
	for body, want := range map[string]int{
		"":                        1, // unset: the default
		"    refreshAtOnce: 0\n":  1,
		"    refreshAtOnce: 3\n":  3,
		"    refreshAtOnce: -1\n": 0, // no pace
	} {
		c, err := loadConfig([]string{"--config", writeConfig(t, "plex:\n  clustarr:\n    enabled: true\n    namespace: c\n"+body+"    pathMappings: [{clustarr: /data, plex: /media}]\n")})
		require.NoError(t, err, body)
		assert.Equal(t, want, c.Clustarr.RefreshesAtOnce(), body)
	}
}

func TestConfigRefusesATokenSecretItCannotWrite(t *testing.T) {
	podIdentity(t)
	for name, body := range map[string]string{
		"not a name":      "plex:\n  clustarr:\n    enabled: true\n    namespace: c\n    tokenSecret: Plex_Token\n    pathMappings: [{clustarr: /data, plex: /media}]\n",
		"clustarr is off": "plex:\n  clustarr:\n    tokenSecret: plex-token\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadConfig([]string{"--config", writeConfig(t, body)})
			require.Error(t, err)
		})
	}
}

// The claim code is a credential: it comes from the environment, which the
// StatefulSet fills from a Secret, as CLUSTERPLEX_PLEX_CLAIM.
func TestTheClaimCodeComesFromTheEnvironment(t *testing.T) {
	podIdentity(t)
	t.Setenv("CLUSTERPLEX_PLEX_CLAIM", " claim-abc\n")
	c, err := loadConfig(nil)
	require.NoError(t, err)
	assert.Equal(t, "claim-abc", c.Claim)
}

// The GPU pool is found by its pods' label; an empty selector leaves no
// pool, and every video conversion is refused (never run on Plex's node).
func TestTheVideoPoolDefaults(t *testing.T) {
	podIdentity(t)
	c, err := loadConfig(nil)
	require.NoError(t, err)
	assert.Equal(t, "app=plex-video-transcode", c.VideoSelector)
	assert.Equal(t, 50053, c.VideoPort)
	assert.Equal(t, "cluster-plex-video-transcodes", c.VideoLeaseName)
	c, err = loadConfig([]string{"--video-selector="})
	require.NoError(t, err)
	assert.Empty(t, c.VideoSelector)
}

func TestTheCPUPoolFlagsHaveTheirDefaultsAndBounds(t *testing.T) {
	podIdentity(t)
	c, err := loadConfig(nil)
	require.NoError(t, err)
	assert.Equal(t, "", c.VideoCPUSelector, "no CPU pool by default")
	assert.Equal(t, "clustarr-busy", c.VideoCPUWhen)
	assert.Equal(t, "", c.ClustarrWorkLease)
	_, err = loadConfig([]string{"--video-cpu-when=sometimes"})
	require.ErrorContains(t, err, "video-cpu-when")
	_, err = loadConfig([]string{"--clustarr-work-lease=clustarr-intel-work"})
	require.ErrorContains(t, err, "clustarr-work-lease")
	c, err = loadConfig([]string{"--video-cpu-selector=app=plex-video-transcode-cpu", "--video-cpu-when=always", "--clustarr-work-lease=clustarr-system/clustarr-intel-work"})
	require.NoError(t, err)
	assert.Equal(t, "app=plex-video-transcode-cpu", c.VideoCPUSelector)
	assert.Equal(t, "always", c.VideoCPUWhen)
	assert.Equal(t, "clustarr-system/clustarr-intel-work", c.ClustarrWorkLease)
}

// Two names reach the server, one from the LAN and one from the internet
// (talos, 2026-11-03), and Plex advertises every address in the list, in the
// order given, as the comma-separated customConnections Plex itself reads.
func TestEveryExternalURLIsAdvertisedInOrder(t *testing.T) {
	podIdentity(t)
	c, err := loadConfig([]string{
		"--postgres-host", "postgres",
		"--plex-external-url", " https://plex.lan.example.com:443 , https://plex.example.com:443 ",
	})
	require.NoError(t, err)
	assert.Equal(t, "https://plex.lan.example.com:443,https://plex.example.com:443", c.EnforcedPreferences(c.ExternalURL)["customConnections"])
}

func TestConfigRefusesAListWithAnAddressThatIsNotAURL(t *testing.T) {
	// One bad entry fails the clients that happen to try it, so the whole
	// list is refused, naming the entry.
	podIdentity(t)
	_, err := loadConfig([]string{"--postgres-host", "postgres", "--plex-external-url", "https://plex.lan.example.com:443,plex.example.com"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"plex.example.com"`)
}

// TestABuiltCloudGuideIsBuiltInAJobUnlessToldOtherwise: cloudGuideBuild
// defaults to "job", takes "inProcess", refuses anything else, and the
// build Job's pod settings are checked at start.
func TestABuiltCloudGuideIsBuiltInAJobUnlessToldOtherwise(t *testing.T) {
	cl := ClustarrConfig{Namespace: "clustarr-system"}
	load := func(lt map[string]any) (LiveTVConfig, error) {
		v := viper.New()
		v.Set(liveTVKey, lt)
		return loadLiveTV(v, cl)
	}
	lt, err := load(map[string]any{"enabled": true})
	require.NoError(t, err)
	assert.Equal(t, CloudGuideBuildJob, lt.CloudGuideBuild)
	lt, err = load(map[string]any{"enabled": true, "cloudGuideBuild": "inProcess"})
	require.NoError(t, err)
	assert.Equal(t, CloudGuideBuildInProcess, lt.CloudGuideBuild)
	_, err = load(map[string]any{"enabled": true, "cloudGuideBuild": "cron"})
	assert.Error(t, err)
	_, err = load(map[string]any{"enabled": true, "cloudGuideJob": `{"activeDeadlineSeconds":-1}`})
	assert.Error(t, err)
}

// TestXMLTVGuideDefaultsToPMSAndValidates: xmltvGuide defaults to "pms",
// takes "manager", refuses anything else, and "manager" makes the guides
// have one writer and the managers build guides.
func TestXMLTVGuideDefaultsToPMSAndValidates(t *testing.T) {
	cl := ClustarrConfig{Namespace: "clustarr-system"}
	load := func(lt map[string]any) (LiveTVConfig, error) {
		v := viper.New()
		v.Set(liveTVKey, lt)
		return loadLiveTV(v, cl)
	}
	lt, err := load(map[string]any{"enabled": true})
	require.NoError(t, err)
	assert.Equal(t, XMLTVGuidePMS, lt.XMLTVGuide)
	assert.False(t, lt.GuideWriter())
	assert.False(t, lt.BuildsGuides())

	lt, err = load(map[string]any{"enabled": true, "xmltvGuide": "manager"})
	require.NoError(t, err)
	assert.Equal(t, XMLTVGuideManager, lt.XMLTVGuide)
	assert.Equal(t, CloudGuidePMS, lt.CloudGuide)
	assert.True(t, lt.GuideWriter())
	assert.True(t, lt.BuildsGuides())

	lt, err = load(map[string]any{"enabled": true, "cloudGuide": "manager"})
	require.NoError(t, err)
	assert.True(t, lt.GuideWriter())
	assert.True(t, lt.BuildsGuides())

	lt, err = load(map[string]any{"enabled": false, "xmltvGuide": "manager"})
	require.NoError(t, err)
	assert.False(t, lt.GuideWriter())

	_, err = load(map[string]any{"enabled": true, "xmltvGuide": "cron"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "xmltvGuide")
}
