package agent

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseServerURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		raw      string
		expected string
	}{
		{name: "https", raw: "https://kaze.example.com", expected: "https://kaze.example.com"},
		{name: "with a port", raw: "https://kaze.example.com:8443", expected: "https://kaze.example.com:8443"},
		{name: "trailing slash and spaces", raw: "  https://kaze.example.com/ ", expected: "https://kaze.example.com"},
		{name: "http on this machine", raw: "http://localhost:8080", expected: "http://localhost:8080"},
		{name: "http on loopback", raw: "http://127.0.0.1:8080", expected: "http://127.0.0.1:8080"},
		{name: "http on ipv6 loopback", raw: "http://[::1]:8080", expected: "http://[::1]:8080"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			parsed, err := parseServerURL(test.raw)
			require.NoError(t, err)
			assert.Equal(t, test.expected, parsed.String())
		})
	}
}

// The agent sends its credential to this address. Anything that could send
// it in the clear, or somewhere unexpected, is refused.
func TestParseServerURL_Invalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "no scheme", raw: "kaze.example.com"},
		{name: "plain http to another machine", raw: "http://kaze.example.com"},
		{name: "plain http to a private address", raw: "http://10.0.0.5:8080"},
		{name: "a name that only starts like localhost", raw: "http://localhost.example.com"},
		{name: "websocket scheme", raw: "wss://kaze.example.com"},
		{name: "with a path", raw: "https://kaze.example.com/api/v1"},
		{name: "with a query", raw: "https://kaze.example.com?x=1"},
		{name: "with a login", raw: "https://user:secret-in-url@kaze.example.com"},
		{name: "not a url", raw: "https://kaze example com"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := parseServerURL(test.raw)
			require.ErrorIs(t, err, ErrInvalidConfig)
			assert.NotContains(t, err.Error(), "secret-in-url", "the message must not repeat what was typed")
		})
	}
}

func TestConfig_DockerAddress(t *testing.T) {
	t.Parallel()

	network, address, err := Config{}.dockerAddress()
	require.NoError(t, err)
	assert.Equal(t, "unix", network)
	assert.Equal(t, "/var/run/docker.sock", address)

	network, address, err = Config{DockerHost: "tcp://127.0.0.1:2375"}.dockerAddress()
	require.NoError(t, err)
	assert.Equal(t, "tcp", network)
	assert.Equal(t, "127.0.0.1:2375", address)

	for _, host := range []string{"/var/run/docker.sock", "unix://", "ssh://root@host", "npipe:////./pipe/docker_engine"} {
		_, _, err := Config{DockerHost: host}.dockerAddress()
		require.ErrorIs(t, err, ErrInvalidConfig, host)
	}
}

func TestConfig_SaveAndLoad(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "etc", "kaze", "agent.json")
	cfg := Config{
		ServerURL:  "https://kaze.example.com",
		ServerID:   uuid.New(),
		Credential: testCredential,
		DockerHost: "tcp://127.0.0.1:2375",
	}

	require.NoError(t, cfg.save(path))

	// security: the file holds the credential, so only its owner may read
	// it, and the directory it is in is closed to others as well.
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	directory, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), directory.Mode().Perm())

	loaded, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, cfg, loaded)

	// Saving again replaces the file and leaves no temporary file behind.
	cfg.Credential = "another-credential"
	require.NoError(t, cfg.save(path))

	loaded, err = LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, "another-credential", loaded.Credential)

	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

