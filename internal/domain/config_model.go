package domain

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

type TrayConfig struct {
	General  GeneralConfig  `json:"general"`
	Config   KernelConfig   `json:"config"`
	Profiles ProfileManager `json:"profiles"`
}

type GeneralConfig struct {
	Autostart            bool   `json:"autostart"`
	RunAsAdmin           bool   `json:"run_as_admin"`
	WebOpenMode          string `json:"web_open_mode"`
	RemoteWebUI          bool   `json:"remote_webui"`
	RemoteWebUIURL       string `json:"remote_webui_url"`
	CustomBrowserEnabled bool   `json:"custom_browser_enabled"`
	CustomBrowserPath    string `json:"custom_browser_path"`
	AppLogLevel          string `json:"app_log_level"`
	SystemProxy          bool   `json:"system_proxy"`
}

type KernelConfig struct {
	MixedPort int `json:"mixed-port"`
	Port      int `json:"port"`
	SocksPort int `json:"socks-port"`

	Mode         string `json:"mode"`
	LogLevel     string `json:"log-level"`
	AllowLan     bool   `json:"allow-lan"`
	UnifiedDelay bool   `json:"unified-delay"`

	GeoAutoUpdate     bool          `json:"geo-auto-update"`
	GeoUpdateInterval int           `json:"geo-update-interval"`
	GeoXURL           GeoXURLConfig `json:"geox-url"`

	ExternalController string `json:"external-controller"`
	Secret             string `json:"secret"`
	ExternalUI         string `json:"external-ui"`
	ExternalUIURL      string `json:"external-ui-url"`
	ExternalUIName     string `json:"external-ui-name"`

	ExternalControllerPipe string `json:"-"`

	ExternalControllerCors CorsConfig `json:"external-controller-cors"`
	Tun                    TunConfig  `json:"tun"`
}

type GeoXURLConfig struct {
	MMDB    string `json:"mmdb"`
	ASN     string `json:"asn"`
	GeoIP   string `json:"geoip"`
	GeoSite string `json:"geosite"`
}

type CorsConfig struct {
	AllowPrivateNetwork bool     `json:"allow-private-network"`
	AllowOrigins        []string `json:"allow-origins"`
}

type TunConfig struct {
	Enable bool `json:"enable"`
}

type ProfileManager struct {
	Active string        `json:"active"`
	Items  []ProfileItem `json:"items"`
}

type RemoteMeta struct {
	URL          string `json:"url"`
	AutoUpdate   bool   `json:"auto_update"`
	Interval     int    `json:"interval"`
	LastUpdate   int64  `json:"last_update,omitempty"`
	UpdateFailed bool   `json:"update_failed,omitempty"`
	NextUpdate   int64  `json:"next_update,omitempty"`
	Upload       int64  `json:"upload,omitempty"`
	Download     int64  `json:"download,omitempty"`
	Total        int64  `json:"total,omitempty"`
	Expire       int64  `json:"expire,omitempty"`
}

type ProfileItem struct {
	Name   string      `json:"name"`
	Path   string      `json:"path"`
	Remote *RemoteMeta `json:"remote,omitempty"`
}

func (p ProfileItem) Clone() ProfileItem {
	if p.Remote != nil {
		r := *p.Remote
		p.Remote = &r
	}
	return p
}

type FetchResult struct {
	TempPath           string
	Upload             int64
	Download           int64
	Total              int64
	Expire             int64
	UsedDirectFallback bool
}

func DefaultTrayConfig() TrayConfig {
	return TrayConfig{
		General: GeneralConfig{
			Autostart:            DefaultAutostart,
			WebOpenMode:          DefaultWebOpenMode,
			RemoteWebUI:          DefaultRemoteWebUI,
			RemoteWebUIURL:       DefaultRemoteWebUIURL,
			CustomBrowserEnabled: DefaultCustomBrowserEnabled,
			AppLogLevel:          DefaultAppLogLevel,
			SystemProxy:          DefaultSystemProxy,
		},
		Config: KernelConfig{
			MixedPort:         DefaultMixedPort,
			Port:              DefaultPort,
			SocksPort:         DefaultSocksPort,
			Mode:              DefaultMode,
			LogLevel:          DefaultLogLevel,
			AllowLan:          DefaultAllowLan,
			UnifiedDelay:      DefaultUnifiedDelay,
			GeoAutoUpdate:     DefaultGeoAutoUpdate,
			GeoUpdateInterval: DefaultGeoUpdateInterval,
			GeoXURL: GeoXURLConfig{
				MMDB:    DefaultGeoXURLMMDB,
				ASN:     DefaultGeoXURLASN,
				GeoIP:   DefaultGeoXURLGeoIP,
				GeoSite: DefaultGeoXURLGeoSite,
			},
			ExternalController:     DefaultExternalController,
			ExternalUI:             DefaultExternalUI,
			ExternalUIURL:          DefaultExternalUIURL,
			ExternalUIName:         DefaultExternalUIName,
			ExternalControllerPipe: IPCNamedPipe,
			ExternalControllerCors: CorsConfig{
				AllowPrivateNetwork: DefaultAllowPrivateNetwork,
				AllowOrigins:        slices.Clone(DefaultAllowOrigins),
			},
			Tun: TunConfig{
				Enable: DefaultTunEnable,
			},
		},
		Profiles: ProfileManager{
			Items: []ProfileItem{},
		},
	}
}

