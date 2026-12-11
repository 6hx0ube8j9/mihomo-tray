package webui

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"mihomo-tray/internal/domain"
)

const (
	relayUpstreamDialTimeout = 3 * time.Second
	relayDirectDialTimeout   = 10 * time.Second
	relayDirectReadTimeout   = 15 * time.Second
)

var hopByHopHeaders = []string{
	"Connection",
	"Proxy-Connection",
	"Proxy-Authorization",
	"Keep-Alive",
	"Te",
	"Trailers",
	"Transfer-Encoding",
	"Upgrade",
}

type proxyRelay struct {
	portProvider    func() string
	directDialer    *net.Dialer
	directTransport *http.Transport

	mu   sync.Mutex
	ln   net.Listener
	port string
}

func newProxyRelay(portProvider func() string) *proxyRelay {
	dialer := &net.Dialer{
		Timeout:   relayDirectDialTimeout,
		KeepAlive: 30 * time.Second,
	}
	return &proxyRelay{
		portProvider: portProvider,
		directDialer: dialer,
		directTransport: &http.Transport{
			Proxy:             nil,
			DialContext:       dialer.DialContext,
			ForceAttemptHTTP2: true,
			MaxIdleConns:      16,
			IdleConnTimeout:   30 * time.Second,
		},
	}
}

func (r *proxyRelay) ensurePort() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.ln != nil {
		return r.port, nil
	}

	ln, err := net.Listen("tcp", net.JoinHostPort(domain.LocalhostIP, "0"))
	if err != nil {
		return "", err
	}

	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		_ = ln.Close()
		return "", err
	}

	r.ln = ln
	r.port = port
	go r.serve(ln)
	return port, nil
}

func (r *proxyRelay) upstreamPort() string {
	if r.portProvider == nil {
		return ""
	}
	return normalizeProxyPort(r.portProvider())
}

func (r *proxyRelay) close() {
	r.mu.Lock()
	ln := r.ln
	r.ln = nil
	r.port = ""
	r.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	r.directTransport.CloseIdleConnections()
}

func (r *proxyRelay) serve(ln net.Listener) {
	defer func() {
		r.mu.Lock()
		if r.ln == ln {
			r.ln = nil
			r.port = ""
		}
		r.mu.Unlock()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				continue
			}
			return
		}
		go r.handleConn(conn)
	}
}

func (r *proxyRelay) handleConn(client net.Conn) {
	defer client.Close()

	if port := r.upstreamPort(); port != "" {
		r.handleUpstreamForward(client, port)
		return
	}
	r.handleDirectFallback(client)
}

func (r *proxyRelay) handleUpstreamForward(client net.Conn, port string) {
	upstream, err := net.DialTimeout("tcp", net.JoinHostPort(domain.LocalhostIP, port), relayUpstreamDialTimeout)
	if err != nil {
		return
	}
	defer upstream.Close()

	pipeConns(client, client, upstream)
}

func (r *proxyRelay) handleDirectFallback(client net.Conn) {
	_ = client.SetReadDeadline(time.Now().Add(relayDirectReadTimeout))
	br := bufio.NewReader(client)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	_ = client.SetReadDeadline(time.Time{})

	if req.Method == http.MethodConnect {
		r.handleDirectConnect(client, br, req.Host)
		return
	}
	r.handleDirectHTTP(client, req)
}

func (r *proxyRelay) handleDirectConnect(client net.Conn, clientReader io.Reader, host string) {
	target := strings.TrimSpace(host)
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(strings.Trim(target, "[]"), "443")
	}

	upstream, err := r.directDialer.Dial("tcp", target)
	if err != nil {
		writeBadGateway(client)
		return
	}
	defer upstream.Close()

	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}

	pipeConns(client, clientReader, upstream)
}

func (r *proxyRelay) handleDirectHTTP(client net.Conn, req *http.Request) {
	defer req.Body.Close()

	req.RequestURI = ""
	if req.URL.Scheme == "" {
		req.URL.Scheme = "http"
	}
	if req.URL.Host == "" {
		req.URL.Host = req.Host
	}
	stripHopHeaders(req.Header)

	resp, err := r.directTransport.RoundTrip(req)
	if err != nil {
		writeBadGateway(client)
		return
	}
	defer resp.Body.Close()

	stripHopHeaders(resp.Header)
	resp.Close = true
	_ = resp.Write(client)
}

func pipeConns(client net.Conn, clientReader io.Reader, upstream net.Conn) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := io.Copy(upstream, clientReader); err != nil {
			_ = upstream.Close()
			return
		}
		closeWrite(upstream)
	}()

	if _, err := io.Copy(client, upstream); err != nil {
		_ = client.Close()
	} else {
		closeWrite(client)
	}
	wg.Wait()
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

func writeBadGateway(w io.Writer) {
	_, _ = io.WriteString(w, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
}

func stripHopHeaders(h http.Header) {
	for _, v := range h.Values("Connection") {
		for _, field := range strings.Split(v, ",") {
			if f := strings.TrimSpace(field); f != "" {
				h.Del(f)
			}
		}
	}
	for _, k := range hopByHopHeaders {
		h.Del(k)
	}
}

func normalizeProxyPort(proxyPort string) string {
	p := strings.TrimSpace(proxyPort)
	if p == "" || p == "0" {
		return ""
	}
	return p
}

func buildProxyArgs(proxyPort string) []string {
	p := normalizeProxyPort(proxyPort)
	if p == "" {
		return nil
	}
	return []string{
		"--proxy-server=" + net.JoinHostPort(domain.LocalhostIP, p),
		"--proxy-bypass-list=127.0.0.1;localhost;<local>",
	}
}