func TestLoadConfig_Invalid(t *testing.T) {
	t.Parallel()

	write := func(t *testing.T, content string, mode os.FileMode) string {
		t.Helper()

		path := filepath.Join(t.TempDir(), "agent.json")
		require.NoError(t, os.WriteFile(path, []byte(content), mode))
		// WriteFile is subject to the umask; make the mode exact.
		require.NoError(t, os.Chmod(path, mode))

		return path
	}

	valid, err := json.Marshal(Config{ServerURL: "https://kaze.example.com", ServerID: uuid.New(), Credential: testCredential})
	require.NoError(t, err)

	t.Run("no file", func(t *testing.T) {
		t.Parallel()

		_, err := LoadConfig(filepath.Join(t.TempDir(), "agent.json"))
		require.ErrorIs(t, err, ErrNotEnrolled)
	})

	t.Run("readable by others", func(t *testing.T) {
		t.Parallel()

		for _, mode := range []os.FileMode{0o644, 0o640, 0o604, 0o660} {
			_, err := LoadConfig(write(t, string(valid), mode))
			require.ErrorIs(t, err, ErrInvalidConfig, mode)
			assert.Contains(t, err.Error(), "chmod 600")
		}
	})

	t.Run("not json", func(t *testing.T) {
		t.Parallel()

		_, err := LoadConfig(write(t, `{"credential": "`+testCredential+`", oops`, 0o600))
		require.ErrorIs(t, err, ErrInvalidConfig)
		assert.NotContains(t, err.Error(), testCredential, "a broken file must not be quoted in the error")
	})

	t.Run("missing fields", func(t *testing.T) {
		t.Parallel()

		_, err := LoadConfig(write(t, `{"server_url": "https://kaze.example.com"}`, 0o600))
		require.ErrorIs(t, err, ErrInvalidConfig)
	})

	t.Run("valid", func(t *testing.T) {
		t.Parallel()

		_, err := LoadConfig(write(t, string(valid), 0o600))
		require.NoError(t, err)
	})
}

func TestParseOSRelease(t *testing.T) {
	t.Parallel()

	ubuntu := "NAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\nPRETTY_NAME=\"Ubuntu 24.04.1 LTS\"\nID=ubuntu\n"

	assert.Equal(t, "Ubuntu 24.04.1 LTS", parseOSRelease([]byte(ubuntu)))
	assert.Equal(t, "Alpine Linux v3.21", parseOSRelease([]byte("PRETTY_NAME='Alpine Linux v3.21'\n")))
	assert.Equal(t, "Plain", parseOSRelease([]byte("  PRETTY_NAME=Plain  \n")))
	assert.Empty(t, parseOSRelease([]byte("NAME=Nameless\n")))
	assert.Empty(t, parseOSRelease(nil))

	facts := readHostFacts()
	assert.NotEmpty(t, facts.arch)
	assert.NotEmpty(t, facts.os)
}

// enrollServer is a Kaze that answers enrollment requests.
type enrollServer struct {
	server   *httptest.Server
	requests atomic.Int64
	// last is the body of the last request.
	last atomic.Pointer[enrollRequest]
}

func newEnrollServer(t *testing.T, handler func(w http.ResponseWriter, request enrollRequest)) *enrollServer {
	t.Helper()

	fake := &enrollServer{}

	mux := http.NewServeMux()
	mux.HandleFunc("POST "+enrollPath, func(w http.ResponseWriter, r *http.Request) {
		fake.requests.Add(1)

		var request enrollRequest

		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		fake.last.Store(&request)

		handler(w, request)
	})

	fake.server = httptest.NewServer(mux)
	t.Cleanup(fake.server.Close)

	return fake
}

func TestEnroll(t *testing.T) {
	t.Parallel()

	serverID := uuid.New()

	kaze := newEnrollServer(t, func(w http.ResponseWriter, _ enrollRequest) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		assert.NoError(t, json.NewEncoder(w).Encode(enrollAnswer{
			ServerID:   serverID,
			ServerName: "web-1",
			Credential: testCredential,
		}))
	})

	path := filepath.Join(t.TempDir(), "agent.json")
	params := EnrollParams{
		ServerURL:  kaze.server.URL + "/",
		Token:      "the-enrollment-token",
		ConfigPath: path,
		DockerHost: "tcp://127.0.0.1:2375",
		Version:    testVersion,
	}

	enrolled, err := Enroll(t.Context(), params)
	require.NoError(t, err)
	assert.Equal(t, Enrolled{ServerID: serverID, ServerName: "web-1", ConfigPath: path}, enrolled)

	// Kaze got the token and what the machine says about itself.
	sent := kaze.last.Load()
	assert.Equal(t, "the-enrollment-token", sent.Token)
	assert.Equal(t, testVersion, sent.AgentVersion)
	assert.NotEmpty(t, sent.Arch)

	// The config file is ready for the agent, and holds no token.
	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, Config{
		ServerURL:  kaze.server.URL,
		ServerID:   serverID,
		Credential: testCredential,
		DockerHost: "tcp://127.0.0.1:2375",
	}, cfg)

	raw, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "the-enrollment-token")

	// A server that is enrolled is not enrolled again by accident, and the
	// new token is not spent on the attempt.
	_, err = Enroll(t.Context(), params)
	require.ErrorIs(t, err, ErrAlreadyEnrolled)
	assert.Equal(t, int64(1), kaze.requests.Load())

	params.Force = true

	_, err = Enroll(t.Context(), params)
	require.NoError(t, err)
	assert.Equal(t, int64(2), kaze.requests.Load())
}