func (c TrayConfig) Clone() TrayConfig {
	out := c
	out.Config.ExternalControllerCors.AllowOrigins = slices.Clone(c.Config.ExternalControllerCors.AllowOrigins)
	out.Profiles.Items = slices.Clone(c.Profiles.Items)
	for i := range out.Profiles.Items {
		out.Profiles.Items[i] = out.Profiles.Items[i].Clone()
	}
	return out
}

func (c TrayConfig) EffectiveSystemProxyPort() (int, bool) {
	if c.Config.MixedPort > 0 {
		return c.Config.MixedPort, true
	}
	if c.Config.Port > 0 {
		return c.Config.Port, true
	}
	return 0, false
}

func (c TrayConfig) EffectiveSystemProxyPortStr() (string, bool) {
	port, ok := c.EffectiveSystemProxyPort()
	if !ok {
		return "", false
	}
	return strconv.Itoa(port), true
}

func (c TrayConfig) ControllerSettings() ControllerSettings {
	addr := strings.TrimSpace(c.Config.ExternalController)
	if addr == "" {
		addr = DefaultExternalController
	}
	remoteURL := strings.TrimSpace(c.General.RemoteWebUIURL)
	if remoteURL == "" {
		remoteURL = DefaultRemoteWebUIURL
	}
	customPath := strings.TrimSpace(c.General.CustomBrowserPath)
	customEnabled := c.General.CustomBrowserEnabled && customPath != ""

	return ControllerSettings{
		Addr:                 addr,
		Secret:               c.Config.Secret,
		RemoteWebUI:          c.General.RemoteWebUI,
		RemoteWebUIURL:       remoteURL,
		WebOpenMode:          NormalizeWebOpenMode(c.General.WebOpenMode),
		CustomBrowserEnabled: customEnabled,
		CustomBrowserPath:    customPath,
	}
}

func TruncateMiddle(name string) string {
	r := []rune(name)
	if len(r) <= 14 {
		return name
	}
	return string(r[:8]) + "..." + string(r[len(r)-6:])
}

func (p ProfileItem) IsRemote() bool {
	return p.Remote != nil && strings.TrimSpace(p.Remote.URL) != ""
}

func (p ProfileItem) IsAutoUpdateEnabled() bool {
	return p.IsRemote() && p.Remote.AutoUpdate && p.Remote.Interval > 0
}

func (p ProfileItem) FormatLastUpdateText() string {
	if !p.IsRemote() || p.Remote.LastUpdate <= 0 {
		return "从未更新"
	}

	diff := time.Since(time.Unix(p.Remote.LastUpdate, 0))
	if diff < time.Minute {
		return "刚刚"
	}

	if days := int(diff / (24 * time.Hour)); days >= 1 {
		return fmt.Sprintf("%d 天前", days)
	}
	if hours := int(diff / time.Hour); hours >= 1 {
		return fmt.Sprintf("%d 小时前", hours)
	}
	return fmt.Sprintf("%d 分钟前", int(diff/time.Minute))
}

func (p ProfileItem) IsUpdateDue() bool {
	if !p.IsAutoUpdateEnabled() {
		return false
	}
	if p.Remote.NextUpdate > 0 {
		return time.Now().Unix() >= p.Remote.NextUpdate
	}
	if p.Remote.LastUpdate <= 0 {
		return true
	}
	return time.Since(time.Unix(p.Remote.LastUpdate, 0)) >= time.Duration(p.Remote.Interval)*24*time.Hour
}

// IsValidSecret reports whether s contains only printable ASCII characters without spaces (33-126).
func IsValidSecret(s string) bool {
	if s == "" {
		return true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}

func IsValidWebOpenMode(mode string) bool {
	switch mode {
	case WebOpenModeAuto, WebOpenModeApp, WebOpenModeBrowser, WebOpenModeWebView:
		return true
	default:
		return false
	}
}

func NormalizeWebOpenMode(raw string) string {
	mode := strings.ToLower(strings.TrimSpace(raw))
	if IsValidWebOpenMode(mode) {
		return mode
	}
	return DefaultWebOpenMode
}

func NormalizeUpdateInterval(interval int) int {
	if interval < 1 {
		return DefaultUpdateInterval
	}
	if interval > MaxUpdateInterval {
		return MaxUpdateInterval
	}
	return interval
}

func NormalizeAutoUpdate(autoUpdate bool, interval int) (bool, int) {
	if interval < 1 {
		return false, DefaultUpdateInterval
	}
	return autoUpdate, NormalizeUpdateInterval(interval)
}
