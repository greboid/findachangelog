package findachangelog

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestNew(t *testing.T) {
	r, err := New()
	if err != nil || r.httpClient() != http.DefaultClient || r.disableHTTP {
		t.Fatalf("default resolver: %v, %v", r, err)
	}
	log := slog.New(slog.DiscardHandler)
	cache := memCache{}
	r, err = New(WithCache(cache), WithLogger(log), WithTimeout(5*time.Second),
		WithGitCommand(missingGit), WithHTTPClient(notFoundClient), WithHTTPTimeout(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if r.Log != log || r.Timeout != 5*time.Second || r.httpClient().Timeout != time.Second || notFoundClient.Timeout != 0 {
		t.Fatal("resolver options not applied independently of the supplied client")
	}
	_, err = r.GoModule(t.Context(), "github.com/o/r", "", "v1.0.0")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("git command override: %v", err)
	}
	_, err = r.GoModule(t.Context(), "example.org/pkg", "", "v1.0.0")
	if err != nil || len(cache) == 0 {
		t.Fatalf("cache option: %v, %v", cache, err)
	}
}

func TestOptionCredentials(t *testing.T) {
	r, err := New(WithForgejo("git.example.com:8443", "forgejo"), WithGitHubToken("github"),
		WithUserAgent("mybot/1.0"), WithAuthRequest(func(req *http.Request) { req.Header.Set("X-Custom", "yes") }))
	if err != nil {
		t.Fatal(err)
	}
	for raw, want := range map[string]string{
		"https://git.example.com:8443/":     "token forgejo",
		"http://git.example.com:8443/":      "",
		"https://git.example.com/":          "",
		"https://sub.git.example.com:8443/": "",
		"https://api.github.com/":           "Bearer github",
		"https://github.com/":               "",
	} {
		req := httptest.NewRequest(http.MethodGet, raw, nil)
		r.authorise(req)
		if got := req.Header.Get("Authorization"); got != want || req.UserAgent() != "mybot/1.0" || req.Header.Get("X-Custom") != "yes" {
			t.Errorf("unexpected headers for %s: %v", raw, req.Header)
		}
	}
}

func TestTrustedCAAndUserAgent(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.UserAgent() != "mybot/1.0" {
			t.Errorf("user agent = %q", req.UserAgent())
		}
		if req.URL.Query().Get("go-get") == "1" {
			if req.Header.Get("Authorization") != "" {
				t.Error("unexpected credential on metadata request")
			}
			fmt.Fprintf(w, `<meta name="go-import" content="%s/m git https://%s/o/r">`, req.Host, req.Host)
			return
		}
		if req.Header.Get("Authorization") != "token secret" {
			t.Error("missing Forgejo token")
		}
		if req.URL.Path != "/notes" {
			http.Redirect(w, req, "/notes", http.StatusFound)
			return
		}
		fmt.Fprint(w, `{"body":"Fixed a bug"}`)
	}))
	defer srv.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	roots := x509.NewCertPool()
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
	client := &http.Client{Transport: transport}
	host := strings.TrimPrefix(srv.URL, "https://")
	r, err := New(WithTrustedCA(cert), WithHTTPTimeout(5*time.Second), WithHTTPClient(client),
		WithForgejo(host, "secret"), WithUserAgent("mybot/1.0"), WithGitCommand(missingGit))
	if err != nil {
		t.Fatal(err)
	}
	defer r.HTTPClient.CloseIdleConnections()
	if client.Timeout != 0 || client.Transport != transport || !roots.Equal(x509.NewCertPool()) || r.HTTPClient.Timeout != 5*time.Second {
		t.Fatal("options modified the original client or were lost when WithHTTPClient was applied last")
	}
	root, err := r.fetchGoImport(t.Context(), host+"/m")
	if err != nil || root != srv.URL+"/o/r" {
		t.Fatalf("metadata = %q, %v", root, err)
	}
	got, err := r.Repository(t.Context(), host+"/o/r", "", "v1.0.0")
	if !errors.Is(err, os.ErrNotExist) || got.Content != "Fixed a bug" {
		t.Fatalf("release = %+v, %v", got, err)
	}
}

func TestProxy(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Host != "forge.invalid" {
			t.Errorf("proxy request = %s", req.URL)
		}
		fmt.Fprint(w, `{"body":"Fixed via proxy"}`)
	}))
	defer proxy.Close()
	r, err := New(WithProxy(proxy.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer r.HTTPClient.CloseIdleConnections()
	if r.HTTPClient == http.DefaultClient || r.HTTPClient.Transport == http.DefaultTransport {
		t.Fatal("expected isolated client and transport")
	}
	got, err := r.releaseNotes(t.Context(), &repo{forge: ForgeGitea, web: "http://forge.invalid/o/r"}, "v1")
	if err != nil || got != "Fixed via proxy" {
		t.Fatalf("proxied lookup = %q, %v", got, err)
	}
}

func TestWithoutHTTP(t *testing.T) {
	cache := memCache{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Has("go-get") {
			t.Error("unexpected go-import request")
		}
		fmt.Fprint(w, `{"body":"Notes from HTTP"}`)
	}))
	defer srv.Close()
	opts := []Option{WithCache(cache), WithHTTPClient(srv.Client())}
	r, err := New(append(opts, WithoutHTTP())...)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.GoModule(t.Context(), strings.TrimPrefix(srv.URL, "https://")+"/m", "", "v1")
	if err != nil || got.Source != SourceFallback || len(cache) != 0 {
		t.Fatalf("vanity lookup = %+v, %v", got, err)
	}
	r.pinned = &repo{git: newUpstream(t), web: srv.URL + "/o/r", forge: ForgeGitea}
	got, err = r.Repository(t.Context(), "example.org/o/r", "", "v1.2.0")
	if err != nil || got.Source != SourceFile {
		t.Fatalf("git only = %+v, %v", got, err)
	}
	both, err := New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	both.pinned = r.pinned
	got, err = both.Repository(t.Context(), "example.org/o/r", "", "v1.2.0")
	if err != nil || got.Source != SourceRelease {
		t.Fatalf("shared cache masked release = %+v, %v", got, err)
	}
}

func TestInvalidOptions(t *testing.T) {
	for _, opts := range [][]Option{
		{nil}, {WithTimeout(-1)}, {WithHTTPTimeout(-1)},
		{WithUserAgent("agent\r\nX-Header: value")},
		{WithForgejo("https://git.example.org", "secret")},
		{WithForgejo("", "secret")},
		{WithProxy("missing-scheme")}, {WithProxy("ftp://proxy.example.org")},
		{WithTrustedCA([]byte("invalid"))},
		{WithProxy("https://proxy.example.org"), WithHTTPClient(notFoundClient)},
	} {
		if r, err := New(opts...); err == nil || r != nil {
			t.Errorf("invalid options returned %v, %v", r, err)
		}
	}
}
