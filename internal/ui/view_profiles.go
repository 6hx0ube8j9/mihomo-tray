package ui

import (
	"fmt"
	"path/filepath"

	"github.com/tailscale/walk"
	. "github.com/tailscale/walk/declarative"

	"mihomo-tray/internal/domain"
)

type profileView struct {
	engine          *Engine
	tableView       *walk.TableView
	model           *profileModel
	portsValueLabel *walk.Label

	actionSwitch       *walk.Action
	actionEditText     *walk.Action
	actionEditInfo     *walk.Action
	actionUpdate       *walk.Action
	actionDelete       *walk.Action
	actionMoveUp       *walk.Action
	actionMoveDown     *walk.Action
	btnMoveUp          *walk.PushButton
	btnMoveDown        *walk.PushButton
	btnUpdateAll       *walk.PushButton
	isBusy             bool
	isUpdatingProfiles bool
}

type profileModel struct {
	walk.TableModelBase
	items []domain.UIProfileItem
}

func newProfileView(e *Engine) *profileView {
	return &profileView{
		engine: e,
		model:  &profileModel{items: []domain.UIProfileItem{}},
	}
}

func (v *profileView) declarative() []Widget {
	sendWithSelected := func(action string) {
		if _, item, ok := v.selectedProfile(); ok {
			v.engine.sendDashboardCommand(action, item.Path)
		}
	}

	triggerSwitchOrReload := func() {
		if v.isBusy {
			return
		}
		_, item, ok := v.selectedProfile()
		if !ok {
			return
		}
		if item.IsActive {
			v.engine.sendDashboardCommand(domain.ActionReloadConfig, "")
			return
		}
		v.engine.sendDashboardCommand(domain.ActionSwitchProfile, item.Path)
	}

	return []Widget{
		Composite{
			Layout: HBox{MarginsZero: true, Spacing: 12},
			Children: []Widget{
				PushButton{Text: "添加配置文件", OnClicked: func() { v.engine.sendDashboardCommand(domain.ActionRequestAddProfile, "") }},
				PushButton{Text: "更改代理端口", OnClicked: func() { v.engine.sendDashboardCommand(domain.ActionRequestEditPort, "") }},
				PushButton{Text: "Web 面板设置", OnClicked: func() { v.engine.sendDashboardCommand(domain.ActionRequestEditController, "") }},
				HSpacer{},
				v.portsWidget(),
			},
		},
		Composite{
			Layout: HBox{MarginsZero: true, Spacing: 10},
			Children: []Widget{
				TableView{
					AssignTo: &v.tableView,
					Columns: []TableViewColumn{
						{Title: "状态", Width: 85, Alignment: AlignCenter},
						{Title: "名称", Width: 130},
						{Title: "文件名", Width: 130},
						{Title: "类型", Width: 70, Alignment: AlignCenter},
						{Title: "更新间隔", Width: 85, Alignment: AlignCenter},
						{Title: "上次更新", Width: 120, Alignment: AlignCenter},
					},
					Model:                 v.model,
					OnCurrentIndexChanged: v.updateActionState,
					OnItemActivated:       triggerSwitchOrReload,
					ContextMenuItems: []MenuItem{
						Action{AssignTo: &v.actionSwitch, Text: "切换配置", OnTriggered: triggerSwitchOrReload},
						Action{AssignTo: &v.actionEditText, Text: "打开文本", OnTriggered: func() { sendWithSelected(domain.ActionOpenConfigFile) }},
						Action{AssignTo: &v.actionEditInfo, Text: "编辑配置", OnTriggered: func() { sendWithSelected(domain.ActionEditProfileInfo) }},
						Action{AssignTo: &v.actionUpdate, Text: "立即更新", OnTriggered: func() { sendWithSelected(domain.ActionUpdateRemoteProfile) }},
						Separator{},
						Action{AssignTo: &v.actionMoveUp, Text: "向上移动", OnTriggered: func() { sendWithSelected(domain.ActionMoveProfileUp) }},
						Action{AssignTo: &v.actionMoveDown, Text: "向下移动", OnTriggered: func() { sendWithSelected(domain.ActionMoveProfileDown) }},
						Separator{},
						Action{AssignTo: &v.actionDelete, Text: "删除配置", OnTriggered: func() { sendWithSelected(domain.ActionRemoveProfile) }},
					},
				},
				Composite{
					Layout: VBox{MarginsZero: true, Spacing: 8},
					Children: []Widget{
						PushButton{
							AssignTo:  &v.btnMoveUp,
							Text:      "上移",
							Enabled:   false,
							MinSize:   Size{Width: 90},
							OnClicked: func() { sendWithSelected(domain.ActionMoveProfileUp) },
						},
						PushButton{
							AssignTo:  &v.btnMoveDown,
							Text:      "下移",
							Enabled:   false,
							MinSize:   Size{Width: 90},
							OnClicked: func() { sendWithSelected(domain.ActionMoveProfileDown) },
						},
						PushButton{
							AssignTo:  &v.btnUpdateAll,
							Text:      "更新全部",
							Enabled:   false,
							MinSize:   Size{Width: 90},
							OnClicked: func() { v.engine.sendDashboardCommand(domain.ActionUpdateAllRemoteProfiles, "") },
						},
						VSpacer{},
					},
				},
			},
		},
	}
}

func (v *profileView) refreshData(state domain.UIState) {
	v.isBusy = state.IsBusy
	v.isUpdatingProfiles = state.IsUpdatingProfiles

	v.updatePortsLabel(state)
	v.renderTableItems(state.ProfileItems)
	v.updateActionState()
}

