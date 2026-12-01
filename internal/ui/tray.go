package ui

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tailscale/walk"
	"mihomo-tray/internal/domain"
)

const notifyCooldown = 3 * time.Second

type Tray struct {
	engine   *Engine
	ni       *walk.NotifyIcon
	iconCtrl *TrayIconController

	notifyMu       sync.Mutex
	recentNotifies map[string]time.Time

	latestState            domain.UIState
	lastProfileFingerprint string

	actProxy          *walk.Action
	actTun            *walk.Action
	actModeRule       *walk.Action
	actModeDirect     *walk.Action
	actModeGlobal     *walk.Action
	actModeMenu       *walk.Action
	menuSwitchProfile *walk.Menu
	actAutoStart      *walk.Action
	actRunAdmin       *walk.Action
	actAdminMenu      *walk.Action
	actWebModeAuto    *walk.Action
	actWebModeApp     *walk.Action
	actWebModeBrowser *walk.Action
	actWebModeWebView *walk.Action
	actRemoteWebUI    *walk.Action
	actAllowLan       *walk.Action
	actReload         *walk.Action
	actRestart        *walk.Action
}

func NewTray(e *Engine) *Tray {
	ni, err := CreateNotifyIcon()
	if err != nil {
		slog.Error("创建系统托盘失败", "err", err)
		return nil
	}

	t := &Tray{
		engine:                 e,
		ni:                     ni,
		iconCtrl:               NewTrayIconController(e, ni),
		lastProfileFingerprint: "__INIT__",
		recentNotifies:         make(map[string]time.Time),
	}

	t.buildMenuSkeleton()
	t.iconCtrl.SetState(int(domain.IconStop))

	ni.MouseUp().Attach(func(x, y int, button walk.MouseButton) {
		if button == walk.LeftButton {
			t.engine.SendTrayCommand(domain.ActionOpenWebUI, "")
		}
	})

	return t
}

func (t *Tray) UpdateState(state domain.UIState) {
	if t.ni == nil {
		return
	}

	t.latestState = state
	t.iconCtrl.SetState(int(state.IconState))

	safelySetChecked(t.actProxy, state.IsProxy)
	safelySetChecked(t.actTun, state.IsTun)
	safelySetEnabled(t.actTun, !state.IsBusy)

	safelySetChecked(t.actModeRule, state.Mode == domain.ModeRule)
	safelySetChecked(t.actModeDirect, state.Mode == domain.ModeDirect)
	safelySetChecked(t.actModeGlobal, state.Mode == domain.ModeGlobal)
	safelySetEnabled(t.actModeRule, !state.IsBusy)
	safelySetEnabled(t.actModeDirect, !state.IsBusy)
	safelySetEnabled(t.actModeGlobal, !state.IsBusy)

	canTogglePrivilege := !state.IsBusy || state.IsAdmin
	safelySetChecked(t.actAutoStart, state.AutoStart)
	safelySetEnabled(t.actAutoStart, canTogglePrivilege)
	safelySetChecked(t.actRunAdmin, state.RunAsAdmin || state.AutoStart)
	safelySetEnabled(t.actRunAdmin, !state.AutoStart && canTogglePrivilege)

	safelySetChecked(t.actWebModeAuto, state.WebOpenMode == domain.WebOpenModeAuto)
	safelySetChecked(t.actWebModeApp, state.WebOpenMode == domain.WebOpenModeApp)
	safelySetChecked(t.actWebModeBrowser, state.WebOpenMode == domain.WebOpenModeBrowser)
	safelySetChecked(t.actWebModeWebView, state.WebOpenMode == domain.WebOpenModeWebView)

	safelySetChecked(t.actRemoteWebUI, state.RemoteWebUI)
	safelySetChecked(t.actAllowLan, state.AllowLan)
	safelySetEnabled(t.actAllowLan, !state.IsBusy)

	safelySetEnabled(t.actReload, !state.IsBusy)
	safelySetEnabled(t.actRestart, !state.IsBusy)

	safelySetText(t.actModeMenu, fmt.Sprintf("路由模式: %s", getModeName(state.Mode)))
	adminText := "运行权限: 普通用户"
	if state.IsAdmin {
		adminText = "运行权限: 管理员"
	}
	safelySetText(t.actAdminMenu, adminText)

	fp := generateProfileFingerprint(state.ProfileItems)
	if fp != t.lastProfileFingerprint {
		t.rebuildProfilesMenu(state)
		t.lastProfileFingerprint = fp
	} else if t.menuSwitchProfile != nil && len(state.ProfileItems) > 0 {
		actions := t.menuSwitchProfile.Actions()
		for i, item := range state.ProfileItems {
			if i < actions.Len() {
				act := actions.At(i)
				safelySetEnabled(act, !state.IsBusy)
				safelySetChecked(act, item.IsActive)
			}
		}
	}
}

