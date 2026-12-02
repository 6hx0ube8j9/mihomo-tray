package ui

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/tailscale/walk"
	. "github.com/tailscale/walk/declarative"

	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/netutil"
	"mihomo-tray/internal/sys"
)

type profileInfoEditorForm struct {
	title           string
	isEdit          bool
	isRemote        bool
	remoteURL       string
	localPath       string
	initAutoUpdate  bool
	displayInterval int
	result          domain.ProfileInfo
	activeDlg       *walk.Dialog

	radioRemote   *walk.RadioButton
	radioLocal    *walk.RadioButton
	nameEdit      *walk.LineEdit
	sourceLabel   *walk.Label
	sourceEdit    *walk.LineEdit
	sourceBtn     *walk.PushButton
	intervalLabel *walk.Label
	intervalRow   *walk.Composite
	intervalEdit  *walk.NumberEdit
	unitLabel     *walk.Label
	autoUpdateCB  *walk.CheckBox
}

func cleanLocalPath(raw string) string {
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), `"`))
}

func isShortcutFile(path string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(path))) {
	case ".url", ".lnk", ".website":
		return true
	default:
		return false
	}
}

func (e *Engine) ShowProfileInfoEditor(origin domain.ActionOrigin, current domain.ProfileInfo) (domain.ProfileInfo, bool) {
	title := "添加配置文件"
	if current.IsEdit {
		title = "编辑配置"
	}

	isRemote := current.IsRemote
	localPath := cleanLocalPath(current.FilePath)
	if !current.IsEdit && !isRemote && localPath == "" {
		isRemote = true
	}

	displayInterval := current.Interval
	if displayInterval < 1 {
		displayInterval = domain.DefaultUpdateInterval
	} else if displayInterval > domain.MaxUpdateInterval {
		displayInterval = domain.MaxUpdateInterval
	}

	form := &profileInfoEditorForm{
		title:           title,
		isEdit:          current.IsEdit,
		isRemote:        isRemote,
		remoteURL:       strings.TrimSpace(current.URL),
		localPath:       localPath,
		initAutoUpdate:  isRemote && current.AutoUpdate && current.Interval > 0,
		displayInterval: displayInterval,
		result:          current,
	}

	accepted := e.RunModalEditor(origin, "editor_profile_info", EditorConfig{
		Title:         title,
		Width:         450,
		AcceptBtnText: "确定",
		OnReady:       form.onReady,
		Widgets:       form.widgets(),
		OnAccept:      form.onAccept,
	})

	return form.result, accepted
}

func (f *profileInfoEditorForm) onReady(dlg *walk.Dialog) {
	f.activeDlg = dlg
	f.applyModeUI()

	dlg.Starting().Attach(func() {
		walk.App().Synchronize(func() {
			f.syncRadioState()
			if f.nameEdit != nil && f.nameEdit.Visible() && f.nameEdit.Enabled() {
				f.nameEdit.SetFocus()
				textLen := len([]rune(f.nameEdit.Text()))
				f.nameEdit.SetTextSelection(0, textLen)
			}
		})
	})
}

