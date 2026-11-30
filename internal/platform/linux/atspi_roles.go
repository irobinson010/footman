//go:build linux

package linux

import (
	"strings"
	"unicode"

	"github.com/irobinson010/footman/internal/platform"
)

// AT-SPI role numbers (AtspiRole in atspi-constants.h) the backend maps.
const (
	roleAlert           = 2
	roleCheckBox        = 7
	roleCheckMenuItem   = 8
	roleColorChooser    = 9
	roleComboBox        = 11
	roleDial            = 15
	roleDialog          = 16
	roleFileChooser     = 19
	roleFiller          = 20
	roleFontChooser     = 22
	roleFrame           = 23
	roleHTMLContainer   = 25
	roleIcon            = 26
	roleImage           = 27
	roleLabel           = 29
	roleList            = 31
	roleListItem        = 32
	roleMenu            = 33
	roleMenuItem        = 35
	roleOptionPane      = 36
	rolePageTab         = 37
	rolePanel           = 39
	rolePasswordText    = 40
	rolePushButton      = 43
	roleRadioButton     = 44
	roleRadioMenuItem   = 45
	roleScrollPane      = 49
	roleSlider          = 51
	roleSpinButton      = 52
	roleTearoffMenuItem = 59
	roleTerminal        = 60
	roleText            = 61
	roleToggleButton    = 62
	roleViewport        = 68
	roleWindow          = 69
	roleParagraph       = 73
	roleApplication     = 75
	roleEntry           = 79
	roleCaption         = 81
	roleDocumentFrame   = 82
	roleHeading         = 83
	rolePage            = 84
	roleSection         = 85
	roleForm            = 87
	roleLink            = 88
	roleTreeItem        = 91
	roleDocSpreadsheet  = 92
	roleDocPresentation = 93
	roleDocText         = 94
	roleDocWeb          = 95
	roleDocEmail        = 96
	roleListBox         = 98
	roleGrouping        = 99
	roleStatic          = 116
)

// AT-SPI state bit indexes (AtspiStateType).
const (
	stChecked   = 4
	stDefunct   = 6
	stEditable  = 7
	stEnabled   = 8
	stExpanded  = 10
	stFocusable = 11
	stFocused   = 12
	stMultiLine = 17
	stPressed   = 20
	stSelected  = 23
	stSensitive = 24
	stShowing   = 25
	stReadOnly  = 43
	stActive    = 1
)

// a11yStates is the two-word state bitset from Accessible.GetState.
type a11yStates []uint32

func (s a11yStates) has(bit int) bool {
	w := bit / 32
	return w < len(s) && s[w]&(1<<(uint(bit)%32)) != 0
}

// portable maps the bitset onto platform.State. Enabled is the enabled bit or
// the sensitive bit: GTK, Qt and Chromium set both, some set only one.
func (s a11yStates) portable() platform.State {
	var out platform.State
	set := func(bit int, st platform.State) {
		if s.has(bit) {
			out |= st
		}
	}
	set(stFocused, platform.StateFocused)
	set(stFocusable, platform.StateFocusable)
	set(stShowing, platform.StateShowing)
	set(stEditable, platform.StateEditable)
	set(stMultiLine, platform.StateMultiLine)
	set(stReadOnly, platform.StateReadOnly)
	set(stChecked, platform.StateChecked)
	set(stSelected, platform.StateSelected)
	set(stExpanded, platform.StateExpanded)
	if s.has(stEnabled) || s.has(stSensitive) {
		out |= platform.StateEnabled
	}
	return out
}

// mapRole turns an AT-SPI role into the portable role. Text and entry roles
// depend on the states: the same role number is a label in one toolkit and
// an editor in another.
func mapRole(role uint32, s a11yStates) platform.Role {
	multi := s.has(stMultiLine)
	switch role {
	case roleApplication:
		return platform.RoleApp
	case roleFrame, roleWindow:
		return platform.RoleWindow
	case roleDialog, roleAlert, roleFileChooser, roleColorChooser, roleFontChooser, roleOptionPane:
		return platform.RoleDialog
	case roleDocumentFrame, roleDocSpreadsheet, roleDocPresentation, roleDocText, roleDocWeb, roleDocEmail:
		return platform.RoleDocument
	case rolePanel, roleFiller, roleGrouping, roleSection, roleForm, rolePage, roleViewport, roleHTMLContainer:
		return platform.RoleGroup
	case roleLabel, roleStatic, roleParagraph, roleHeading, roleCaption:
		return platform.RoleText
	case roleText:
		switch {
		case multi:
			return platform.RoleTextArea
		case s.has(stEditable):
			return platform.RoleTextField
		}
		return platform.RoleText
	case roleEntry:
		if multi {
			return platform.RoleTextArea
		}
		return platform.RoleTextField
	case roleSpinButton:
		return platform.RoleTextField
	case rolePasswordText:
		return platform.RolePassword
	case roleTerminal:
		return platform.RoleTerminal
	case rolePushButton, roleToggleButton:
		return platform.RoleButton
	case roleLink:
		return platform.RoleLink
	case roleCheckBox:
		return platform.RoleCheckBox
	case roleRadioButton:
		return platform.RoleRadio
	case roleComboBox:
		return platform.RoleComboBox
	case roleMenu:
		return platform.RoleMenu
	case roleMenuItem, roleCheckMenuItem, roleRadioMenuItem, roleTearoffMenuItem:
		return platform.RoleMenuItem
	case rolePageTab:
		return platform.RoleTab
	case roleList, roleListBox:
		return platform.RoleList
	case roleListItem, roleTreeItem:
		return platform.RoleListItem
	case roleSlider, roleDial:
		return platform.RoleSlider
	case roleScrollPane:
		return platform.RoleScrollView
	case roleImage, roleIcon:
		return platform.RoleImage
	}
	return platform.RoleOther
}

// capsFromInterfaces maps Accessible.GetInterfaces onto capabilities.
func capsFromInterfaces(ifaces []string) platform.Capability {
	var c platform.Capability
	for _, i := range ifaces {
		switch strings.TrimPrefix(i, "org.a11y.atspi.") {
		case "Text":
			c |= platform.CapText
		case "EditableText":
			c |= platform.CapEditableText
		case "Action":
			c |= platform.CapAction
		case "Component":
			c |= platform.CapComponent
		case "Value":
			c |= platform.CapValue
		case "Selection":
			c |= platform.CapSelection
		}
	}
	return c
}

// chromiumLike reports whether a toolkit or app name is Chromium based:
// those apps build their page tree only when accessibility is forced or an
// assistive technology is detected. It matches whole words of the names
// (brave-browser, Brave-browser, com.brave.Browser, code, teams-for-linux).
func chromiumLike(names ...string) bool {
	for _, n := range names {
		for _, w := range strings.FieldsFunc(strings.ToLower(n), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}) {
			if strings.HasPrefix(w, "chrom") || chromiumWords[w] {
				return true
			}
		}
	}
	return false
}

var chromiumWords = map[string]bool{
	"brave": true, "electron": true, "msedge": true, "vivaldi": true, "opera": true,
	"code": true, "teams": true, "slack": true, "discord": true, "obsidian": true,
	"signal": true, "google": true,
}
