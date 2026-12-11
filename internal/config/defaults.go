package config

import (
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/fsutil"
	"mihomo-tray/internal/netutil"
)

const unsetSecretSentinel = "\x00"

func applyDefaults(cfg *domain.TrayConfig) bool {
	isTainted := false

	applyGeneralDefaults(&cfg.General, &isTainted)
	applyKernelDefaults(&cfg.Config, &isTainted)
	applyProfileDefaults(&cfg.Profiles, &isTainted)

	return isTainted
}

func applyGeneralDefaults(gen *domain.GeneralConfig, isTainted *bool) {
	if normalized := domain.NormalizeWebOpenMode(gen.WebOpenMode); normalized != gen.WebOpenMode {
		gen.WebOpenMode = normalized
		*isTainted = true
	}

	sanitizeTrimmedString(&gen.CustomBrowserPath, isTainted)
	if gen.CustomBrowserEnabled && gen.CustomBrowserPath == "" {
		gen.CustomBrowserEnabled = false
		*isTainted = true
	}

	if normalizedLevel, ok := normalizeAppLogLevel(gen.AppLogLevel); ok {
		if gen.AppLogLevel != normalizedLevel {
			gen.AppLogLevel = normalizedLevel
			*isTainted = true
		}
	} else {
		gen.AppLogLevel = domain.DefaultAppLogLevel
		*isTainted = true
	}

	if normalizedURL, ok := netutil.NormalizeHTTPURL(gen.RemoteWebUIURL); ok {
		if normalizedURL != gen.RemoteWebUIURL {
			gen.RemoteWebUIURL = normalizedURL
			*isTainted = true
		}
	} else {
		gen.RemoteWebUIURL = domain.DefaultRemoteWebUIURL
		*isTainted = true
	}
}

func applyKernelDefaults(kcfg *domain.KernelConfig, isTainted *bool) {
	sanitizePort(&kcfg.MixedPort, "mixed-port", domain.DefaultMixedPort, isTainted)
	sanitizePort(&kcfg.Port, "port", domain.DefaultPort, isTainted)
	sanitizePort(&kcfg.SocksPort, "socks-port", domain.DefaultSocksPort, isTainted)

	if kcfg.GeoUpdateInterval <= 0 {
		slog.Warn("配置项非法，已恢复默认", "field", "geo-update-interval", "value", kcfg.GeoUpdateInterval, "default", domain.DefaultGeoUpdateInterval)
		kcfg.GeoUpdateInterval = domain.DefaultGeoUpdateInterval
		*isTainted = true
	}

	sanitizeGeoURL(&kcfg.GeoXURL.MMDB, "geox-url.mmdb", domain.DefaultGeoXURLMMDB, isTainted)
	sanitizeGeoURL(&kcfg.GeoXURL.ASN, "geox-url.asn", domain.DefaultGeoXURLASN, isTainted)
	sanitizeGeoURL(&kcfg.GeoXURL.GeoIP, "geox-url.geoip", domain.DefaultGeoXURLGeoIP, isTainted)
	sanitizeGeoURL(&kcfg.GeoXURL.GeoSite, "geox-url.geosite", domain.DefaultGeoXURLGeoSite, isTainted)

	if normalizedMode, ok := normalizeMode(kcfg.Mode); ok {
		if kcfg.Mode != normalizedMode {
			kcfg.Mode = normalizedMode
			*isTainted = true
		}
	} else {
		kcfg.Mode = domain.DefaultMode
		*isTainted = true
	}

	if normalizedLevel, ok := normalizeKernelLogLevel(kcfg.LogLevel); ok {
		if kcfg.LogLevel != normalizedLevel {
			kcfg.LogLevel = normalizedLevel
			*isTainted = true
		}
	} else {
		kcfg.LogLevel = domain.DefaultLogLevel
		*isTainted = true
	}

	trimmedCtrl := strings.TrimSpace(kcfg.ExternalController)
	if !netutil.IsValidHostPort(trimmedCtrl) {
		if trimmedCtrl != "" {
			slog.Warn("配置项非法，已恢复默认", "field", "external-controller", "value", trimmedCtrl, "default", domain.DefaultExternalController)
		}
		kcfg.ExternalController = domain.DefaultExternalController
		*isTainted = true
	} else if trimmedCtrl != kcfg.ExternalController {
		kcfg.ExternalController = trimmedCtrl
		*isTainted = true
	}

	setIfEmpty(&kcfg.ExternalUI, domain.DefaultExternalUI, isTainted)
	setIfEmpty(&kcfg.ExternalUIName, domain.DefaultExternalUIName, isTainted)
	sanitizeOptionalURL(&kcfg.ExternalUIURL, "external-ui-url", domain.DefaultExternalUIURL, isTainted)

	if kcfg.ExternalControllerCors.AllowOrigins == nil {
		kcfg.ExternalControllerCors.AllowOrigins = slices.Clone(domain.DefaultAllowOrigins)
		*isTainted = true
	}

	if kcfg.Secret == unsetSecretSentinel {
		kcfg.Secret = domain.GenerateSecret()
		*isTainted = true
	} else {
		trimmedSecret := strings.TrimSpace(kcfg.Secret)
		if !domain.IsValidSecret(trimmedSecret) {
			kcfg.Secret = domain.GenerateSecret()
			*isTainted = true
			slog.Warn("访问密码非法，已重新生成")
		} else if netutil.IsPublicAddress(kcfg.ExternalController) && trimmedSecret == "" {
			kcfg.Secret = domain.GenerateSecret()
			*isTainted = true
			slog.Warn("外网监听未设置密码，已自动生成")
		} else if trimmedSecret != kcfg.Secret {
			kcfg.Secret = trimmedSecret
			*isTainted = true
		}
	}
}

