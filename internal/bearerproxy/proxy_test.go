package bearerproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type seenRequest struct {
	method string
	path   string
	query  string
	host   string
	header http.Header
	body   string
}

func newUpstream(t *testing.T) (*httptest.Server, <-chan seenRequest, func()) {
	t.Helper()
	ch := make(chan seenRequest, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ch <- seenRequest{
			method: r.Method,
			path:   r.URL.Path,
			query:  r.URL.RawQuery,
			host:   r.Host,
			header: r.Header.Clone(),
			body:   string(b),
		}
		w.Header().Set("X-Upstream", "yes")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("ok"))
	}))
	return srv, ch, srv.Close
}

func TestProxyRewritesAuthorizationAndForwards(t *testing.T) {
	up, seen, stop := newUpstream(t)
	defer stop()

	h, err := NewHandler([]Site{{Name: "example", Target: up.URL + "/base", Bearer: "real-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/example/v1/items?q=1", strings.NewReader("payload"))
	req.Host = "evil.example"
	req.Header.Set("Authorization", Placeholder)
	req.Header.Set("Proxy-Authorization", "Basic eA==")
	req.Header.Set("X-Custom", "yes")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated || rec.Body.String() != "ok" || rec.Header().Get("X-Upstream") != "yes" {
		t.Fatalf("response = %d %q headers=%v", rec.Code, rec.Body.String(), rec.Header())
	}
	got := <-seen
	if got.method != http.MethodPost || got.path != "/base/v1/items" || got.query != "q=1" {
		t.Fatalf("upstream request = %+v", got)
	}
	if got.body != "payload" {
		t.Fatalf("body = %q", got.body)
	}
	if got.header.Get("Authorization") != "Bearer real-secret" {
		t.Fatalf("Authorization = %q", got.header.Get("Authorization"))
	}
	if got.header.Get("Proxy-Authorization") != "" {
		t.Fatalf("Proxy-Authorization が転送された: %q", got.header.Get("Proxy-Authorization"))
	}
	if got.header.Get("X-Custom") != "yes" {
		t.Fatalf("X-Custom = %q", got.header.Get("X-Custom"))
	}
	if got.host != strings.TrimPrefix(up.URL, "http://") {
		t.Fatalf("Host = %q (want %s)", got.host, up.URL)
	}
}

func TestProxyRejectsBadAuthorization(t *testing.T) {
	up, seen, stop := newUpstream(t)
	defer stop()
	h, err := NewHandler([]Site{{Name: "example", Target: up.URL, Bearer: "real-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	cases := []func(*http.Request){
		func(r *http.Request) {},
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer wrong") },
		func(r *http.Request) { r.Header.Set("Authorization", "Basic REPLACE_HERE") },
		func(r *http.Request) {
			r.Header.Set("Authorization", Placeholder)
			r.Header.Add("Authorization", Placeholder)
		},
	}
	for i, mod := range cases {
		req := httptest.NewRequest(http.MethodGet, "/example/x", nil)
		mod(req)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("case %d: status = %d", i, rec.Code)
		}
	}
	select {
	case got := <-seen:
		t.Fatalf("上流へ転送された: %+v", got)
	default:
	}
}

func TestProxyWhitelistAndPathChecks(t *testing.T) {
	up, seen, stop := newUpstream(t)
	defer stop()
	h, err := NewHandler([]Site{{Name: "example", Target: up.URL + "/base", Bearer: "real-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	badPaths := []string{
		"/unknown/x",
		"/example/../admin",
		"/example/a/../b",
		"/example/./x",
		"/example/%2e%2e/admin",
	}
	for _, p := range badPaths {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("Authorization", Placeholder)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK || rec.Code == http.StatusCreated {
			t.Errorf("%s: 転送された status=%d", p, rec.Code)
		}
	}

	// 絶対 URL 形式のリクエストは受け付けない。
	req := httptest.NewRequest(http.MethodGet, "/example/x", nil)
	req.Header.Set("Authorization", Placeholder)
	req.URL.Scheme = "http"
	req.URL.Host = "evil.example"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("absolute URL status = %d", rec.Code)
	}

	select {
	case got := <-seen:
		t.Fatalf("上流へ転送された: %+v", got)
	default:
	}
}

func TestProxyRejectsConnect(t *testing.T) {
	up, _, stop := newUpstream(t)
	defer stop()
	h, err := NewHandler([]Site{{Name: "example", Target: up.URL, Bearer: "real-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodConnect, "/example/x", nil)
	req.Header.Set("Authorization", Placeholder)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("CONNECT status = %d", rec.Code)
	}
}

func TestProxyVerifiesUpstreamTLS(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("should not reach"))
	}))
	defer up.Close()
	h, err := NewHandler([]Site{{Name: "example", Target: up.URL, Bearer: "real-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/example/x", nil)
	req.Header.Set("Authorization", Placeholder)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("self-signed upstream status = %d body=%q", rec.Code, rec.Body.String())
	}
}

func TestProxyUpstreamErrorDoesNotLeakBearer(t *testing.T) {
	h, err := NewHandler([]Site{{Name: "example", Target: "http://127.0.0.1:1", Bearer: "very-secret-token"}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/example/x", nil)
	req.Header.Set("Authorization", Placeholder)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "very-secret-token") {
		t.Fatalf("レスポンスに bearer が漏れた: %q", rec.Body.String())
	}
}

func TestNewHandlerValidation(t *testing.T) {
	bad := [][]Site{
		{{Name: "a/b", Target: "https://api.example.com", Bearer: "x"}},
		{{Name: "a", Target: "https://api.example.com", Bearer: ""}},
		{{Name: "a", Target: "ftp://api.example.com", Bearer: "x"}},
		{{Name: "a", Target: "https://u:p@api.example.com", Bearer: "x"}},
		{{Name: "a", Target: "https://api.example.com/?x=1", Bearer: "x"}},
		{{Name: "a", Target: "https://api.example.com", Bearer: "x"}, {Name: "a", Target: "https://api.example.com", Bearer: "y"}},
	}
	for i, sites := range bad {
		if _, err := NewHandler(sites); err == nil {
			t.Errorf("case %d: エラーを期待した", i)
		}
	}
}
