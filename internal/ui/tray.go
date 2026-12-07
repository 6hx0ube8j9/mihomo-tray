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

type tray struct {
	engine   *Engine
	ni       *walk.NotifyIcon
	iconCtrl *trayIconController
	disposed bool

	notifyMu       sync.Mutex
	recentNotifies map[string]time.Time

	hasState               bool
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
	webModeActions    map[string]*walk.Action
	actRemoteWebUI    *walk.Action
	actAllowLan       *walk.Action
	actReload         *walk.Action
	actRestart        *walk.Action
}

func newTray(e *Engine) *tray {
	t := &tray{
		engine:                 e,
		lastProfileFingerprint: "__INIT__",
		recentNotifies:         make(map[string]time.Time),
		webModeActions:         make(map[string]*walk.Action, len(webOpenModeOptions)),
	}

	if !t.initNotifyIcon() {
		return nil
	}

	t.iconCtrl.setState(domain.IconStop)
	return t
}

func (t *tray) initNotifyIcon() bool {
	ni, err := createNotifyIcon()
	if err != nil {
		slog.Warn("创建系统托盘失败", "err", err)
		return false
	}

	t.ni = ni
	t.iconCtrl = newTrayIconController(t.engine, ni)
	t.lastProfileFingerprint = "__INIT__"

	t.buildMenuSkeleton()

	ni.MouseUp().Attach(func(x, y int, button walk.MouseButton) {
		if button == walk.LeftButton {
			t.engine.sendTrayCommand(domain.ActionOpenWebUI, "")
		}
	})

	return true
}

func (t *tray) rebuild() {
	if t.disposed || t.engine == nil || t.engine.ctx.Err() != nil {
		return
	}

	t.teardown()

	if !t.initNotifyIcon() {
		return
	}

	if t.hasState {
		t.updateState(t.latestState)
	} else {
		t.iconCtrl.setState(domain.IconStop)
	}

	slog.Info("任务栏已重建，系统托盘已恢复")
}

func (t *tray) refreshDPI(resetCache bool) {
	if t.disposed {
		return
	}
	if t.ni == nil {
		t.rebuild()
		return
	}
	if t.iconCtrl != nil {
		t.iconCtrl.refreshDPI(resetCache)
	}
}