func applyProfileDefaults(prof *domain.ProfileManager, isTainted *bool) {
	if prof.Items == nil {
		prof.Items = []domain.ProfileItem{}
		*isTainted = true
	}

	validItems := make([]domain.ProfileItem, 0, len(prof.Items))
	activeFound := false
	for _, item := range prof.Items {
		if filepath.Dir(filepath.ToSlash(item.Path)) != domain.ProfilesDir {
			*isTainted = true
			continue
		}
		sanitizeProfileItem(&item, isTainted)
		validItems = append(validItems, item)
		if prof.Active == item.Path {
			activeFound = true
		}
	}
	prof.Items = validItems

	if !activeFound && prof.Active != "" {
		prof.Active = ""
		*isTainted = true
	}
}

func sanitizeProfileItem(item *domain.ProfileItem, tainted *bool) {
	trimmedName := strings.TrimSpace(item.Name)
	if trimmedName == "" {
		trimmedName = fsutil.FileStem(item.Path)
	}
	if trimmedName != item.Name {
		item.Name = trimmedName
		*tainted = true
	}

	if item.Remote == nil {
		return
	}

	trimmedURL := strings.TrimSpace(item.Remote.URL)
	if trimmedURL == "" {
		item.Remote = nil
		*tainted = true
		return
	}
	if normalizedURL, ok := netutil.NormalizeHTTPURL(trimmedURL); ok {
		trimmedURL = normalizedURL
	}
	if trimmedURL != item.Remote.URL {
		item.Remote.URL = trimmedURL
		*tainted = true
	}

	autoUpdate, interval := domain.NormalizeAutoUpdate(item.Remote.AutoUpdate, item.Remote.Interval)
	if autoUpdate != item.Remote.AutoUpdate || interval != item.Remote.Interval {
		item.Remote.AutoUpdate = autoUpdate
		item.Remote.Interval = interval
		*tainted = true
	}
}

func sanitizePort(port *int, field string, defPort int, tainted *bool) {
	if !netutil.IsValidPort(*port) {
		slog.Warn("配置项非法，已恢复默认", "field", field, "value", *port, "default", defPort)
		*port = defPort
		*tainted = true
	}
}

func sanitizeGeoURL(val *string, field, def string, tainted *bool) {
	trimmed := strings.TrimSpace(*val)
	normalized, ok := netutil.NormalizeHTTPURL(trimmed)
	if !ok {
		if trimmed != "" {
			slog.Warn("配置项非法，已恢复默认", "field", field, "value", trimmed)
		}
		*val = def
		*tainted = true
		return
	}
	if normalized != *val {
		*val = normalized
		*tainted = true
	}
}

func sanitizeOptionalURL(val *string, field, def string, tainted *bool) {
	trimmed := strings.TrimSpace(*val)
	if trimmed == "" {
		if *val != "" {
			*val = ""
			*tainted = true
		}
		return
	}
	normalized, ok := netutil.NormalizeHTTPURL(trimmed)
	if !ok {
		slog.Warn("配置项非法，已恢复默认", "field", field, "value", trimmed)
		*val = def
		*tainted = true
		return
	}
	if normalized != *val {
		*val = normalized
		*tainted = true
	}
}

func sanitizeTrimmedString(val *string, tainted *bool) {
	trimmed := strings.TrimSpace(*val)
	if trimmed != *val {
		*val = trimmed
		*tainted = true
	}
}

func normalizeMode(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case domain.ModeRule:
		return domain.ModeRule, true
	case domain.ModeGlobal:
		return domain.ModeGlobal, true
	case domain.ModeDirect:
		return domain.ModeDirect, true
	default:
		return "", false
	}
}

func normalizeAppLogLevel(level string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return "debug", true
	case "info":
		return "info", true
	case "warn", "warning":
		return "warn", true
	case "error":
		return "error", true
	case "silent":
		return "silent", true
	default:
		return "", false
	}
}

func normalizeKernelLogLevel(level string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return "debug", true
	case "info":
		return "info", true
	case "warn", "warning":
		return "warn", true
	case "error":
		return "error", true
	case "silent":
		return "silent", true
	default:
		return "", false
	}
}

func setIfEmpty(val *string, def string, tainted *bool) {
	if *val == "" {
		*val = def
		*tainted = true
	}
}
