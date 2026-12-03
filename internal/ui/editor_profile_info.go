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
	initLocalPath   string
	initRemoteURL   string
	initAutoUpdate  bool
	displayInterval int
	result          domain.ProfileInfo
	activeDlg       *walk.Dialog

	nameEdit     *walk.LineEdit
	radioLocal   *walk.RadioButton
	localEdit    *walk.LineEdit
	browseBtn    *walk.PushButton
	radioRemote  *walk.RadioButton
	remoteEdit   *walk.LineEdit
	pasteBtn     *walk.PushButton
	autoUpdateCB *walk.CheckBox
	intervalEdit *walk.NumberEdit
	unitLabel    *walk.Label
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
		initLocalPath:   localPath,
		initRemoteURL:   strings.TrimSpace(current.URL),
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
	f.syncUI()

	dlg.Starting().Attach(func() {
		walk.App().Synchronize(func() {
			f.syncUI()
			if f.nameEdit.Visible() && f.nameEdit.Enabled() {
				f.nameEdit.SetFocus()
				f.nameEdit.SetTextSelection(0, len([]rune(f.nameEdit.Text())))
			}
		})
	})
}

func (f *profileInfoEditorForm) widgets() []Widget {
	return []Widget{
		Composite{
			Layout: Grid{Columns: 3, MarginsZero: true},
			Children: []Widget{
				Composite{
					Layout: HBox{Margins: Margins{Left: 18}},
					Children: []Widget{
						Label{
							Text:      "显示名称",
							Alignment: AlignHNearVCenter,
						},
					},
				},
				Composite{
					ColumnSpan: 2,
					Layout:     HBox{MarginsZero: true},
					Children: []Widget{
						LineEdit{
							AssignTo: &f.nameEdit,
							Text:     f.result.Name,
							MinSize:  Size{Width: 150},
							MaxSize:  Size{Width: 150},
						},
						HSpacer{},
					},
				},

				RadioButton{
					AssignTo:  &f.radioLocal,
					Text:      "本地导入",
					Enabled:   !f.isEdit,
					OnClicked: func() { f.switchMode(false) },
				},
				LineEdit{
					AssignTo:          &f.localEdit,
					Text:              f.initLocalPath,
					OnEditingFinished: f.onLocalEditingFinished,
				},
				PushButton{
					AssignTo:  &f.browseBtn,
					Text:      "浏览",
					MinSize:   Size{Width: 52},
					MaxSize:   Size{Width: 52},
					OnClicked: f.browseLocalFile,
				},

				RadioButton{
					AssignTo:  &f.radioRemote,
					Text:      "远程订阅",
					Enabled:   !f.isEdit,
					OnClicked: func() { f.switchMode(true) },
				},
				LineEdit{
					AssignTo: &f.remoteEdit,
					Text:     f.initRemoteURL,
				},
				PushButton{
					AssignTo:  &f.pasteBtn,
					Text:      "粘贴",
					MinSize:   Size{Width: 52},
					MaxSize:   Size{Width: 52},
					OnClicked: f.pasteURL,
				},

				CheckBox{
					AssignTo:         &f.autoUpdateCB,
					Text:             "自动更新",
					Checked:          f.initAutoUpdate,
					OnCheckedChanged: f.syncUI,
				},
				Composite{
					ColumnSpan: 2,
					Layout:     HBox{MarginsZero: true},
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
						},
						Label{
							AssignTo: &f.unitLabel,
							Text:     "天",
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
	f.isRemote = remote
	f.syncUI()
}

func (f *profileInfoEditorForm) syncUI() {
	f.radioLocal.SetChecked(!f.isRemote)
	f.radioRemote.SetChecked(f.isRemote)

	localActive := !f.isEdit && !f.isRemote
	f.localEdit.SetEnabled(localActive)
	f.browseBtn.SetEnabled(localActive)

	remoteActive := f.isRemote
	f.remoteEdit.SetEnabled(remoteActive)
	f.pasteBtn.SetEnabled(remoteActive)

	f.autoUpdateCB.SetEnabled(remoteActive)
	intervalActive := remoteActive && f.autoUpdateCB.Checked()
	f.intervalEdit.SetEnabled(intervalActive)
	f.unitLabel.SetEnabled(intervalActive)
}

func (f *profileInfoEditorForm) onLocalEditingFinished() {
	if f.isEdit || f.isRemote {
		return
	}
	raw := f.localEdit.Text()
	cleaned := cleanLocalPath(raw)
	if cleaned != raw {
		_ = f.localEdit.SetText(cleaned)
	}
	if _, errMsg := validateLocalPath(cleaned); errMsg == "" {
		f.fillNameFromPath(cleaned)
	}
}

func (f *profileInfoEditorForm) fillNameFromPath(path string) {
	if strings.TrimSpace(f.nameEdit.Text()) != "" {
		return
	}
	base := filepath.Base(path)
	if stem := strings.TrimSuffix(base, filepath.Ext(base)); stem != "" {
		_ = f.nameEdit.SetText(stem)
	}
}

func (f *profileInfoEditorForm) browseLocalFile() {
	if f.isEdit || f.isRemote {
		return
	}
	selectedPath, ok := RunOpenYAMLFileDialog(f.activeDlg)
	if !ok || selectedPath == "" {
		return
	}
	cleaned, errMsg := validateLocalPath(selectedPath)
	if errMsg != "" {
		RunErrorDialog(f.activeDlg, f.title, errMsg)
		return
	}
	_ = f.localEdit.SetText(cleaned)
	f.fillNameFromPath(cleaned)
}

func (f *profileInfoEditorForm) pasteURL() {
	if !f.isRemote {
		return
	}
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
	_ = f.remoteEdit.SetText(text)
	f.remoteEdit.SetFocus()
}

func (f *profileInfoEditorForm) onAccept(dlg *walk.Dialog) bool {
	if !f.isEdit && !f.isRemote {
		f.onLocalEditingFinished()
		cleanedPath, errMsg := validateLocalPath(f.localEdit.Text())
		if errMsg != "" {
			f.localEdit.SetFocus()
			RunErrorDialog(dlg, f.title, errMsg)
			return false
		}
		f.result.FilePath = cleanedPath
	}

	inputName := strings.TrimSpace(f.nameEdit.Text())
	if inputName == "" {
		f.nameEdit.SetFocus()
		RunErrorDialog(dlg, f.title, "显示名称不能为空")
		return false
	}

	f.result.Name = inputName
	f.result.IsRemote = f.isRemote
	f.result.IsEdit = f.isEdit

	if f.isRemote {
		inputURL := strings.TrimSpace(f.remoteEdit.Text())
		if !netutil.IsValidHTTPURL(inputURL) {
			f.remoteEdit.SetFocus()
			RunErrorDialog(dlg, f.title, "请输入有效的 HTTP/HTTPS 订阅链接")
			return false
		}
		interval := int(f.intervalEdit.Value())
		if interval < 1 {
			interval = 1
		} else if interval > domain.MaxUpdateInterval {
			interval = domain.MaxUpdateInterval
		}
		f.result.URL = inputURL
		f.result.FilePath = ""
		f.result.AutoUpdate = f.autoUpdateCB.Checked()
		f.result.Interval = interval
		return true
	}

	f.result.URL = ""
	f.result.AutoUpdate = false
	f.result.Interval = 0
	return true
}

func cleanLocalPath(raw string) string {
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), `"`))
}

func validateLocalPath(raw string) (string, string) {
	cleaned := cleanLocalPath(raw)
	if cleaned == "" {
		return "", "请选择本地配置文件"
	}
	switch strings.ToLower(filepath.Ext(cleaned)) {
	case ".url", ".lnk", ".website":
		return "", "不支持导入快捷方式文件"
	}
	fi, err := os.Stat(cleaned)
	if err != nil || fi.IsDir() {
		return "", "文件路径无效或文件不存在"
	}
	return cleaned, ""
}