func (t *Tray) buildMenuSkeleton() {
	actions := t.ni.ContextMenu().Actions()
	actions.Clear()

	t.addAction("进入 Web 面板", func() { t.engine.SendTrayCommand(domain.ActionOpenWebUI, "") })
	t.addSeparator()

	t.actProxy = t.addCheckableAction("系统代理", false, func() {
		t.toggle(domain.ActionToggleProxy, !t.latestState.IsProxy)
	})
	t.actTun = t.addCheckableAction("TUN 模式", false, func() {
		t.toggle(domain.ActionToggleTun, !t.latestState.IsTun)
	})

	modeMenu, modeMenuAction := t.addSubMenu("路由模式")
	t.actModeMenu = modeMenuAction
	t.actModeRule = t.addRadioSubAction(modeMenu, "规则", false, func() {
		t.engine.SendTrayCommand(domain.ActionSwitchMode, domain.ModeRule)
	})
	t.actModeDirect = t.addRadioSubAction(modeMenu, "直连", false, func() {
		t.engine.SendTrayCommand(domain.ActionSwitchMode, domain.ModeDirect)
	})
	t.actModeGlobal = t.addRadioSubAction(modeMenu, "全局", false, func() {
		t.engine.SendTrayCommand(domain.ActionSwitchMode, domain.ModeGlobal)
	})

	t.addSeparator()

	t.menuSwitchProfile, _ = t.addSubMenu("切换配置文件")
	t.addAction("管理/添加配置", func() { t.engine.SendTrayCommand(domain.ActionOpenProfileManager, "") })

	t.addSeparator()
	t.addAction("编辑当前文本", func() { t.engine.SendTrayCommand(domain.ActionEditCurrentConfig, "") })
	t.addAction("打开程序目录", func() { t.engine.SendTrayCommand(domain.ActionOpenBaseDir, "") })
	t.addSeparator()

	adminMenu, adminMenuAction := t.addSubMenu("运行权限")
	t.actAdminMenu = adminMenuAction
	t.actAutoStart = t.addCheckableSubAction(adminMenu, "开机自启（管理员）", false, func() {
		t.toggle(domain.ActionToggleAutoStart, !t.latestState.AutoStart)
	})
	t.actRunAdmin = t.addCheckableSubAction(adminMenu, "始终以管理员身份运行", false, func() {
		t.toggle(domain.ActionToggleRunAsAdmin, !t.latestState.RunAsAdmin)
	})

	webModeMenu, _ := t.addSubMenu("Web 打开方式")
	t.actWebModeAuto = t.addRadioSubAction(webModeMenu, "自动选择 (Auto)", true, func() {
		t.engine.SendTrayCommand(domain.ActionSetWebOpenMode, domain.WebOpenModeAuto)
	})
	t.actWebModeApp = t.addRadioSubAction(webModeMenu, "应用模式 (App)", false, func() {
		t.engine.SendTrayCommand(domain.ActionSetWebOpenMode, domain.WebOpenModeApp)
	})
	t.actWebModeBrowser = t.addRadioSubAction(webModeMenu, "浏览器 (Browser)", false, func() {
		t.engine.SendTrayCommand(domain.ActionSetWebOpenMode, domain.WebOpenModeBrowser)
	})
	t.actWebModeWebView = t.addRadioSubAction(webModeMenu, "内置窗口 (WebView)", false, func() {
		t.engine.SendTrayCommand(domain.ActionSetWebOpenMode, domain.WebOpenModeWebView)
	})

	moreMenu, _ := t.addSubMenu("更多设置")
	t.addActionTo(moreMenu, fmt.Sprintf("打开程序配置 (%s)", domain.AppConfigName), func() {
		t.engine.SendTrayCommand(domain.ActionOpenAppConfig, "")
	})
	t.addSeparatorTo(moreMenu)
	t.addActionTo(moreMenu, "复制接口访问密码", func() {
		t.engine.SendTrayCommand(domain.ActionCopyWebUIPassword, "")
	})
	t.addActionTo(moreMenu, "清理 Web 面板缓存", func() {
		t.engine.SendTrayCommand(domain.ActionClearWebUICache, "")
	})

	t.addSeparatorTo(moreMenu)
	t.actRemoteWebUI = t.addCheckableSubAction(moreMenu, "使用在线托管面板", false, func() {
		t.toggle(domain.ActionToggleRemoteWebUI, !t.latestState.RemoteWebUI)
	})
	t.actAllowLan = t.addCheckableSubAction(moreMenu, "允许局域网代理", false, func() {
		t.toggle(domain.ActionToggleAllowLan, !t.latestState.AllowLan)
	})
	t.addSeparatorTo(moreMenu)
	t.actReload = t.addActionTo(moreMenu, "重载当前配置", func() {
		t.engine.SendTrayCommand(domain.ActionReloadConfig, "")
	})
	t.actRestart = t.addActionTo(moreMenu, "重启内核", func() {
		t.engine.SendTrayCommand(domain.ActionRestartKernel, "")
	})

	t.addSeparator()
	t.addAction("退出程序", func() {
		t.engine.SendTrayCommand(domain.ActionExitApp, "")
	})
}