func (f *profileInfoEditorForm) widgets() []Widget {
	sourceLabelText := "订阅链接"
	sourceBtnText := "粘贴"
	sourceText := f.remoteURL
	if !f.isRemote {
		sourceLabelText = "文件路径"
		sourceBtnText = "浏览"
		sourceText = f.localPath
	}

	sourceEnabled := !f.isEdit || f.isRemote
	intervalInputEnabled := f.isRemote && f.initAutoUpdate

	return []Widget{
		Composite{
			Layout: Grid{Columns: 2, MarginsZero: true},
			Children: []Widget{
				Label{
					Text:      "选择类型",
					Alignment: AlignHNearVCenter,
					Enabled:   !f.isEdit,
				},
				Composite{
					Layout:  HBox{MarginsZero: true, Spacing: 16},
					Enabled: !f.isEdit,
					Children: []Widget{
						RadioButtonGroup{
							Buttons: []RadioButton{
								{
									AssignTo:  &f.radioRemote,
									Text:      "远程订阅",
									Value:     true,
									Enabled:   !f.isEdit,
									OnClicked: func() { f.switchMode(true) },
								},
								{
									AssignTo:  &f.radioLocal,
									Text:      "本地导入",
									Value:     false,
									Enabled:   !f.isEdit,
									OnClicked: func() { f.switchMode(false) },
								},
							},
						},
						HSpacer{},
					},
				},

				Label{
					Text:      "显示名称",
					Alignment: AlignHNearVCenter,
				},
				LineEdit{
					AssignTo: &f.nameEdit,
					Text:     f.result.Name,
				},

				Label{
					AssignTo:  &f.sourceLabel,
					Text:      sourceLabelText,
					Alignment: AlignHNearVCenter,
					Enabled:   sourceEnabled,
				},
				Composite{
					Layout: HBox{MarginsZero: true},
					Children: []Widget{
						LineEdit{
							AssignTo:          &f.sourceEdit,
							Text:              sourceText,
							Enabled:           sourceEnabled,
							OnEditingFinished: f.onSourceEditingFinished,
						},
						PushButton{
							AssignTo:  &f.sourceBtn,
							Text:      sourceBtnText,
							MinSize:   Size{Width: 48},
							MaxSize:   Size{Width: 48},
							Enabled:   sourceEnabled,
							OnClicked: f.onSourceAction,
						},
					},
				},

				Label{
					AssignTo:  &f.intervalLabel,
					Text:      "更新间隔",
					Alignment: AlignHNearVCenter,
					Enabled:   f.isRemote,
				},
				Composite{
					AssignTo: &f.intervalRow,
					Layout:   HBox{MarginsZero: true},
					Enabled:  f.isRemote,
					Children: []Widget{
						NumberEdit{
							AssignTo:           &f.intervalEdit,
							Value:              float64(f.displayInterval),
							MinValue:           1,
							MaxValue:           float64(domain.MaxUpdateInterval),
							Decimals:           0,
							SpinButtonsVisible: true,
							MinSize:            Size{Width: 64},
							MaxSize:            Size{Width: 64},
							Enabled:            intervalInputEnabled,
						},
						Label{
							AssignTo: &f.unitLabel,
							Text:     "天",
							Enabled:  intervalInputEnabled,
						},
						CheckBox{
							AssignTo:         &f.autoUpdateCB,
							Text:             "自动更新",
							Checked:          f.initAutoUpdate,
							Enabled:          f.isRemote,
							OnCheckedChanged: f.syncIntervalInputEnabled,
						},
						HSpacer{},
					},
				},
			},
		},
	}
}

func (f *profileInfoEditorForm) switchMode(remote bool) {
	if f.isEdit || f.isRemote == remote {
		return
	}
	if f.sourceEdit != nil {
		if f.isRemote {
			f.remoteURL = f.sourceEdit.Text()
		} else {
			f.localPath = cleanLocalPath(f.sourceEdit.Text())
		}
	}
	f.isRemote = remote
	f.applyModeUI()
}

func (f *profileInfoEditorForm) syncRadioState() {
	if f.radioRemote != nil && f.radioRemote.Checked() != f.isRemote {
		f.radioRemote.SetChecked(f.isRemote)
	}
	if f.radioLocal != nil && f.radioLocal.Checked() != !f.isRemote {
		f.radioLocal.SetChecked(!f.isRemote)
	}
}

func (f *profileInfoEditorForm) applyModeUI() {
	f.syncRadioState()

	sourceEnabled := !f.isEdit || f.isRemote
	if f.isRemote {
		if f.sourceLabel != nil {
			_ = f.sourceLabel.SetText("订阅链接")
			f.sourceLabel.SetEnabled(sourceEnabled)
		}
		if f.sourceEdit != nil {
			_ = f.sourceEdit.SetText(f.remoteURL)
			f.sourceEdit.SetEnabled(sourceEnabled)
		}
		if f.sourceBtn != nil {
			_ = f.sourceBtn.SetText("粘贴")
			f.sourceBtn.SetEnabled(sourceEnabled)
		}
	} else {
		if f.sourceLabel != nil {
			_ = f.sourceLabel.SetText("文件路径")
			f.sourceLabel.SetEnabled(sourceEnabled)
		}
		if f.sourceEdit != nil {
			_ = f.sourceEdit.SetText(f.localPath)
			f.sourceEdit.SetEnabled(sourceEnabled)
		}
		if f.sourceBtn != nil {
			_ = f.sourceBtn.SetText("浏览")
			f.sourceBtn.SetEnabled(sourceEnabled)
		}
	}

	if f.intervalLabel != nil {
		f.intervalLabel.SetEnabled(f.isRemote)
	}
	if f.intervalRow != nil {
		f.intervalRow.SetEnabled(f.isRemote)
	}
	if f.autoUpdateCB != nil {
		f.autoUpdateCB.SetEnabled(f.isRemote)
	}
	f.syncIntervalInputEnabled()
}

func (f *profileInfoEditorForm) syncIntervalInputEnabled() {
	enabled := f.isRemote && f.autoUpdateCB != nil && f.autoUpdateCB.Checked()
	if f.intervalEdit != nil {
		f.intervalEdit.SetEnabled(enabled)
	}
	if f.unitLabel != nil {
		f.unitLabel.SetEnabled(enabled)
	}
}

