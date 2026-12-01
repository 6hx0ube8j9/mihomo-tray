package config

import (
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/netutil"
	"mihomo-tray/internal/random"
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

	trimmedRemoteURL := strings.TrimSpace(gen.RemoteWebUIURL)
	if !netutil.IsValidHTTPURL(trimmedRemoteURL) {
		gen.RemoteWebUIURL = domain.DefaultRemoteWebUIURL
		*isTainted = true
	} else if trimmedRemoteURL != gen.RemoteWebUIURL {
		gen.RemoteWebUIURL = trimmedRemoteURL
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
	sanitizeTrimmedString(&kcfg.ExternalUIURL, isTainted)

	kcfg.ExternalControllerPipe = domain.IPCNamedPipe

	if kcfg.ExternalControllerCors.AllowOrigins == nil {
		kcfg.ExternalControllerCors.AllowOrigins = slices.Clone(domain.DefaultAllowOrigins)
		*isTainted = true
	}

	if kcfg.Secret == unsetSecretSentinel {
		kcfg.Secret = random.String(domain.DefaultSecretLength)
		*isTainted = true
	} else {
		trimmedSecret := strings.TrimSpace(kcfg.Secret)
		if !domain.IsValidSecret(trimmedSecret) {
			kcfg.Secret = random.String(domain.DefaultSecretLength)
			*isTainted = true
			slog.Warn("接口密码包含非法字符，已重新生成")
		} else if netutil.IsPublicAddress(kcfg.ExternalController) && trimmedSecret == "" {
			kcfg.Secret = random.String(domain.DefaultSecretLength)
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
		base := filepath.Base(item.Path)
		trimmedName = strings.TrimSuffix(base, filepath.Ext(base))
	}
	if trimmedName != item.Name {
		item.Name = trimmedName
		*tainted = true
	}

	sanitizeTrimmedString(&item.URL, tainted)

	if item.URL == "" {
		if item.AutoUpdate || item.Interval != 0 || item.LastUpdate != 0 ||
			item.Upload != 0 || item.Download != 0 || item.Total != 0 || item.Expire != 0 {
			item.AutoUpdate = false
			item.Interval = 0
			item.LastUpdate = 0
			item.Upload = 0
			item.Download = 0
			item.Total = 0
			item.Expire = 0
			*tainted = true
		}
		return
	}

	if item.Interval < 0 {
		item.Interval = 0
		*tainted = true
	} else if item.Interval > domain.MaxUpdateInterval {
		item.Interval = domain.MaxUpdateInterval
		*tainted = true
	}

	if item.AutoUpdate && item.Interval == 0 {
		item.AutoUpdate = false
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
	if trimmed == "" || !netutil.IsValidHTTPURL(trimmed) {
		if trimmed != "" {
			slog.Warn("配置项非法，已恢复默认", "field", field, "value", trimmed)
		}
		*val = def
		*tainted = true
		return
	}
	if trimmed != *val {
		*val = trimmed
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
		return "warning", true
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