func (v *profileView) portsWidget() Widget {
	portFont := Font{Family: "Tahoma", PointSize: 10}
	return Composite{
		Layout: HBox{MarginsZero: true, Spacing: 4},
		Children: []Widget{
			Label{Text: "Mixed\nSocks\nHTTP(S)", Font: portFont},
			Label{Text: "›\n›\n›", Font: portFont},
			Label{
				AssignTo: &v.portsValueLabel,
				Text:     "0\n0\n0",
				MinSize:  Size{Width: 46},
				Font:     portFont,
			},
		},
	}
}

func (v *profileView) selectedProfile() (int, domain.UIProfileItem, bool) {
	if v.tableView == nil {
		return -1, domain.UIProfileItem{}, false
	}
	idx := v.tableView.CurrentIndex()
	if idx < 0 || idx >= len(v.model.items) {
		return -1, domain.UIProfileItem{}, false
	}
	return idx, v.model.items[idx], true
}

func (v *profileView) updatePortsLabel(state domain.UIState) {
	if v.portsValueLabel == nil {
		return
	}
	newPortText := fmt.Sprintf("%d\n%d\n%d", state.MixedPort, state.SocksPort, state.HttpPort)
	if v.portsValueLabel.Text() != newPortText {
		_ = v.portsValueLabel.SetText(newPortText)
	}
}

func (v *profileView) renderTableItems(items []domain.UIProfileItem) {
	if v.tableView == nil {
		v.model.items = items
		return
	}

	if profilesStructurallyEqual(v.model.items, items) {
		v.fastUpdateTable(items)
		return
	}

	v.fullRebuildTable(items)
}

func (v *profileView) fastUpdateTable(items []domain.UIProfileItem) {
	for i := range items {
		if v.model.items[i] != items[i] {
			v.model.items[i] = items[i]
			v.model.PublishRowChanged(i)
		}
	}
}

func (v *profileView) fullRebuildTable(items []domain.UIProfileItem) {
	var selectedPath string
	if _, item, ok := v.selectedProfile(); ok {
		selectedPath = item.Path
	}

	v.tableView.SetSuspended(true)
	defer v.tableView.SetSuspended(false)

	v.model.items = items
	v.model.PublishRowsReset()

	if selectedPath != "" {
		for i, item := range items {
			if item.Path == selectedPath {
				v.tableView.SetCurrentIndex(i)
				break
			}
		}
	}
}

func (v *profileView) updateActionState() {
	hasRemote := false
	for _, item := range v.model.items {
		if item.IsRemote {
			hasRemote = true
			break
		}
	}

	if v.btnUpdateAll != nil {
		btnText := "更新全部"
		if v.isUpdatingProfiles {
			btnText = "更新中..."
		}
		if v.btnUpdateAll.Text() != btnText {
			_ = v.btnUpdateAll.SetText(btnText)
		}
		v.btnUpdateAll.SetEnabled(hasRemote && !v.isUpdatingProfiles)
	}

	if v.tableView == nil || v.actionSwitch == nil {
		return
	}

	idx, item, hasSelection := v.selectedProfile()

	switchText := "切换配置"
	var canSwitch, canEditInfo, canUpdate, canDelete, canMoveUp, canMoveDown bool

	if hasSelection {
		if item.IsActive {
			switchText = "重新加载"
		}
		canSwitch = !v.isBusy
		canEditInfo = !item.IsUpdating
		canUpdate = item.IsRemote && !v.isUpdatingProfiles && !item.IsUpdating
		canDelete = !v.isBusy && !item.IsUpdating
		canMoveUp = idx > 0
		canMoveDown = idx < len(v.model.items)-1
	}

	safelySetText(v.actionSwitch, switchText)
	safelySetEnabled(v.actionSwitch, canSwitch)
	safelySetEnabled(v.actionEditText, hasSelection)
	safelySetEnabled(v.actionEditInfo, canEditInfo)
	safelySetEnabled(v.actionUpdate, canUpdate)
	safelySetEnabled(v.actionDelete, canDelete)
	safelySetEnabled(v.actionMoveUp, canMoveUp)
	safelySetEnabled(v.actionMoveDown, canMoveDown)

	if v.btnMoveUp != nil {
		v.btnMoveUp.SetEnabled(canMoveUp)
	}
	if v.btnMoveDown != nil {
		v.btnMoveDown.SetEnabled(canMoveDown)
	}
}

func (m *profileModel) RowCount() int {
	return len(m.items)
}

func (m *profileModel) Value(row, col int) any {
	item := m.items[row]
	switch col {
	case 0:
		if item.IsPending {
			return "正在加载..."
		}
		if item.IsActive {
			return "✔ 使用中"
		}
		return ""
	case 1:
		return item.Name
	case 2:
		return filepath.Base(item.Path)
	case 3:
		if item.IsRemote {
			return "订阅"
		}
		return "本地"
	case 4:
		if !item.IsRemote {
			return "-"
		}
		if item.AutoUpdate && item.Interval > 0 {
			return fmt.Sprintf("%d 天", item.Interval)
		}
		return "手动"
	case 5:
		if !item.IsRemote {
			return "-"
		}
		return item.LastUpdate
	}
	return ""
}

func profilesStructurallyEqual(oldItems, newItems []domain.UIProfileItem) bool {
	if len(oldItems) != len(newItems) {
		return false
	}
	for i := range oldItems {
		if oldItems[i].Path != newItems[i].Path || oldItems[i].IsRemote != newItems[i].IsRemote {
			return false
		}
	}
	return true
}