func (f *profileInfoEditorForm) onSourceEditingFinished() {
	if f.isEdit || f.isRemote || f.sourceEdit == nil {
		return
	}
	raw := f.sourceEdit.Text()
	cleaned := cleanLocalPath(raw)
	if cleaned != raw {
		_ = f.sourceEdit.SetText(cleaned)
	}
	f.localPath = cleaned
	f.tryAutoFillLocalName(cleaned)
}

func (f *profileInfoEditorForm) tryAutoFillLocalName(path string) {
	if path == "" || isShortcutFile(path) || f.nameEdit == nil {
		return
	}
	if strings.TrimSpace(f.nameEdit.Text()) != "" {
		return
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return
	}
	base := filepath.Base(path)
	if stem := strings.TrimSuffix(base, filepath.Ext(base)); stem != "" {
		_ = f.nameEdit.SetText(stem)
	}
}

func (f *profileInfoEditorForm) onSourceAction() {
	if f.isRemote {
		f.pasteURL()
		return
	}
	if !f.isEdit {
		f.browseLocalFile()
	}
}

func (f *profileInfoEditorForm) pasteURL() {
	text, err := sys.ReadFromClipboard()
	if err != nil {
		return
	}
	text = strings.TrimSpace(text)
	if idx := strings.IndexAny(text, "\r\n"); idx >= 0 {
		text = strings.TrimSpace(text[:idx])
	}
	if text == "" {
		return
	}
	f.remoteURL = text
	if f.sourceEdit != nil {
		_ = f.sourceEdit.SetText(text)
		f.sourceEdit.SetFocus()
	}
}

func (f *profileInfoEditorForm) browseLocalFile() {
	selectedPath, ok := RunOpenYAMLFileDialog(f.activeDlg)
	if !ok || selectedPath == "" {
		return
	}
	cleaned := cleanLocalPath(selectedPath)
	if isShortcutFile(cleaned) {
		RunErrorDialog(f.activeDlg, f.title, "不支持导入快捷方式文件")
		return
	}
	f.localPath = cleaned
	if f.sourceEdit != nil {
		_ = f.sourceEdit.SetText(cleaned)
	}
	f.tryAutoFillLocalName(cleaned)
}

func (f *profileInfoEditorForm) onAccept(dlg *walk.Dialog) bool {
	if !f.isEdit && !f.isRemote {
		f.onSourceEditingFinished()
	}

	inputName := strings.TrimSpace(f.nameEdit.Text())
	f.result.IsRemote = f.isRemote
	f.result.IsEdit = f.isEdit

	if f.isRemote {
		inputURL := strings.TrimSpace(f.sourceEdit.Text())
		if inputName == "" {
			f.nameEdit.SetFocus()
			RunErrorDialog(dlg, f.title, "显示名称不能为空")
			return false
		}
		if !netutil.IsValidHTTPURL(inputURL) {
			f.sourceEdit.SetFocus()
			RunErrorDialog(dlg, f.title, "请输入有效的 HTTP/HTTPS 订阅链接")
			return false
		}
		f.result.Name = inputName
		f.result.URL = inputURL
		f.result.FilePath = ""
		f.result.AutoUpdate = f.autoUpdateCB.Checked()
		f.result.Interval = int(f.intervalEdit.Value())
		return true
	}

	f.result.URL = ""
	f.result.AutoUpdate = false
	f.result.Interval = 0

	if f.isEdit {
		if inputName == "" {
			f.nameEdit.SetFocus()
			RunErrorDialog(dlg, f.title, "显示名称不能为空")
			return false
		}
		f.result.Name = inputName
		f.result.FilePath = f.localPath
		return true
	}

	inputPath := cleanLocalPath(f.sourceEdit.Text())
	if inputPath == "" {
		f.sourceEdit.SetFocus()
		RunErrorDialog(dlg, f.title, "请选择本地配置文件")
		return false
	}
	if isShortcutFile(inputPath) {
		f.sourceEdit.SetFocus()
		RunErrorDialog(dlg, f.title, "不支持导入快捷方式文件")
		return false
	}
	if fi, err := os.Stat(inputPath); err != nil || fi.IsDir() {
		f.sourceEdit.SetFocus()
		RunErrorDialog(dlg, f.title, "文件路径无效或文件不存在")
		return false
	}
	if inputName == "" {
		f.nameEdit.SetFocus()
		RunErrorDialog(dlg, f.title, "显示名称不能为空")
		return false
	}

	f.result.Name = inputName
	f.result.FilePath = inputPath
	return true
}
