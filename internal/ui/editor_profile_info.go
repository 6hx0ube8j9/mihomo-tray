package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tailscale/walk"
	. "github.com/tailscale/walk/declarative"

	"mihomo-tray/internal/domain"
	"mihomo-tray/internal/fsutil"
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

	radioRemote  *walk.RadioButton
	radioLocal   *walk.RadioButton
	nameEdit     *walk.LineEdit
	sourceLabel  *walk.Label
	sourceEdit   *walk.LineEdit
	sourceBtn    *walk.PushButton
	intervalEdit *walk.LineEdit
	autoUpdateCB *walk.CheckBox
}

func validateLocalPath(raw string) (string, string) {
	resolved := fsutil.ResolvePath(raw, "")
	if resolved == "" {
		return "", "请选择本地配置文件"
	}
	switch strings.ToLower(filepath.Ext(resolved)) {
	case ".url", ".lnk", ".website":
		return "", "不支持导入快捷方式文件"
	}
	fi, err := os.Stat(resolved)
	if err != nil || fi.IsDir() {
		return "", "文件路径无效或文件不存在"
	}
	return resolved, ""
}

func stripIntervalUnit(raw string) string {
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "天"))
}

func parseIntervalText(raw string, fallback int) int {
	v, err := strconv.Atoi(stripIntervalUnit(raw))
	if err != nil || v < 1 {
		v = fallback
	}
	return min(max(v, 1), domain.MaxUpdateInterval)
}

func (e *Engine) ShowProfileInfoEditor(origin domain.ActionOrigin, current domain.ProfileInfo) (domain.ProfileInfo, bool) {
	title := "添加配置文件"
	if current.IsEdit {
		title = "编辑配置"
	}

	isRemote := current.IsRemote
	localPath := fsutil.TrimQuotesAndSpace(current.FilePath)
	if !current.IsEdit && !isRemote && localPath == "" {
		isRemote = true
	}

	displayInterval := domain.DefaultUpdateInterval
	if current.Interval >= 1 {
		displayInterval = min(current.Interval, domain.MaxUpdateInterval)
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
		Width:         420,
		AcceptBtnText: "确定",
		OnReady:       form.onReady,
		Widgets:       form.widgets(),
		OnAccept:      form.onAccept,
	})

	return form.result, accepted
}

func (f *profileInfoEditorForm) onReady(dlg *walk.Dialog) {
	f.activeDlg = dlg
	f.intervalEdit.FocusedChanged().Attach(f.onIntervalFocusedChanged)
	f.applyModeUI()

	dlg.Starting().Attach(func() {
		f.nameEdit.SetFocus()
		f.nameEdit.SetTextSelection(0, len([]rune(f.nameEdit.Text())))
	})
}

func (f *profileInfoEditorForm) widgets() []Widget {
	labelGap := Margins{Left: 6}

	return []Widget{
		Composite{
			Layout: Grid{Columns: 2, MarginsZero: true},
			Children: []Widget{
				Label{
					Text:    "选择类型",
					Enabled: !f.isEdit,
				},
				Composite{
					Layout:  HBox{Margins: labelGap, Spacing: 8},
					Enabled: !f.isEdit,
					Children: []Widget{
						RadioButtonGroup{
							Buttons: []RadioButton{
								{
									AssignTo:  &f.radioRemote,
									Text:      "远程订阅",
									MinSize:   Size{Width: 70},
									MaxSize:   Size{Width: 70},
									OnClicked: func() { f.switchMode(true) },
								},
								{
									AssignTo:  &f.radioLocal,
									Text:      "本地导入",
									MinSize:   Size{Width: 70},
									MaxSize:   Size{Width: 70},
									OnClicked: func() { f.switchMode(false) },
								},
							},
						},
						HSpacer{},
					},
				},

				Label{
					Text: "显示名称",
				},
				Composite{
					Layout: HBox{Margins: labelGap, Spacing: 30},
					Children: []Widget{
						LineEdit{
							AssignTo: &f.nameEdit,
							Text:     f.result.Name,
						},
						Composite{
							Layout:  HBox{MarginsZero: true, Spacing: 4},
							MinSize: Size{Width: 120},
							MaxSize: Size{Width: 120},
							Children: []Widget{
								CheckBox{
									AssignTo:         &f.autoUpdateCB,
									Text:             "自动更新",
									Checked:          f.initAutoUpdate,
									MinSize:          Size{Width: 68},
									MaxSize:          Size{Width: 68},
									OnCheckedChanged: f.syncIntervalInputEnabled,
								},
								LineEdit{
									AssignTo: &f.intervalEdit,
									Text:     fmt.Sprintf("%d 天", f.displayInterval),
									MinSize:  Size{Width: 48},
									MaxSize:  Size{Width: 48},
								},
							},
						},
					},
				},

				Label{
					AssignTo: &f.sourceLabel,
					Text:     "订阅链接",
				},
				Composite{
					Layout: HBox{Margins: labelGap},
					Children: []Widget{
						LineEdit{
							AssignTo:          &f.sourceEdit,
							OnTextChanged:     f.onSourceTextChanged,
							OnEditingFinished: f.onSourceEditingFinished,
						},
						PushButton{
							AssignTo:  &f.sourceBtn,
							Text:      "粘贴",
							MinSize:   Size{Width: 48},
							MaxSize:   Size{Width: 48},
							OnClicked: f.onSourceAction,
						},
					},
				},
			},
		},
	}
}

