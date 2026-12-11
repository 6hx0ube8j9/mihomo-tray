package domain

type IconState int

const (
	IconStop IconState = iota
	IconError
	IconTun
	IconProxy
	IconDefault
)

type UICommand struct {
	Action  string
	Payload string
	Origin  ActionOrigin
	OnDone  func()
}

// ControllerSettings 封装控制器连接与 Web 面板启动偏好配置
type ControllerSettings struct {
	Addr                 string
	Secret               string
	RemoteWebUI          bool
	RemoteWebUIURL       string
	WebOpenMode          string
	CustomBrowserEnabled bool
	CustomBrowserPath    string
}

// ProfileInfo 封装配置添加/编辑弹窗的双向表单数据
type ProfileInfo struct {
	Name       string
	URL        string
	FilePath   string
	IsRemote   bool
	IsEdit     bool
	AutoUpdate bool
	Interval   int
}

// ================= UI Action Protocol =================
const (
	// 配置管理操作
	ActionOpenProfileManager      = "OpenProfileManager"
	ActionRequestAddProfile       = "RequestAddProfile"
	ActionEditProfileInfo         = "EditProfileInfo"
	ActionUpdateRemoteProfile     = "UpdateRemoteProfile"
	ActionUpdateAllRemoteProfiles = "UpdateAllRemoteProfiles"
	ActionSwitchProfile           = "SwitchProfile"
	ActionRemoveProfile           = "RemoveProfile"
	ActionMoveProfileUp           = "MoveProfileUp"
	ActionMoveProfileDown         = "MoveProfileDown"
	ActionOpenConfigFile          = "OpenConfigFile"
	ActionEditCurrentConfig       = "EditCurrentConfig"

	// 弹窗编辑器请求
	ActionRequestEditPort       = "RequestEditPort"
	ActionRequestEditController = "RequestEditController"

	// 内核网络与模式控制
	ActionToggleTun      = "ToggleTun"
	ActionToggleProxy    = "ToggleProxy"
	ActionSwitchMode     = "SwitchMode"
	ActionToggleAllowLan = "ToggleAllowLan"

	// 系统与生命周期
	ActionOpenBaseDir      = "OpenBaseDir"
	ActionOpenAppConfig    = "OpenAppConfig"
	ActionCreateDesktopShortcut = "CreateDesktopShortcut"
	ActionToggleAutoStart  = "ToggleAutoStart"
	ActionToggleRunAsAdmin = "ToggleRunAsAdmin"
	ActionReloadConfig     = "ReloadConfig"
	ActionRestartKernel    = "RestartKernel"
	ActionExitApp          = "ExitApp"

	// Web 面板偏好
	ActionSetWebOpenMode    = "SetWebOpenMode"
	ActionToggleRemoteWebUI = "ToggleRemoteWebUI"
	ActionOpenWebUI         = "OpenWebUI"
	ActionCopyWebUIPassword = "CopyWebUIPassword"
	ActionClearWebUICache   = "ClearWebUICache"
)

type UIProfileItem struct {
	Name       string
	Path       string
	IsActive   bool
	IsPending  bool
	IsRemote   bool
	IsUpdating bool
	AutoUpdate bool
	Interval   int
	LastUpdate string
}

type UIState struct {
	IconState          IconState
	IsBusy             bool
	IsUpdatingProfiles bool
	IsTun              bool
	IsProxy            bool
	Mode               string
	SystemTheme        Theme
	AutoStart          bool
	IsAdmin            bool
	RunAsAdmin         bool
	WebOpenMode        string
	RemoteWebUI        bool
	AllowLan           bool
	ProfileItems       []UIProfileItem
	MixedPort          int
	SocksPort          int
	HttpPort           int
}
