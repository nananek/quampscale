// Package bearerproxy は guest から vsock 経由で受け取った HTTP リクエストの
// Authorization: Bearer REPLACE_HERE を、ホスト側にだけある実 bearer に差し替えて
// conf.yml で許可されたサイトへ転送する。
package bearerproxy

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Placeholder は guest 側 (Muse) が送る Authorization ヘッダの値。
const Placeholder = "Bearer REPLACE_HERE"

// GuestListenPort は guest 内の loopback TCP ブリッジが待ち受けるポート。
const GuestListenPort = 18080

// Site は転送を許可する上流サイト 1 件。
type Site struct {
	Name   string
	Target string
	Bearer string
}

type route struct {
	site  Site
	proxy *httputil.ReverseProxy
}

type handler struct {
	routes map[string]*route
}

// NewHandler は設定されたサイトだけへ転送する HTTP ハンドラを返す。
func NewHandler(sites []Site) (http.Handler, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	return newHandler(sites, tr)
}

func newHandler(sites []Site, rt http.RoundTripper) (http.Handler, error) {
	h := &handler{routes: make(map[string]*route, len(sites))}
	for _, s := range sites {
		if s.Name == "" || strings.ContainsAny(s.Name, "/?#") || s.Name == "." || s.Name == ".." {
			return nil, fmt.Errorf("bearer proxy name が不正: %q", s.Name)
		}
		if _, ok := h.routes[s.Name]; ok {
			return nil, fmt.Errorf("bearer proxy name が重複: %q", s.Name)
		}
		if s.Bearer == "" {
			return nil, fmt.Errorf("bearer proxy %q の bearer が空", s.Name)
		}
		target, err := url.Parse(s.Target)
		if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" || target.User != nil || target.RawQuery != "" || target.Fragment != "" {
			return nil, fmt.Errorf("bearer proxy %q の target が不正", s.Name)
		}
		site := s
		base := *target
		rp := &httputil.ReverseProxy{
			Transport: rt,
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(&base)
				pr.Out.Host = base.Host
				pr.Out.Header.Del("Authorization")
				pr.Out.Header.Set("Authorization", "Bearer "+site.Bearer)
				pr.Out.Header.Del("Proxy-Authorization")
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				http.Error(w, "upstream error", http.StatusBadGateway)
			},
			ErrorLog: log.New(io.Discard, "", 0),
		}
		h.routes[s.Name] = &route{site: site, proxy: rp}
	}
	return h, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// フォワードプロキシとして任意の絶対 URL を受け付けない。
	if r.URL.IsAbs() || r.URL.Host != "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	auth := r.Header.Values("Authorization")
	if len(auth) != 1 || auth[0] != Placeholder {
		http.Error(w, "Authorization must be Bearer REPLACE_HERE", http.StatusUnauthorized)
		return
	}
	name, rest, ok := splitRoute(r.URL.Path)
	if !ok || !validRestPath(rest) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	rt, ok := h.routes[name]
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	req := r.Clone(r.Context())
	req.URL.Path = rest
	req.URL.RawPath = escapedRest(r.URL.EscapedPath(), name)
	rt.proxy.ServeHTTP(w, req)
}

func splitRoute(p string) (name, rest string, ok bool) {
	if !strings.HasPrefix(p, "/") {
		return "", "", false
	}
	s := strings.TrimPrefix(p, "/")
	if s == "" {
		return "", "", false
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		name, rest = s[:i], s[i:]
	} else {
		name, rest = s, "/"
	}
	if name == "" || rest == "" {
		return "", "", false
	}
	return name, rest, true
}

func validRestPath(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." {
			return false
		}
	}
	return true
}

func escapedRest(escaped, name string) string {
	prefix := "/" + name
	if escaped == prefix {
		return "/"
	}
	if strings.HasPrefix(escaped, prefix+"/") {
		return escaped[len(prefix):]
	}
	return ""
}

// Server は vsock 上で動作する bearer プロキシ。
type Server struct {
	httpServer *http.Server
	listener   interface {
		Close() error
	}
	port uint32
	once sync.Once
}

// Start は vsock の空きポートで待ち受け、割り当てられたポート番号を返す。
// expectedGuestCID が 0 でなければ、そのゲスト CID 以外からの接続を拒否する。
func Start(sites []Site, expectedGuestCID uint32) (*Server, error) {
	h, err := NewHandler(sites)
	if err != nil {
		return nil, err
	}
	ln, port, err := listenVSock(expectedGuestCID)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	s := &Server{httpServer: srv, listener: ln, port: port}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("bearerproxy: vsock serve が停止した: %v", err)
		}
	}()
	return s, nil
}

// Port は guest から接続する vsock ポート番号を返す。
func (s *Server) Port() uint32 {
	return s.port
}

// Close は vsock リスナと接続を閉じる。
func (s *Server) Close() error {
	var err error
	s.once.Do(func() {
		err = s.httpServer.Close()
		if s.listener != nil {
			_ = s.listener.Close()
		}
	})
	return err
}