func TestEnroll_Refused(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		status   int
		body     string
		expected string
	}{
		{
			name:     "kaze explains",
			status:   http.StatusUnauthorized,
			body:     `{"type":"about:blank","title":"Unauthorized","status":401,"detail":"This enrollment token is not valid or has expired."}`,
			expected: "agent: kaze refused: This enrollment token is not valid or has expired.",
		},
		{
			name:     "a proxy's error page",
			status:   http.StatusBadGateway,
			body:     "<html>502 Bad Gateway</html>",
			expected: "agent: kaze answered 502 Bad Gateway",
		},
		{
			name:     "success status with a body that is not json",
			status:   http.StatusCreated,
			body:     "credential=" + testCredential,
			expected: "agent: kaze sent an answer that is not valid json",
		},
		{
			name:     "an answer without a credential",
			status:   http.StatusCreated,
			body:     `{"server_id":"` + uuid.NewString() + `","server_name":"web-1"}`,
			expected: "credential is missing",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			kaze := newEnrollServer(t, func(w http.ResponseWriter, _ enrollRequest) {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			})

			path := filepath.Join(t.TempDir(), "agent.json")

			_, err := Enroll(t.Context(), EnrollParams{ServerURL: kaze.server.URL, Token: "a-token", ConfigPath: path})
			require.Error(t, err)
			assert.Contains(t, err.Error(), test.expected)
			assert.NotContains(t, err.Error(), testCredential)

			// Nothing was written: the server is not half enrolled.
			_, statErr := os.Stat(path)
			require.ErrorIs(t, statErr, os.ErrNotExist)
		})
	}
}

func TestEnroll_InvalidInput(t *testing.T) {
	t.Parallel()

	kaze := newEnrollServer(t, func(w http.ResponseWriter, _ enrollRequest) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	path := filepath.Join(t.TempDir(), "agent.json")

	tests := []struct {
		name   string
		params EnrollParams
	}{
		{name: "no token", params: EnrollParams{ServerURL: kaze.server.URL, ConfigPath: path}},
		{name: "plain http to another machine", params: EnrollParams{ServerURL: "http://kaze.example.com", Token: "t", ConfigPath: path}},
		{
			name:   "bad docker host",
			params: EnrollParams{ServerURL: kaze.server.URL, Token: "t", ConfigPath: path, DockerHost: "docker.sock"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := Enroll(t.Context(), test.params)
			require.ErrorIs(t, err, ErrInvalidConfig)
		})
	}

	// Bad input is caught before the token is sent anywhere.
	assert.Zero(t, kaze.requests.Load())
}

// A redirect could carry the token to another address, so none is followed.
func TestEnroll_DoesNotFollowRedirects(t *testing.T) {
	t.Parallel()

	var elsewhere atomic.Int64

	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	t.Cleanup(other.Close)

	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+enrollPath, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirecting.Close)

	_, err := Enroll(t.Context(), EnrollParams{
		ServerURL:  redirecting.URL,
		Token:      "a-token",
		ConfigPath: filepath.Join(t.TempDir(), "agent.json"),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "307")
	assert.Zero(t, elsewhere.Load())
}

func TestInstall(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	configPath := filepath.Join(directory, "agent.json")
	unitPath := filepath.Join(directory, "kaze-agent.service")

	cfg := Config{ServerURL: "https://kaze.example.com", ServerID: uuid.New(), Credential: testCredential}
	require.NoError(t, cfg.save(configPath))

	var commands []string

	params := InstallParams{
		BinaryPath:  "/usr/local/bin/kaze",
		ConfigPath:  configPath,
		UnitPath:    unitPath,
		ShouldStart: true,
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			commands = append(commands, name+" "+strings.Join(args, " "))

			return nil, nil
		},
	}

	require.NoError(t, Install(t.Context(), params))

	unit, err := fs.ReadFile(os.DirFS(filepath.Dir(unitPath)), filepath.Base(unitPath))
	require.NoError(t, err)
	assert.Contains(t, string(unit), "ExecStart=/usr/local/bin/kaze agent run --config "+configPath+"\n")
	assert.Contains(t, string(unit), "Restart=always")
	assert.Contains(t, string(unit), "WantedBy=multi-user.target")
	assert.NotContains(t, string(unit), testCredential, "the unit file is readable by everyone")

	assert.Equal(t, []string{
		"systemctl daemon-reload",
		"systemctl enable kaze-agent.service",
		"systemctl restart kaze-agent.service",
	}, commands)

	// Only writing the unit touches systemd not at all.
	commands = nil
	params.ShouldStart = false

	require.NoError(t, Install(t.Context(), params))
	assert.Empty(t, commands)
}

