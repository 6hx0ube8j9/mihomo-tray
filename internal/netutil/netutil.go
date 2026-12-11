package netutil

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

var (
	ErrEmptyPort   = errors.New("empty port")
	ErrInvalidType = errors.New("invalid port format")
	ErrOutOfRange  = errors.New("port out of range")
)

func IsValidPort(port int) bool {
	return port >= 0 && port <= 65535
}

func ParseAndValidatePort(portStr string) (int, error) {
	portStr = strings.TrimSpace(portStr)
	if portStr == "" {
		return 0, ErrEmptyPort
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return 0, ErrInvalidType
	}
	if !IsValidPort(port) {
		return 0, ErrOutOfRange
	}
	return port, nil
}

func IsValidHostPort(addr string) bool {
	addr = strings.TrimSpace(addr)
	if addr == "" || strings.ContainsAny(addr, " \t\r\n") {
		return false
	}
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	port, err := ParseAndValidatePort(portStr)
	if err != nil || port == 0 {
		return false
	}
	return true
}

func IsPublicAddress(addr string) bool {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return true
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsUnspecified()
}

func GetFreePort(host string) (string, error) {
	addr, err := net.ResolveTCPAddr("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return "", err
	}

	l, err := net.ListenTCP("tcp", addr)
	if err != nil {
		return "", err
	}

	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	_ = l.Close()
	return port, nil
}

func IsValidHTTPURL(rawURL string) bool {
	trimmed := strings.TrimSpace(rawURL)
	if !hasHTTPPrefix(trimmed) {
		return false
	}
	_, ok := NormalizeHTTPURL(trimmed)
	return ok
}

func NormalizeHTTPURL(rawURL string) (string, bool) {
	raw := strings.TrimSpace(rawURL)
	if raw == "" || strings.HasPrefix(raw, "//") || hasControlOrSpace(raw) {
		return "", false
	}

	candidate, hasScheme, ok := prepareHTTPURL(raw)
	if !ok {
		return "", false
	}

	u, err := url.Parse(candidate)
	if err != nil || u.Host == "" || strings.HasSuffix(u.Host, ":") {
		return "", false
	}

	hostname := u.Hostname()
	if hostname == "" {
		return "", false
	}

	if portStr := u.Port(); portStr != "" {
		port, err := ParseAndValidatePort(portStr)
		if err != nil || port == 0 {
			return "", false
		}
	}

	if !hasScheme {
		if u.User != nil || !isValidImplicitHost(hostname) {
			return "", false
		}
		if isLocalOrPrivateHost(hostname) {
			return "http://" + raw, true
		}
		return "https://" + raw, true
	}

	return candidate, true
}

func hasHTTPPrefix(s string) bool {
	if len(s) >= 7 && strings.EqualFold(s[:7], "http://") {
		return true
	}
	return len(s) >= 8 && strings.EqualFold(s[:8], "https://")
}

func hasControlOrSpace(s string) bool {
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func prepareHTTPURL(raw string) (candidate string, hasScheme bool, ok bool) {
	head := raw
	if idx := strings.IndexAny(raw, "/?#"); idx >= 0 {
		head = raw[:idx]
	}

	if colon := strings.IndexByte(head, ':'); colon >= 0 {
		if strings.HasPrefix(raw[colon:], "://") {
			scheme := strings.ToLower(raw[:colon])
			if scheme != "http" && scheme != "https" {
				return "", false, false
			}
			return scheme + raw[colon:], true, true
		}
		if !strings.HasPrefix(head, "[") {
			port, err := ParseAndValidatePort(head[colon+1:])
			if err != nil || port == 0 {
				return "", false, false
			}
		}
	}

	return "http://" + raw, false, true
}

func isValidImplicitHost(hostname string) bool {
	if strings.EqualFold(hostname, "localhost") || net.ParseIP(hostname) != nil {
		return true
	}
	return strings.Contains(hostname, ".") &&
		!strings.HasPrefix(hostname, ".") &&
		!strings.HasSuffix(hostname, ".") &&
		!strings.Contains(hostname, "..")
}

func isLocalOrPrivateHost(hostname string) bool {
	if strings.EqualFold(hostname, "localhost") {
		return true
	}
	ip := net.ParseIP(hostname)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()
}