func (t *tray) updateState(state domain.UIState) {
	t.latestState = state
	t.hasState = true

	if t.disposed || t.ni == nil || t.iconCtrl == nil {
		return
	}

	t.iconCtrl.setState(state.IconState)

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

	for _, opt := range webOpenModeOptions {
		safelySetChecked(t.webModeActions[opt.Value], state.WebOpenMode == opt.Value)
	}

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

func (t *tray) showNotification(title, message string) {
	if t.engine == nil || t.disposed {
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

	t.engine.postUI(func() {
		if t.disposed || t.ni == nil {
			return
		}
		if err := t.ni.ShowInfo(title, message); err != nil {
			slog.Debug("托盘通知失败", "title", title, "err", err)
		}
	})
}

func (t *tray) dispose() {
	if t.disposed {
		return
	}
	t.disposed = true
	t.teardown()
}

func (t *tray) teardown() {
	if t.ni != nil {
		t.ni.Dispose()
		t.ni = nil
	}

	if t.iconCtrl != nil {
		t.iconCtrl.dispose()
		t.iconCtrl = nil
	}

	t.resetMenuRefs()
}

func (t *tray) resetMenuRefs() {
	t.actProxy = nil
	t.actTun = nil
	t.actModeRule = nil
	t.actModeDirect = nil
	t.actModeGlobal = nil
	t.actModeMenu = nil
	t.menuSwitchProfile = nil
	t.actAutoStart = nil
	t.actRunAdmin = nil
	t.actAdminMenu = nil
	t.actRemoteWebUI = nil
	t.actAllowLan = nil
	t.actReload = nil
	t.actRestart = nil
	clear(t.webModeActions)
}

func (t *tray) buildMenuSkeleton() {
	actions := t.ni.ContextMenu().Actions()
	actions.Clear()

	t.addAction("进入 Web 面板", func() { t.engine.sendTrayCommand(domain.ActionOpenWebUI, "") })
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
		t.engine.sendTrayCommand(domain.ActionSwitchMode, domain.ModeRule)
	})
	t.actModeDirect = t.addRadioSubAction(modeMenu, "直连", false, func() {
		t.engine.sendTrayCommand(domain.ActionSwitchMode, domain.ModeDirect)
	})
	t.actModeGlobal = t.addRadioSubAction(modeMenu, "全局", false, func() {
		t.engine.sendTrayCommand(domain.ActionSwitchMode, domain.ModeGlobal)
	})

	t.addSeparator()

	t.menuSwitchProfile, _ = t.addSubMenu("切换配置文件")
	t.addAction("管理/添加配置", func() { t.engine.sendTrayCommand(domain.ActionOpenProfileManager, "") })

	t.addSeparator()
	t.addAction("编辑当前文本", func() { t.engine.sendTrayCommand(domain.ActionEditCurrentConfig, "") })
	t.addAction("打开程序目录", func() { t.engine.sendTrayCommand(domain.ActionOpenBaseDir, "") })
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
	for _, opt := range webOpenModeOptions {
		mode := opt.Value
		t.webModeActions[mode] = t.addRadioSubAction(webModeMenu, opt.Label, mode == domain.DefaultWebOpenMode, func() {
			t.engine.sendTrayCommand(domain.ActionSetWebOpenMode, mode)
		})
	}

	moreMenu, _ := t.addSubMenu("更多设置")
	t.addActionTo(moreMenu, fmt.Sprintf("打开程序配置 (%s)", domain.AppConfigName), func() {
		t.engine.sendTrayCommand(domain.ActionOpenAppConfig, "")
	})
	t.addSeparatorTo(moreMenu)
	t.addActionTo(moreMenu, "复制接口访问密码", func() {
		t.engine.sendTrayCommand(domain.ActionCopyWebUIPassword, "")
	})
	t.addActionTo(moreMenu, "清理 Web 面板缓存", func() {
		t.engine.sendTrayCommand(domain.ActionClearWebUICache, "")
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
		t.engine.sendTrayCommand(domain.ActionReloadConfig, "")
	})
	t.actRestart = t.addActionTo(moreMenu, "重启内核", func() {
		t.engine.sendTrayCommand(domain.ActionRestartKernel, "")
	})

	t.addSeparator()
	t.addAction("退出程序", func() {
		t.engine.sendTrayCommand(domain.ActionExitApp, "")
	})
}

func (t *tray) rebuildProfilesMenu(state domain.UIState) {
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
			t.engine.sendTrayCommand(domain.ActionSwitchProfile, targetPath)
		})
		safelySetEnabled(act, !state.IsBusy)
	}
}

func (t *tray) toggle(action string, nextVal bool) {
	t.engine.sendTrayCommand(action, strconv.FormatBool(nextVal))
}

func (t *tray) addAction(text string, f func()) *walk.Action {
	return t.addActionTo(t.ni.ContextMenu(), text, f)
}

func (t *tray) addActionTo(menu *walk.Menu, text string, f func()) *walk.Action {
	action := walk.NewAction()
	action.SetText(text)
	if f != nil {
		action.Triggered().Attach(f)
	}
	menu.Actions().Add(action)
	return action
}

func (t *tray) addCheckableAction(text string, checked bool, f func()) *walk.Action {
	action := t.addAction(text, f)
	action.SetCheckable(true)
	action.SetChecked(checked)
	return action
}

func (t *tray) addCheckableSubAction(menu *walk.Menu, text string, checked bool, f func()) *walk.Action {
	action := t.addActionTo(menu, text, f)
	action.SetCheckable(true)
	action.SetChecked(checked)
	return action
}

func (t *tray) addRadioSubAction(menu *walk.Menu, text string, checked bool, f func()) *walk.Action {
	action := t.addActionTo(menu, text, f)
	action.SetCheckable(true)
	_ = action.SetExclusive(true)
	action.SetChecked(checked)
	return action
}

func (t *tray) addSubMenu(text string) (*walk.Menu, *walk.Action) {
	subMenu, _ := walk.NewMenu()
	subAction := walk.NewMenuAction(subMenu)
	subAction.SetText(text)
	t.ni.ContextMenu().Actions().Add(subAction)
	return subMenu, subAction
}

func (t *tray) addSeparator() {
	t.ni.ContextMenu().Actions().Add(walk.NewSeparatorAction())
}

func (t *tray) addSeparatorTo(menu *walk.Menu) {
	menu.Actions().Add(walk.NewSeparatorAction())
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