func TestInstall_Errors(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	configPath := filepath.Join(directory, "agent.json")
	unitPath := filepath.Join(directory, "kaze-agent.service")

	valid := InstallParams{BinaryPath: "/usr/local/bin/kaze", ConfigPath: configPath, UnitPath: unitPath}

	// Not enrolled yet: a service would only fail in a loop.
	require.ErrorIs(t, Install(t.Context(), valid), ErrNotEnrolled)

	_, err := os.Stat(unitPath)
	require.ErrorIs(t, err, os.ErrNotExist)

	cfg := Config{ServerURL: "https://kaze.example.com", ServerID: uuid.New(), Credential: testCredential}
	require.NoError(t, cfg.save(configPath))

	// security: paths go into the unit file as they are, so anything that
	// could add a second command or another option is refused.
	badPaths := []string{
		"relative/kaze",
		"/usr/local/bin/kaze agent run; rm -rf /",
		"/usr/local/bin/ka ze",
		"/usr/local/bin/kaze\nExecStartPost=/bin/sh",
		"/usr/local/bin/$(id)",
		`/usr/local/bin/"kaze"`,
		"",
	}

	for _, bad := range badPaths {
		params := valid
		params.BinaryPath = bad

		require.ErrorIs(t, Install(t.Context(), params), ErrInvalidConfig, "%q", bad)
	}

	// A systemctl that fails is reported with what it printed.
	params := valid
	params.ShouldStart = true
	params.Run = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("Failed to connect to bus: No such file or directory\n"), os.ErrPermission
	}

	err = Install(t.Context(), params)
	require.ErrorIs(t, err, os.ErrPermission)
	assert.Contains(t, err.Error(), "systemctl daemon-reload")
	assert.Contains(t, err.Error(), "Failed to connect to bus")
}

func TestExecutablePath(t *testing.T) {
	t.Parallel()

	path, err := ExecutablePath()
	require.NoError(t, err)
	assert.True(t, filepath.IsAbs(path))
}

func TestRefusedError(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "agent: kaze answered 503 Service Unavailable", (&RefusedError{Status: http.StatusServiceUnavailable}).Error())
	assert.Equal(t, "agent: kaze refused: No.", (&RefusedError{Status: http.StatusForbidden, Detail: "No."}).Error())

	refused := refusal(http.StatusBadRequest, []byte(`{"detail":"The name is taken."}`))
	assert.Equal(t, http.StatusBadRequest, refused.Status)
	assert.Equal(t, "The name is taken.", refused.Detail)
	assert.Empty(t, refusal(http.StatusBadGateway, []byte("<html>")).Detail)
}
