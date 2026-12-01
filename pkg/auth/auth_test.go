package auth

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Endgame-Labs/endgame-cli/pkg/endgame"
	"golang.org/x/oauth2"
)

type staticTokenSource struct {
	token *oauth2.Token
}

func (s staticTokenSource) Token() (*oauth2.Token, error) {
	return s.token, nil
}

type recordingRoundTripper struct {
	requests []*http.Request
}

func (r *recordingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	r.requests = append(r.requests, req.Clone(req.Context()))
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`)),
		Request:    req,
	}, nil
}

func TestConfiguredAuthorizationHeaderCannotOverrideOAuth(t *testing.T) {
	recorder := &recordingRoundTripper{}
	httpClient := &http.Client{
		Transport: &authTransport{
			Base: recorder,
			Source: staticTokenSource{token: &oauth2.Token{
				AccessToken: "real",
				TokenType:   "Bearer",
				Expiry:      time.Now().Add(time.Hour),
			}},
		},
	}
	client, err := endgame.NewClient(httpClient, endgame.WithHeaders(map[string]string{
		"Authorization":           "Bearer wrong",
		"X-Endgame-Act-As-Org-Id": "6054",
		"Mcp-Session-Id":          "wrong-session",
		"Content-Type":            "text/plain",
		"Accept":                  "text/plain",
	}))
	if err != nil {
		t.Fatalf("NewClient returned error: %v", err)
	}

	if err := client.Initialize(); err != nil {
		t.Fatalf("Initialize returned error: %v", err)
	}

	req := recorder.requests[0]
	if got := req.Header.Get("Authorization"); got != "Bearer real" {
		t.Fatalf("Authorization = %q, want Bearer real", got)
	}
	if got := req.Header.Get("X-Endgame-Act-As-Org-Id"); got != "6054" {
		t.Fatalf("X-Endgame-Act-As-Org-Id = %q, want 6054", got)
	}
	if got := req.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
}

func useTempHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func syntheticConfig() Config {
	return Config{OAuth: &OAuthConfig{
		ClientID: "client_synthetic",
		TokenURL: "https://login.example.test/oauth2/token",
		Token: OAuthToken{
			AccessToken:  "synthetic-access",
			TokenType:    "Bearer",
			RefreshToken: "synthetic-refresh",
			Expiry:       time.Now().Add(time.Hour).UTC().Truncate(time.Second),
		},
	}}
}

func TestSaveTightensExistingTokenFilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits do not apply on Windows")
	}
	home := useTempHome(t)
	path := filepath.Join(home, configFileName)
	if err := os.WriteFile(path, []byte(`{"oauth":{}}`), 0644); err != nil {
		t.Fatalf("seed token file: %v", err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatalf("chmod seed token file: %v", err)
	}

	if err := Save(syntheticConfig()); err != nil {
		t.Fatalf("Save returned error: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat token file: %v", err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Fatalf("token file mode = %o, want 600", got)
	}

	loaded, err := Load()
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if loaded.OAuth.Token.RefreshToken != "synthetic-refresh" {
		t.Fatalf("loaded refresh token = %q, want synthetic-refresh", loaded.OAuth.Token.RefreshToken)
	}
}

func TestSaveLeavesNoTempFiles(t *testing.T) {
	home := useTempHome(t)

	for i := 0; i < 2; i++ {
		if err := Save(syntheticConfig()); err != nil {
			t.Fatalf("Save #%d returned error: %v", i+1, err)
		}
	}

	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatalf("read home dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != configFileName {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("home dir entries = %v, want only %s", names, configFileName)
	}
}

// fakeAuthServer serves OIDC discovery and the token endpoint in memory. Its
// token response deliberately has no refresh_token. Any other request fails,
// so the test can never reach the network.
type fakeAuthServer struct{}

func (fakeAuthServer) RoundTrip(req *http.Request) (*http.Response, error) {
	var body string
	switch {
	case req.Method == http.MethodGet && req.URL.String() == authServerMetadataURL:
		body = `{"authorization_endpoint":"https://login.example.test/oauth2/authorize","token_endpoint":"https://login.example.test/oauth2/token"}`
	case req.Method == http.MethodPost && req.URL.String() == "https://login.example.test/oauth2/token":
		body = `{"access_token":"synthetic-access","token_type":"Bearer","expires_in":3600}`
	default:
		return nil, fmt.Errorf("unexpected request %s %s", req.Method, req.URL)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func TestBrowserLoginWithoutRefreshTokenSavesNothing(t *testing.T) {
	home := useTempHome(t)

	oldDefaultClient := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: fakeAuthServer{}}
	t.Cleanup(func() { http.DefaultClient = oldDefaultClient })

	// Stand in for the browser: follow the authorization URL straight to the
	// local callback with a synthetic code and the expected state.
	oldOpenBrowser := openBrowser
	openBrowser = func(authURL string) error {
		parsed, err := url.Parse(authURL)
		if err != nil {
			return err
		}
		query := parsed.Query()
		callback := query.Get("redirect_uri") + "?" + url.Values{
			"code":  {"synthetic-code"},
			"state": {query.Get("state")},
		}.Encode()
		go func() {
			loopback := &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second}
			resp, err := loopback.Get(callback)
			if err == nil {
				resp.Body.Close()
			}
		}()
		return nil
	}
	t.Cleanup(func() { openBrowser = oldOpenBrowser })

	err := Login(LoginOptions{Mode: "browser", OpenBrowser: true, CallbackHost: "127.0.0.1"})
	if err == nil {
		t.Fatal("Login succeeded, want an error for the missing refresh token")
	}
	if !strings.Contains(err.Error(), "no refresh token") {
		t.Fatalf("Login error = %q, want the missing refresh token error", err)
	}

	if _, statErr := os.Stat(filepath.Join(home, configFileName)); !os.IsNotExist(statErr) {
		t.Fatalf("token file exists after failed login (stat err = %v), want nothing saved", statErr)
	}
}
