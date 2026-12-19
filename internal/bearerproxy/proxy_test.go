package bearerproxy

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

func TestProxyWithoutBearer(t *testing.T) {
	up, seen, stop := newUpstream(t)
	defer stop()
	h, err := NewHandler([]Site{{Name: "open", Target: up.URL + "/base"}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/open/items", nil)
	req.Header.Set("Authorization", "Bearer guest-supplied-secret")
	req.Header.Set("Proxy-Authorization", "Basic eA==")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || rec.Body.String() != "ok" {
		t.Fatalf("response = %d %q", rec.Code, rec.Body.String())
	}
	got := <-seen
	if got.path != "/base/items" {
		t.Fatalf("path = %q", got.path)
	}
	if got.header.Get("Authorization") != "" {
		t.Fatalf("Authorization が転送された: %q", got.header.Get("Authorization"))
	}
	if got.header.Get("Proxy-Authorization") != "" {
		t.Fatalf("Proxy-Authorization が転送された: %q", got.header.Get("Proxy-Authorization"))
	}

	req = httptest.NewRequest(http.MethodGet, "/open/items", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("Authorization なしの response = %d %q", rec.Code, rec.Body.String())
	}
	<-seen
}

func TestProxyStreamsSSE(t *testing.T) {
	release := make(chan struct{})
	var released bool
	releaseUpstream := func() {
		if !released {
			close(release)
			released = true
		}
	}
	defer releaseUpstream()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "data: first\n\n")
		if fl != nil {
			fl.Flush()
		}
		<-release
		_, _ = fmt.Fprint(w, "data: second\n\n")
		if fl != nil {
			fl.Flush()
		}
	}))
	defer up.Close()
	h, err := NewHandler([]Site{{Name: "open", Target: up.URL}})
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(h)
	defer proxy.Close()

	resp, err := http.Get(proxy.URL + "/open/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status=%d content-type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	rd := bufio.NewReader(resp.Body)
	nextData := func() string {
		ch := make(chan string, 1)
		errc := make(chan error, 1)
		go func() {
			for {
				line, err := rd.ReadString('\n')
				if err != nil {
					errc <- err
					return
				}
				if strings.HasPrefix(line, "data: ") {
					ch <- strings.TrimSpace(line)
					return
				}
			}
		}()
		select {
		case line := <-ch:
			return line
		case err := <-errc:
			t.Fatalf("SSE 読み取り失敗: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatal("SSE イベントが途中でバッファされた")
		}
		return ""
	}
	if got := nextData(); got != "data: first" {
		t.Fatalf("first = %q", got)
	}
	releaseUpstream()
	if got := nextData(); got != "data: second" {
		t.Fatalf("second = %q", got)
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