func (f *profileInfoEditorForm) onIntervalFocusedChanged() {
	if f.intervalEdit.Focused() {
		raw := stripIntervalUnit(f.intervalEdit.Text())
		_ = f.intervalEdit.SetText(raw)
		f.intervalEdit.SetTextSelection(0, len([]rune(raw)))
		return
	}
	v := parseIntervalText(f.intervalEdit.Text(), f.displayInterval)
	f.displayInterval = v
	_ = f.intervalEdit.SetText(fmt.Sprintf("%d 天", v))
}

func (f *profileInfoEditorForm) switchMode(remote bool) {
	if f.isEdit || f.isRemote == remote {
		return
	}
	if f.isRemote {
		f.remoteURL = f.sourceEdit.Text()
	} else {
		f.localPath = fsutil.TrimQuotesAndSpace(f.sourceEdit.Text())
	}
	f.isRemote = remote
	f.applyModeUI()
}

func (f *profileInfoEditorForm) applyModeUI() {
	if f.isRemote {
		f.radioRemote.SetChecked(true)
	} else {
		f.radioLocal.SetChecked(true)
	}

	labelText, btnText, editText := "文件路径", "浏览", f.localPath
	if f.isRemote {
		labelText, btnText, editText = "订阅链接", "粘贴", f.remoteURL
	}

	sourceEnabled := !f.isEdit || f.isRemote
	_ = f.sourceLabel.SetText(labelText)
	f.sourceLabel.SetEnabled(sourceEnabled)
	_ = f.sourceEdit.SetText(editText)
	f.sourceEdit.SetEnabled(sourceEnabled)
	_ = f.sourceBtn.SetText(btnText)
	f.sourceBtn.SetEnabled(sourceEnabled)

	f.autoUpdateCB.SetEnabled(f.isRemote)
	f.syncIntervalInputEnabled()
}

func (f *profileInfoEditorForm) syncIntervalInputEnabled() {
	f.intervalEdit.SetEnabled(f.isRemote && f.autoUpdateCB.Checked())
}

func (f *profileInfoEditorForm) onSourceTextChanged() {
	if f.isEdit || f.isRemote {
		return
	}
	f.localPath = fsutil.TrimQuotesAndSpace(f.sourceEdit.Text())
	if strings.TrimSpace(f.nameEdit.Text()) != "" {
		return
	}
	if resolved, errMsg := validateLocalPath(f.localPath); errMsg == "" {
		f.tryAutoFillLocalName(resolved)
	}
}

func (f *profileInfoEditorForm) onSourceEditingFinished() {
	if f.isEdit || f.isRemote {
		return
	}
	raw := f.sourceEdit.Text()
	if cleaned := fsutil.TrimQuotesAndSpace(raw); cleaned != raw {
		_ = f.sourceEdit.SetText(cleaned)
	}
}

func (f *profileInfoEditorForm) tryAutoFillLocalName(path string) {
	if strings.TrimSpace(f.nameEdit.Text()) != "" {
		return
	}
	base := filepath.Base(path)
	if stem := strings.TrimSuffix(base, filepath.Ext(base)); stem != "" {
		_ = f.nameEdit.SetText(stem)
	}
}

func (f *profileInfoEditorForm) setValidatedLocalPath(resolved string) {
	f.tryAutoFillLocalName(resolved)
	f.localPath = resolved
	if f.sourceEdit.Text() != resolved {
		_ = f.sourceEdit.SetText(resolved)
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
	firstLine, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if firstLine = strings.TrimSpace(firstLine); firstLine == "" {
		return
	}
	f.remoteURL = firstLine
	_ = f.sourceEdit.SetText(firstLine)
	f.sourceEdit.SetFocus()
}

func (f *profileInfoEditorForm) browseLocalFile() {
	selectedPath, ok := RunOpenYAMLFileDialog(f.activeDlg)
	if !ok || selectedPath == "" {
		return
	}
	resolved, errMsg := validateLocalPath(selectedPath)
	if errMsg != "" {
		RunErrorDialog(f.activeDlg, f.title, errMsg)
		return
	}
	f.setValidatedLocalPath(resolved)
}

func (f *profileInfoEditorForm) onAccept(dlg *walk.Dialog) bool {
	if !f.isRemote {
		if !f.isEdit {
			resolved, errMsg := validateLocalPath(f.sourceEdit.Text())
			if errMsg != "" {
				f.sourceEdit.SetFocus()
				RunErrorDialog(dlg, f.title, errMsg)
				return false
			}
			f.setValidatedLocalPath(resolved)
		}
		f.result.FilePath = f.localPath
	}

	inputName := strings.TrimSpace(f.nameEdit.Text())
	if inputName == "" {
		f.nameEdit.SetFocus()
		RunErrorDialog(dlg, f.title, "显示名称不能为空")
		return false
	}

	f.result.Name = inputName
	f.result.IsRemote = f.isRemote

	if f.isRemote {
		inputURL := strings.TrimSpace(f.sourceEdit.Text())
		if !netutil.IsValidHTTPURL(inputURL) {
			f.sourceEdit.SetFocus()
			RunErrorDialog(dlg, f.title, "请输入有效的 HTTP/HTTPS 订阅链接")
			return false
		}
		f.result.URL = inputURL
		f.result.FilePath = ""
		f.result.AutoUpdate = f.autoUpdateCB.Checked()
		f.result.Interval = parseIntervalText(f.intervalEdit.Text(), f.displayInterval)
		return true
	}

	f.result.URL = ""
	f.result.AutoUpdate = false
	f.result.Interval = 0
	return true
}
