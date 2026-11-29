package app

import "mihomo-tray/internal/domain"

type UIPort interface {
	ShowError(origin domain.ActionOrigin, title, message string)
	ShowNotification(title, message string)
	ShowConfirm(origin domain.ActionOrigin, title, message string) bool

	ShowProfileManager(state domain.UIState)
	OpenYAMLFileDialog(origin domain.ActionOrigin) (string, bool)
	ShowProfileInfoEditor(origin domain.ActionOrigin, title string, current domain.ProfileInfo) (next domain.ProfileInfo, ok bool)
	ShowPortEditor(origin domain.ActionOrigin, cMixed, cSocks, cHttp int) (nMixed, nSocks, nHttp int, ok bool)
	ShowControllerEditor(origin domain.ActionOrigin, current domain.ControllerSettings) (next domain.ControllerSettings, ok bool)

	Exit()
}
