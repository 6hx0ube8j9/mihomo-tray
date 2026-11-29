package ui

import (
	"mihomo-tray/internal/domain"
	
	"github.com/tailscale/walk"
	. "github.com/tailscale/walk/declarative"
)

func (e *Engine) ShowPortEditor(origin domain.ActionOrigin, defaultMixed, defaultSocks, defaultHttp int) (int, int, int, bool) {
	var finalMixed, finalSocks, finalHttp int
	var mixedEdit, socksEdit, httpEdit *walk.NumberEdit

	portLabel := func(name string) Label {
		return Label{Text: name + " 端口", Alignment: AlignHFarVCenter}
	}

	portNumberEdit := func(assign **walk.NumberEdit, val int) NumberEdit {
		return NumberEdit{
			AssignTo: assign,
			Value:    float64(val),
			MinValue: 0,
			MaxValue: 65535,
			Decimals: 0,
		}
	}

	res := e.RunModalEditor(origin, "editor_port", EditorConfig{	
		Title: "更改代理端口",
		Width: 260,
		Widgets: []Widget{
			Composite{
				Layout: Grid{Columns: 2, MarginsZero: true},
				Children: []Widget{
					portLabel("Mixed"),
					portNumberEdit(&mixedEdit, defaultMixed),

					portLabel("Socks"),
					portNumberEdit(&socksEdit, defaultSocks),

					portLabel("HTTP(S)"),
					portNumberEdit(&httpEdit, defaultHttp),
				},
			},
		},
		OnAccept: func(dlg *walk.Dialog) (bool, error) {
			mVal := int(mixedEdit.Value())
			sVal := int(socksEdit.Value())
			hVal := int(httpEdit.Value())

			var conflictEdit *walk.NumberEdit
			switch {
			case mVal > 0 && mVal == sVal:
				conflictEdit = socksEdit
			case mVal > 0 && mVal == hVal:
				conflictEdit = httpEdit
			case sVal > 0 && sVal == hVal:
				conflictEdit = httpEdit
			}

			if conflictEdit != nil {
				conflictEdit.SetFocus()
				RunErrorDialog(dlg, "端口冲突", "代理端口不能重复 (0 为禁用)")
				return false, nil
			}

			finalMixed = mVal
			finalSocks = sVal
			finalHttp = hVal
			return true, nil
		},
	})

	return finalMixed, finalSocks, finalHttp, res.Accepted
}
