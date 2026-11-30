package sources

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vflame6/leaker/internal/fakeapi"
)

func TestRedactSecrets(t *testing.T) {
	cases := map[string]string{
		"https://api.example.test/osint/username?token=SECRET&text=jane":   "https://api.example.test/osint/username?token=REDACTED&text=jane",
		"https://api.example.test/v1/search_api/?query=x&api_key=SECRET&p": "https://api.example.test/v1/search_api/?query=x&api_key=REDACTED&p",
		"https://x.test/?apikey=SECRET":                                    "https://x.test/?apikey=REDACTED",
		"https://x.test/?KEY=SECRET#frag":                                  "https://x.test/?KEY=REDACTED#frag",
		"https://x.test/?monkey=banana&keyword=ok":                         "https://x.test/?monkey=banana&keyword=ok",
		`Get "https://x.test/?a=1&token=S3CR3T": proxy down`:               `Get "https://x.test/?a=1&token=REDACTED": proxy down`,
	}
	for in, want := range cases {
		if got := RedactSecrets(in); got != want {
			t.Errorf("RedactSecrets(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestSessionDo_RedactsKeyOnTransportError(t *testing.T) {
	sentinel := errors.New("proxy down")
	session, err := NewSession(SessionOptions{Timeout: time.Second, Transport: fakeapi.FailingTransport{Err: sentinel}})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet,
		"https://api.example.test/osint/username?token=SECRET_TOKEN_456&text=jane", nil)

	_, err = session.Do(context.Background(), req)
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "SECRET_TOKEN_456") {
		t.Errorf("error leaks the key: %v", err)
	}
	if !strings.Contains(err.Error(), "token=REDACTED") {
		t.Errorf("error should show the redacted parameter: %v", err)
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("redaction must keep the error chain: %v", err)
	}
}

func TestNewSession_InvalidProxy(t *testing.T) {
	for _, proxy := range []string{"127.0.0.1:8080", "ftp://proxy.test:21", "http://", "http://user:hunter2@"} {
		_, err := NewSession(SessionOptions{Proxy: proxy})
		if err == nil {
			t.Errorf("NewSession(proxy %q) should fail", proxy)
			continue
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("proxy error leaks the password: %v", err)
		}
	}
}

func TestNewSession_ProxyFlagRoutesRequests(t *testing.T) {
	proxy := fakeapi.NewProxy(t)
	session, err := NewSession(SessionOptions{Timeout: 5 * time.Second, Proxy: proxy.URL})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.example.test/search", nil)
	if _, err := session.Do(context.Background(), req); err == nil {
		t.Error("the fake proxy refuses requests, expected an error")
	}
	if got := proxy.Hosts(); len(got) != 1 || got[0] != "api.example.test" {
		t.Errorf("proxy saw %v, want [api.example.test]", got)
	}
}

func TestNewSession_DefaultsToEnvironmentProxy(t *testing.T) {
	session, err := NewSession(SessionOptions{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	custom, ok := session.client.Transport.(*CustomTransport)
	if !ok {
		t.Fatalf("transport is %T, want *CustomTransport", session.client.Transport)
	}
	tr, ok := custom.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("inner transport is %T, want *http.Transport", custom.Transport)
	}
	if tr.Proxy == nil || reflect.ValueOf(tr.Proxy).Pointer() != reflect.ValueOf(http.ProxyFromEnvironment).Pointer() {
		t.Error("without --proxy the session must use http.ProxyFromEnvironment")
	}
}

// TestSources_EveryRequestGoesThroughSessionDo: Session.Do is the one place
// that applies --proxy and keeps keys out of errors and logs, so no source
// may bypass it. It reads the code only and sends nothing.
func TestSources_EveryRequestGoesThroughSessionDo(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "session.go" {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, bypass := range []string{"Client.Do(", "client.Do(", "http.DefaultClient", "http.Get(", "http.Post(", "http.Client{"} {
			if strings.Contains(string(data), bypass) {
				t.Errorf("%s sends requests with %s; use session.Do", f, bypass)
			}
		}
	}
}

// TestNewSession_IdleConnectionsTimeOut: connections are kept alive, so idle
// ones are closed after 90s, like Go's default transport, before a server
// does it under a request.
func TestNewSession_IdleConnectionsTimeOut(t *testing.T) {
	session, err := NewSession(SessionOptions{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	tr := session.client.Transport.(*CustomTransport).Transport.(*http.Transport)
	if tr.IdleConnTimeout != 90*time.Second {
		t.Errorf("IdleConnTimeout = %v, want 90s", tr.IdleConnTimeout)
	}
}
