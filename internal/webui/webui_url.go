package webui

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"mihomo-tray/internal/domain"
)

const defaultWebUIHost = domain.LocalhostIP

type remoteURLStyle uint8

const (
	remoteStyleHashSetup remoteURLStyle = iota
	remoteStyleQuery
)

type remotePanelRule struct {
	pattern     string
	exactSuffix bool
	appendPath  string
	style       remoteURLStyle
}

// 托管面板匹配规则（按顺序匹配，增删站点维护此处即可）
var remotePanelRules = []remotePanelRule{
	{pattern: "yacd", style: remoteStyleQuery},
	{pattern: "metacubex.github.io", exactSuffix: true, appendPath: "/metacubexd", style: remoteStyleHashSetup},	
	{pattern: "metacubexd", style: remoteStyleHashSetup},
	{pattern: "zashboard", style: remoteStyleHashSetup},
}

func buildFinalURL(cfg Config, forceSetup bool) (string, string) {
	host, port, appHostPort := parseAPIAddress(cfg.APIAddr)

	var finalURL string
	if cfg.RemoteWebUI {
		finalURL = buildRemoteWebUIURL(cfg.RemoteWebUIURL, host, port, cfg.Secret, forceSetup)
	} else {
		finalURL = buildLocalWebUIURL(host, port, cfg.Secret, cfg.UIName, forceSetup)
	}

	return finalURL, appHostPort
}

func parseAPIAddress(apiAddr string) (host string, port string, appHostPort string) {
	cleanAddr := strings.TrimRight(strings.TrimSpace(apiAddr), "/")
	cleanAddr = strings.TrimPrefix(strings.TrimPrefix(cleanAddr, "http://"), "https://")

	var err error
	host, port, err = net.SplitHostPort(cleanAddr)
	if err != nil {
		host = strings.Trim(cleanAddr, "[]")
	}

	if port == "" {
		_, port, _ = net.SplitHostPort(domain.DefaultExternalController)
	}

	if host == "" {
		host = defaultWebUIHost
	} else if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		host = defaultWebUIHost
	}

	return host, port, net.JoinHostPort(host, port)
}

func buildLocalWebUIURL(host, port, secret, uiName string, forceSetup bool) string {
	uiPath := "/ui/"
	if uiName != "" {
		uiPath = fmt.Sprintf("/ui/%s/", strings.Trim(uiName, "/"))
	}
	query := buildQueryArgs(host, port, secret)
	hashRoute := "#/"
	if forceSetup {
		hashRoute = "#/setup"
	}
	return fmt.Sprintf("http://%s%s?%s%s?%s", net.JoinHostPort(host, port), uiPath, query, hashRoute, query)
}

func buildRemoteWebUIURL(customURL, host, port, secret string, forceSetup bool) string {
	rawURL := normalizeRemoteRawURL(customURL)
	query := buildQueryArgs(host, port, secret)

	cleanBase := rawURL
	if idx := strings.IndexAny(cleanBase, "?#"); idx != -1 {
		cleanBase = strings.TrimRight(cleanBase[:idx], "/")
	}

	if resolvedBase, style, ok := matchRemotePanelRule(cleanBase); ok {
		return formatRemoteURL(resolvedBase, style, query, forceSetup)
	}

	switch {
	case strings.Contains(rawURL, "?"):
		return rawURL + "&" + query
	case strings.Contains(rawURL, "#"):
		return rawURL + "?" + query
	default:
		return formatRemoteURL(cleanBase, remoteStyleHashSetup, query, forceSetup)
	}
}

func normalizeRemoteRawURL(customURL string) string {
	rawURL := strings.TrimSpace(customURL)
	if rawURL == "" {
		rawURL = strings.TrimSpace(domain.DefaultRemoteWebUIURL)
	}

	lower := strings.ToLower(rawURL)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		rawURL = "https://" + rawURL
	}
	return strings.TrimRight(rawURL, "/?")
}

func matchRemotePanelRule(cleanBase string) (resolvedBase string, style remoteURLStyle, matched bool) {
	baseLower := strings.ToLower(cleanBase)
	for _, rule := range remotePanelRules {
		var hit bool
		if rule.exactSuffix {
			hit = strings.HasSuffix(baseLower, rule.pattern)
		} else {
			hit = strings.Contains(baseLower, rule.pattern)
		}
		if !hit {
			continue
		}
		if rule.appendPath != "" {
			return cleanBase + rule.appendPath, rule.style, true
		}
		return cleanBase, rule.style, true
	}
	return cleanBase, remoteStyleHashSetup, false
}

func formatRemoteURL(cleanBase string, style remoteURLStyle, query string, forceSetup bool) string {
	switch style {
	case remoteStyleQuery:
		return cleanBase + "/?" + query
	default:
		if forceSetup {
			return cleanBase + "/#/setup?http=true&" + query
		}
		return cleanBase + "/#/?http=true&" + query
	}
}

func buildQueryArgs(host, port, secret string) string {
 	q := url.Values{}
 	q.Set("hostname", host)
 	q.Set("port", port)
 	q.Set("secret", secret)
 	return q.Encode()
 }

func buildLaunchSyncKey(carrier string, cfg Config) string {
	_, _, hostPort := parseAPIAddress(cfg.APIAddr)
	panel := "local:" + strings.ToLower(strings.Trim(cfg.UIName, "/"))
	if cfg.RemoteWebUI {
		panel = "remote:" + strings.ToLower(normalizeRemoteRawURL(cfg.RemoteWebUIURL))
	}
	return carrier + "\x00" + panel + "\x00" + hostPort + "\x00" + cfg.Secret
}