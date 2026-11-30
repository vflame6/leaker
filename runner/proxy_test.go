package runner

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vflame6/leaker/internal/fakeapi"
	"github.com/vflame6/leaker/runner/sources"
)

// testSession returns a session on transport with fast retries.
func testSession(t *testing.T, transport http.RoundTripper) *sources.Session {
	t.Helper()
	session, err := sources.NewSession(sources.SessionOptions{Timeout: 5 * time.Second, UserAgent: "leaker-test", Transport: transport,
		Retry: sources.RetryPolicy{BaseDelay: time.Millisecond}})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

// TestProxyFlag_SourceRequestsUseProxy: with --proxy, the run's session sends
// the request of every source through the proxy.
func TestProxyFlag_SourceRequestsUseProxy(t *testing.T) {
	captureLogs(t)
	captureSummary(t)
	proxy := fakeapi.NewProxy(t)
	r, err := NewRunner(&Options{
		ProviderConfig: writeProviderConfig(t, ""), DBPath: filepath.Join(t.TempDir(), "leaker.db"), NoWriteDB: true,
		Sources: []string{"local"}, Proxy: proxy.URL, NoRateLimit: true, Timeout: 5 * time.Second,
		Output: &bytes.Buffer{}, Type: sources.TypeEmail,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	r.scanSources = []sources.Source{
		&httpSource{fakeSource: fakeSource{name: "a"}}, &httpSource{fakeSource: fakeSource{name: "b"}},
	}

	// The proxy refuses everything, so every source fails.
	if err := searchOne(r, "jane@example.com", io.Discard); err == nil || !strings.Contains(err.Error(), "every source failed") {
		t.Fatalf("err = %v, want every source to fail", err)
	}
	hosts := proxy.Hosts()
	slices.Sort(hosts)
	if want := []string{"a.example.test", "b.example.test"}; !slices.Equal(hosts, want) {
		t.Errorf("proxy saw %v, want %v", hosts, want)
	}
}

func TestNewRunner_InvalidProxyIsConfigError(t *testing.T) {
	captureLogs(t)
	config := writeProviderConfig(t, "")
	_, err := NewRunner(&Options{ProviderConfig: config, Sources: []string{"local"}, Proxy: "127.0.0.1:8080",
		NoWriteDB: true, DBPath: filepath.Join(t.TempDir(), "x.db")})
	var cfgErr *ConfigError
	if !errors.As(err, &cfgErr) {
		t.Fatalf("err = %v, want *ConfigError", err)
	}
}