func (t *Tray) rebuildProfilesMenu(state domain.UIState) {
	if t.menuSwitchProfile == nil {
		return
	}
	actions := t.menuSwitchProfile.Actions()
	for i := actions.Len() - 1; i >= 0; i-- {
		actions.At(i).Dispose()
	}
	actions.Clear()

	if len(state.ProfileItems) == 0 {
		emptyAction := walk.NewAction()
		emptyAction.SetText("无配置")
		emptyAction.SetEnabled(false)
		actions.Add(emptyAction)
		return
	}

	for _, item := range state.ProfileItems {
		targetPath := item.Path
		suffix := " (本地)"
		if item.IsRemote {
			suffix = " (订阅)"
		}
		act := t.addRadioSubAction(t.menuSwitchProfile, item.Name+suffix, item.IsActive, func() {
			t.engine.SendTrayCommand(domain.ActionSwitchProfile, targetPath)
		})
		safelySetEnabled(act, !state.IsBusy)
	}
}

func (t *Tray) ShowNotification(title, message string) {
	if t.engine == nil {
		return
	}

	title = strings.TrimSpace(title)
	message = strings.TrimSpace(message)
	if title == "" && message == "" {
		return
	}

	key := title + "\x00" + message
	now := time.Now()

	t.notifyMu.Lock()
	if lastTime, exists := t.recentNotifies[key]; exists && now.Sub(lastTime) < notifyCooldown {
		t.notifyMu.Unlock()
		return
	}
	t.recentNotifies[key] = now

	if len(t.recentNotifies) > 20 {
		for k, exp := range t.recentNotifies {
			if now.Sub(exp) >= notifyCooldown {
				delete(t.recentNotifies, k)
			}
		}
	}
	t.notifyMu.Unlock()

	t.engine.PostUI(func() {
		if t.ni == nil {
			return
		}
		if err := t.ni.ShowInfo(title, message); err != nil {
			slog.Debug("托盘通知失败", "title", title, "err", err)
		}
	})
}

func (t *Tray) Dispose() {
	if t.ni != nil {
		t.ni.Dispose()
		t.ni = nil
	}

	if t.iconCtrl != nil {
		t.iconCtrl.Dispose()
		t.iconCtrl = nil
	}
}

func (t *Tray) toggle(action string, nextVal bool) {
	t.engine.SendTrayCommand(action, strconv.FormatBool(nextVal))
}

func getModeName(mode string) string {
	switch mode {
	case domain.ModeRule:
		return "规则"
	case domain.ModeDirect:
		return "直连"
	case domain.ModeGlobal:
		return "全局"
	default:
		return "未知"
	}
}

func generateProfileFingerprint(items []domain.UIProfileItem) string {
	var sb strings.Builder
	for _, item := range items {
		sb.WriteString(item.Name)
		sb.WriteByte('|')
		sb.WriteString(item.Path)
		sb.WriteByte('|')
		if item.IsRemote {
			sb.WriteString("R;")
		} else {
			sb.WriteString("L;")
		}
	}
	return sb.String()
}

func (t *Tray) addAction(text string, f func()) *walk.Action {
	return t.addActionTo(t.ni.ContextMenu(), text, f)
}

func (t *Tray) addActionTo(menu *walk.Menu, text string, f func()) *walk.Action {
	action := walk.NewAction()
	action.SetText(text)
	if f != nil {
		action.Triggered().Attach(f)
	}
	menu.Actions().Add(action)
	return action
}

func (t *Tray) addCheckableAction(text string, checked bool, f func()) *walk.Action {
	action := t.addAction(text, f)
	action.SetCheckable(true)
	action.SetChecked(checked)
	return action
}

func (t *Tray) addCheckableSubAction(menu *walk.Menu, text string, checked bool, f func()) *walk.Action {
	action := t.addActionTo(menu, text, f)
	action.SetCheckable(true)
	action.SetChecked(checked)
	return action
}

func (t *Tray) addRadioSubAction(menu *walk.Menu, text string, checked bool, f func()) *walk.Action {
	action := t.addActionTo(menu, text, f)
	action.SetCheckable(true)
	_ = action.SetExclusive(true)
	action.SetChecked(checked)
	return action
}

func (t *Tray) addSubMenu(text string) (*walk.Menu, *walk.Action) {
	subMenu, _ := walk.NewMenu()
	subAction := walk.NewMenuAction(subMenu)
	subAction.SetText(text)
	t.ni.ContextMenu().Actions().Add(subAction)
	return subMenu, subAction
}

func (t *Tray) addSeparator() {
	t.ni.ContextMenu().Actions().Add(walk.NewSeparatorAction())
}

func (t *Tray) addSeparatorTo(menu *walk.Menu) {
	menu.Actions().Add(walk.NewSeparatorAction())
}

// Idempotent action helpers that avoid redundant Win32 message broadcasts.
func safelySetChecked(act *walk.Action, checked bool) {
	if act != nil && act.Checked() != checked {
		act.SetChecked(checked)
	}
}

func safelySetEnabled(act *walk.Action, enabled bool) {
	if act != nil && act.Enabled() != enabled {
		act.SetEnabled(enabled)
	}
}

func safelySetText(act *walk.Action, text string) {
	if act != nil && act.Text() != text {
		act.SetText(text)
	}
}
