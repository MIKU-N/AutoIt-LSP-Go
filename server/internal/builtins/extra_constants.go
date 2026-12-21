package builtins

import (
	"fmt"
	"strings"
)

type extraConstantSpec struct {
	Name            string
	Value           string
	Detail          string
	Description     string
	RequiredInclude string
}

// curatedExtraConstants supplements the embedded builtins dataset with everyday
// official AutoIt3 global constants (from GUIConstantsEx.au3, AutoItConstants.au3,
// ColorConstants.au3, ButtonConstants.au3, and WindowsConstants.au3) so completion,
// auto-include, hover, Quick Fix, and offline Go to Definition work reliably even
// without a local Windows AutoIt3 installation.
//
// Entries are merged only when not already present in builtins.json.gz (never
// overwriting existing entries).
var curatedExtraConstants = []extraConstantSpec{
	// --- GUIConstantsEx.au3: GUI Events ---
	{Name: "$GUI_EVENT_CLOSE", Value: "-3", Detail: "GUI Event Constant", Description: "Dialog box is being closed.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_EVENT_MINIMIZE", Value: "-4", Detail: "GUI Event Constant", Description: "Dialog box has been minimized.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_EVENT_RESTORE", Value: "-5", Detail: "GUI Event Constant", Description: "Dialog box has been restored.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_EVENT_MAXIMIZE", Value: "-6", Detail: "GUI Event Constant", Description: "Dialog box has been maximized.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_EVENT_PRIMARYDOWN", Value: "-7", Detail: "GUI Event Constant", Description: "Primary mouse button was pressed.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_EVENT_PRIMARYUP", Value: "-8", Detail: "GUI Event Constant", Description: "Primary mouse button was released.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_EVENT_SECONDARYDOWN", Value: "-9", Detail: "GUI Event Constant", Description: "Secondary mouse button was pressed.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_EVENT_SECONDARYUP", Value: "-10", Detail: "GUI Event Constant", Description: "Secondary mouse button was released.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_EVENT_MOUSEMOVE", Value: "-11", Detail: "GUI Event Constant", Description: "Mouse cursor has moved.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_EVENT_RESIZED", Value: "-12", Detail: "GUI Event Constant", Description: "Dialog box has been resized.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_EVENT_DROPPED", Value: "-13", Detail: "GUI Event Constant", Description: "A drag and drop action has ended.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_EVENT_NONE", Value: "0", Detail: "GUI Event Constant", Description: "No GUI event.", RequiredInclude: "GUIConstantsEx.au3"},

	// --- GUIConstantsEx.au3: Control States ---
	{Name: "$GUI_AVISTOP", Value: "0", Detail: "GUI State Constant", Description: "Stops the AVI animation.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_AVISTART", Value: "1", Detail: "GUI State Constant", Description: "Starts the AVI animation.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_AVICLOSE", Value: "2", Detail: "GUI State Constant", Description: "Closes the AVI animation.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_CHECKED", Value: "1", Detail: "GUI State Constant", Description: "Radio, Checkbox, or ListViewItem will be checked.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_INDETERMINATE", Value: "2", Detail: "GUI State Constant", Description: "Checkbox will be in indeterminate (greyed) state.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_UNCHECKED", Value: "4", Detail: "GUI State Constant", Description: "Radio, Checkbox, or ListViewItem will be unchecked.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DROPACCEPTED", Value: "8", Detail: "GUI State Constant", Description: "Control will accept drag and drop.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_NODROPACCEPTED", Value: "4096", Detail: "GUI State Constant", Description: "Control will not accept drag and drop.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_ACCEPTFILES", Value: "8", Detail: "GUI State Constant", Description: "Control will accept dropped files.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_SHOW", Value: "16", Detail: "GUI State Constant", Description: "Control will be visible.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_HIDE", Value: "32", Detail: "GUI State Constant", Description: "Control will not be visible.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_ENABLE", Value: "64", Detail: "GUI State Constant", Description: "Control will be enabled.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DISABLE", Value: "128", Detail: "GUI State Constant", Description: "Control will be disabled (greyed out).", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_FOCUS", Value: "256", Detail: "GUI State Constant", Description: "Control will be given input or selected focus.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_NOFOCUS", Value: "8192", Detail: "GUI State Constant", Description: "Control will not be given focus.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DEFBUTTON", Value: "512", Detail: "GUI State Constant", Description: "Control will be set as the default button on the window.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_EXPAND", Value: "1024", Detail: "GUI State Constant", Description: "TreeViewItem will expand its children.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_ONTOP", Value: "2048", Detail: "GUI State Constant", Description: "Control will have the on-top attribute for the window.", RequiredInclude: "GUIConstantsEx.au3"},

	// --- GUIConstantsEx.au3: Font & Background ---
	{Name: "$GUI_FONTITALIC", Value: "2", Detail: "GUI Font Constant", Description: "Italic font attribute.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_FONTUNDER", Value: "4", Detail: "GUI Font Constant", Description: "Underlined font attribute.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_FONTSTRIKE", Value: "8", Detail: "GUI Font Constant", Description: "Strikethrough font attribute.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_BKCOLOR_DEFAULT", Value: "-1", Detail: "GUI Background Constant", Description: "Default background color for a control.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_BKCOLOR_TRANSPARENT", Value: "-2", Detail: "GUI Background Constant", Description: "Transparent background color for a control.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_BKCOLOR_LV_ALTERNATE", Value: "0xFE000000", Detail: "GUI Background Constant", Description: "Alternate row background color for a ListView control.", RequiredInclude: "GUIConstantsEx.au3"},

	// --- GUIConstantsEx.au3: Resizing / Docking ---
	{Name: "$GUI_DOCKAUTO", Value: "0x0001", Detail: "GUI Resizing Constant", Description: "Control size and position scale proportionally with window resize.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKLEFT", Value: "0x0002", Detail: "GUI Resizing Constant", Description: "Left side of control is docked to the left border.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKRIGHT", Value: "0x0004", Detail: "GUI Resizing Constant", Description: "Right side of control is docked to the right border.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKHCENTER", Value: "0x0008", Detail: "GUI Resizing Constant", Description: "Control stays horizontally centered.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKTOP", Value: "0x0020", Detail: "GUI Resizing Constant", Description: "Top of control is docked to the top border.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKBOTTOM", Value: "0x0040", Detail: "GUI Resizing Constant", Description: "Bottom of control is docked to the bottom border.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKVCENTER", Value: "0x0080", Detail: "GUI Resizing Constant", Description: "Control stays vertically centered.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKWIDTH", Value: "0x0100", Detail: "GUI Resizing Constant", Description: "Control width does not change on resize.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKHEIGHT", Value: "0x0200", Detail: "GUI Resizing Constant", Description: "Control height does not change on resize.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKSIZE", Value: "0x0300", Detail: "GUI Resizing Constant", Description: "Control width and height do not change ($GUI_DOCKWIDTH + $GUI_DOCKHEIGHT).", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKMENUBAR", Value: "0x0220", Detail: "GUI Resizing Constant", Description: "Control docked at top with fixed height ($GUI_DOCKTOP + $GUI_DOCKHEIGHT).", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKSTATEBAR", Value: "0x0240", Detail: "GUI Resizing Constant", Description: "Control docked at bottom with fixed height ($GUI_DOCKBOTTOM + $GUI_DOCKHEIGHT).", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKALL", Value: "0x0322", Detail: "GUI Resizing Constant", Description: "Control position and size remain fixed ($GUI_DOCKLEFT + $GUI_DOCKTOP + $GUI_DOCKWIDTH + $GUI_DOCKHEIGHT).", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKBORDERS", Value: "0x0066", Detail: "GUI Resizing Constant", Description: "Control anchored to all four borders ($GUI_DOCKLEFT + $GUI_DOCKTOP + $GUI_DOCKRIGHT + $GUI_DOCKBOTTOM).", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_DOCKNONE", Value: "0x0000", Detail: "GUI Resizing Constant", Description: "Reset control resizing to the default GUI mode.", RequiredInclude: "GUIConstantsEx.au3"},

	// --- GUIConstantsEx.au3: Default Styles & Messages ---
	{Name: "$GUI_SS_DEFAULT_GUI", Value: "0x80CA0000", Detail: "GUI Style Constant", Description: "Default GUI window style: BitOR($WS_MINIMIZEBOX, $WS_CAPTION, $WS_POPUP, $WS_SYSMENU).", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_RUNDEFMSG", Value: `"GUI_RUNDEFMSG"`, Detail: "GUI Message Constant", Description: "Return value from GUIRegisterMsg handler to continue default AutoIt message processing.", RequiredInclude: "GUIConstantsEx.au3"},
	{Name: "$GUI_WS_EX_PARENTDRAG", Value: "0x00100000", Detail: "GUI Extended Style Constant", Description: "Allow dragging the parent GUI window by dragging this Label or Pic control.", RequiredInclude: "GUIConstantsEx.au3"},

	// --- AutoItConstants.au3: Run / Stdio ---
	{Name: "$STDIN_CHILD", Value: "0x1", Detail: "Run Stdio Constant", Description: "Provide a handle to the child's STDIN stream.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$STDOUT_CHILD", Value: "0x2", Detail: "Run Stdio Constant", Description: "Provide a handle to the child's STDOUT stream.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$STDERR_CHILD", Value: "0x4", Detail: "Run Stdio Constant", Description: "Provide a handle to the child's STDERR stream.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$STDERR_MERGED", Value: "0x8", Detail: "Run Stdio Constant", Description: "Provide the same handle for STDOUT and STDERR.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$STDIO_INHERIT_PARENT", Value: "0x10", Detail: "Run Stdio Constant", Description: "Provide the child with the parent's STDIO streams.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$RUN_CREATE_NEW_CONSOLE", Value: "0x00010000", Detail: "Run Flag Constant", Description: "Create a new console window for the child process.", RequiredInclude: "AutoItConstants.au3"},

	// --- AutoItConstants.au3: UBound ---
	{Name: "$UBOUND_DIMENSIONS", Value: "0", Detail: "UBound Constant", Description: "Total number of dimensions in an array.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$UBOUND_ROWS", Value: "1", Detail: "UBound Constant", Description: "Size of the first dimension (number of rows).", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$UBOUND_COLUMNS", Value: "2", Detail: "UBound Constant", Description: "Size of the second dimension (number of columns).", RequiredInclude: "AutoItConstants.au3"},

	// --- AutoItConstants.au3: Opt / Coordinate Modes ---
	{Name: "$OPT_COORDSRELATIVE", Value: "0", Detail: "Opt Constant", Description: "Relative coordinates to the active window.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$OPT_COORDSABSOLUTE", Value: "1", Detail: "Opt Constant", Description: "Absolute screen coordinates (default).", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$OPT_COORDSCLIENT", Value: "2", Detail: "Opt Constant", Description: "Relative coordinates to the client area of the active window.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$OPT_ERRORSILENT", Value: "0", Detail: "Opt Constant", Description: "Silent error mode (returns silently without fatal message).", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$OPT_ERRORFATAL", Value: "1", Detail: "Opt Constant", Description: "Fatal error mode (default).", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$OPT_CAPSNOSTORE", Value: "0", Detail: "Opt Constant", Description: "Do not store/restore CapsLock state before Send().", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$OPT_CAPSSTORE", Value: "1", Detail: "Opt Constant", Description: "Store and restore CapsLock state around Send() (default).", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$OPT_MATCHSTART", Value: "1", Detail: "Opt Constant", Description: "Match window title from the start (default).", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$OPT_MATCHANY", Value: "2", Detail: "Opt Constant", Description: "Match any substring in the window title.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$OPT_MATCHEXACT", Value: "3", Detail: "Opt Constant", Description: "Exact window title match.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$OPT_MATCHADVANCED", Value: "4", Detail: "Opt Constant", Description: "Advanced window title match mode.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$OPT_MATCHCOMPLETE", Value: "-1", Detail: "Opt Constant", Description: "Case-insensitive window title match from the start.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$OPT_MATCHNOCASE", Value: "-2", Detail: "Opt Constant", Description: "Case-insensitive substring window title match.", RequiredInclude: "AutoItConstants.au3"},

	// --- AutoItConstants.au3: Send / Shutdown / Mouse / Window / Process / Tip / Dialog ---
	{Name: "$SEND_DEFAULT", Value: "0", Detail: "Send Constant", Description: "Text contains special characters like + and ! for Shift and Alt keys.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$SEND_RAW", Value: "1", Detail: "Send Constant", Description: "Keys are sent raw without interpreting special characters.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$SD_LOGOFF", Value: "0", Detail: "Shutdown Constant", Description: "Logoff the current user.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$SD_SHUTDOWN", Value: "1", Detail: "Shutdown Constant", Description: "Shutdown the system.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$SD_REBOOT", Value: "2", Detail: "Shutdown Constant", Description: "Reboot the system.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$SD_FORCE", Value: "4", Detail: "Shutdown Constant", Description: "Force processes to terminate.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$SD_POWERDOWN", Value: "8", Detail: "Shutdown Constant", Description: "Power down the system.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$SD_FORCEHUNG", Value: "16", Detail: "Shutdown Constant", Description: "Force hung processes to terminate.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$SD_STANDBY", Value: "32", Detail: "Shutdown Constant", Description: "Put the system into standby/sleep.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$SD_HIBERNATE", Value: "64", Detail: "Shutdown Constant", Description: "Hibernate the system.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$MOUSE_CLICK_LEFT", Value: `"left"`, Detail: "Mouse Constant", Description: "Left mouse button.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$MOUSE_CLICK_RIGHT", Value: `"right"`, Detail: "Mouse Constant", Description: "Right mouse button.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$MOUSE_CLICK_MIDDLE", Value: `"middle"`, Detail: "Mouse Constant", Description: "Middle mouse button.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$MOUSE_CLICK_MAIN", Value: `"main"`, Detail: "Mouse Constant", Description: "Main mouse button (respects system button swap).", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$MOUSE_CLICK_MENU", Value: `"menu"`, Detail: "Mouse Constant", Description: "Menu mouse button (respects system button swap).", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$MOUSE_CLICK_PRIMARY", Value: `"primary"`, Detail: "Mouse Constant", Description: "Primary mouse button.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$MOUSE_CLICK_SECONDARY", Value: `"secondary"`, Detail: "Mouse Constant", Description: "Secondary mouse button.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$WIN_STATE_EXISTS", Value: "1", Detail: "WinGetState Constant", Description: "Window exists.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$WIN_STATE_VISIBLE", Value: "2", Detail: "WinGetState Constant", Description: "Window is visible.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$WIN_STATE_ENABLED", Value: "4", Detail: "WinGetState Constant", Description: "Window is enabled.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$WIN_STATE_ACTIVE", Value: "8", Detail: "WinGetState Constant", Description: "Window is active.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$WIN_STATE_MINIMIZED", Value: "16", Detail: "WinGetState Constant", Description: "Window is minimized.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$WIN_STATE_MAXIMIZED", Value: "32", Detail: "WinGetState Constant", Description: "Window is maximized.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$TIP_NOICON", Value: "0", Detail: "ToolTip/TrayTip Constant", Description: "No icon.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$TIP_INFOICON", Value: "1", Detail: "ToolTip/TrayTip Constant", Description: "Info icon.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$TIP_WARNINGICON", Value: "2", Detail: "ToolTip/TrayTip Constant", Description: "Warning icon.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$TIP_ERRORICON", Value: "3", Detail: "ToolTip/TrayTip Constant", Description: "Error icon.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$TIP_NOSOUND", Value: "16", Detail: "TrayTip Constant", Description: "Disable the notification sound.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$TIP_BALLOON", Value: "1", Detail: "ToolTip Constant", Description: "Display as a balloon tip.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$TIP_CENTER", Value: "2", Detail: "ToolTip Constant", Description: "Center the tip at the x,y coordinates.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$TIP_FORCEVISIBLE", Value: "4", Detail: "ToolTip Constant", Description: "Force the tip to remain visible on screen.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$PROCESS_STATS_MEMORY", Value: "0", Detail: "ProcessGetStats Constant", Description: "Return memory information.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$PROCESS_STATS_IO", Value: "1", Detail: "ProcessGetStats Constant", Description: "Return I/O information.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$PROCESS_LOW", Value: "0", Detail: "ProcessSetPriority Constant", Description: "Idle/Low process priority.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$PROCESS_BELOWNORMAL", Value: "1", Detail: "ProcessSetPriority Constant", Description: "Below Normal process priority.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$PROCESS_NORMAL", Value: "2", Detail: "ProcessSetPriority Constant", Description: "Normal process priority.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$PROCESS_ABOVENORMAL", Value: "3", Detail: "ProcessSetPriority Constant", Description: "Above Normal process priority.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$PROCESS_HIGH", Value: "4", Detail: "ProcessSetPriority Constant", Description: "High process priority.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$PROCESS_REALTIME", Value: "5", Detail: "ProcessSetPriority Constant", Description: "Realtime process priority.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$DLG_CENTERONTOP", Value: "0", Detail: "Dialog Constant", Description: "Center dialog on screen and keep on top.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$DLG_NOTITLE", Value: "1", Detail: "Dialog Constant", Description: "Titleless dialog window.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$DLG_NOTONTOP", Value: "2", Detail: "Dialog Constant", Description: "Do not keep dialog on top.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$DLG_TEXTLEFT", Value: "4", Detail: "Dialog Constant", Description: "Left-justify dialog text.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$DLG_TEXTRIGHT", Value: "8", Detail: "Dialog Constant", Description: "Right-justify dialog text.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$DLG_MOVEABLE", Value: "16", Detail: "Dialog Constant", Description: "Allow moving the dialog window.", RequiredInclude: "AutoItConstants.au3"},
	{Name: "$DLG_TEXTVCENTER", Value: "32", Detail: "Dialog Constant", Description: "Vertically center dialog text.", RequiredInclude: "AutoItConstants.au3"},

	// --- ColorConstants.au3 ---
	{Name: "$COLOR_BLACK", Value: "0x000000", Detail: "Color Constant", Description: "RGB color Black (0x000000).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_WHITE", Value: "0xFFFFFF", Detail: "Color Constant", Description: "RGB color White (0xFFFFFF).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_RED", Value: "0xFF0000", Detail: "Color Constant", Description: "RGB color Red (0xFF0000).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_GREEN", Value: "0x008000", Detail: "Color Constant", Description: "RGB color Green (0x008000).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_LIME", Value: "0x00FF00", Detail: "Color Constant", Description: "RGB color Lime (0x00FF00).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_BLUE", Value: "0x0000FF", Detail: "Color Constant", Description: "RGB color Blue (0x0000FF).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_YELLOW", Value: "0xFFFF00", Detail: "Color Constant", Description: "RGB color Yellow (0xFFFF00).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_CYAN", Value: "0x00FFFF", Detail: "Color Constant", Description: "RGB color Cyan (0x00FFFF).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_AQUA", Value: "0x00FFFF", Detail: "Color Constant", Description: "RGB color Aqua (0x00FFFF).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_MAGENTA", Value: "0xFF00FF", Detail: "Color Constant", Description: "RGB color Magenta (0xFF00FF).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_FUCHSIA", Value: "0xFF00FF", Detail: "Color Constant", Description: "RGB color Fuchsia (0xFF00FF).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_GRAY", Value: "0x808080", Detail: "Color Constant", Description: "RGB color Gray (0x808080).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_SILVER", Value: "0xC0C0C0", Detail: "Color Constant", Description: "RGB color Silver (0xC0C0C0).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_MAROON", Value: "0x800000", Detail: "Color Constant", Description: "RGB color Maroon (0x800000).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_OLIVE", Value: "0x808000", Detail: "Color Constant", Description: "RGB color Olive (0x808000).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_NAVY", Value: "0x000080", Detail: "Color Constant", Description: "RGB color Navy (0x000080).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_PURPLE", Value: "0x800080", Detail: "Color Constant", Description: "RGB color Purple (0x800080).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_TEAL", Value: "0x008080", Detail: "Color Constant", Description: "RGB color Teal (0x008080).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_ORANGE", Value: "0xFFA500", Detail: "Color Constant", Description: "RGB color Orange (0xFFA500).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_SKYBLUE", Value: "0x87CEEB", Detail: "Color Constant", Description: "RGB color Sky Blue (0x87CEEB).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_MEDGRAY", Value: "0xA0A0A4", Detail: "Color Constant", Description: "RGB color Medium Gray (0xA0A0A4).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_CREAM", Value: "0xFFFBF0", Detail: "Color Constant", Description: "RGB color Cream (0xFFFBF0).", RequiredInclude: "ColorConstants.au3"},
	{Name: "$COLOR_MONEYGREEN", Value: "0xC0DCC0", Detail: "Color Constant", Description: "RGB color Money Green (0xC0DCC0).", RequiredInclude: "ColorConstants.au3"},

	// --- ButtonConstants.au3 (supplementing missing entries) ---
	{Name: "$BS_PUSHBUTTON", Value: "0x0000", Detail: "Button Style Constant", Description: "Creates a standard push button that posts a WM_COMMAND message when clicked.", RequiredInclude: "ButtonConstants.au3"},
	{Name: "$BS_DEFPUSHBUTTON", Value: "0x0001", Detail: "Button Style Constant", Description: "Creates a default push button with a heavy black border.", RequiredInclude: "ButtonConstants.au3"},
	{Name: "$BS_CHECKBOX", Value: "0x0002", Detail: "Button Style Constant", Description: "Creates a small empty check box with text.", RequiredInclude: "ButtonConstants.au3"},
	{Name: "$BS_AUTOCHECKBOX", Value: "0x0003", Detail: "Button Style Constant", Description: "Creates a check box that automatically toggles state when clicked.", RequiredInclude: "ButtonConstants.au3"},
	{Name: "$BS_RADIOBUTTON", Value: "0x0004", Detail: "Button Style Constant", Description: "Creates a small circle with text.", RequiredInclude: "ButtonConstants.au3"},
	{Name: "$BS_GROUPBOX", Value: "0x0007", Detail: "Button Style Constant", Description: "Creates a rectangle in which other controls can be grouped.", RequiredInclude: "ButtonConstants.au3"},
	{Name: "$BS_AUTORADIOBUTTON", Value: "0x0009", Detail: "Button Style Constant", Description: "Creates a radio button that automatically toggles selection in its group.", RequiredInclude: "ButtonConstants.au3"},

	// --- StringConstants.au3 (fallback if ever absent) ---
	{Name: "$SE_UTF16", Value: "0", Detail: "String Encoding Constant", Description: "UTF-16 string encoding.", RequiredInclude: "StringConstants.au3"},
	{Name: "$SE_UTF8", Value: "1", Detail: "String Encoding Constant", Description: "UTF-8 string encoding.", RequiredInclude: "StringConstants.au3"},

	// --- WindowsConstants.au3 (fallback if ever absent) ---
	{Name: "$WS_CAPTION", Value: "0x00C00000", Detail: "Window Style Constant", Description: "Creates a window that has a title bar.", RequiredInclude: "WindowsConstants.au3"},
	{Name: "$WS_SYSMENU", Value: "0x00080000", Detail: "Window Style Constant", Description: "Creates a window that has a window menu on its title bar.", RequiredInclude: "WindowsConstants.au3"},
	{Name: "$WS_MINIMIZEBOX", Value: "0x00020000", Detail: "Window Style Constant", Description: "Creates a window that has a minimize button.", RequiredInclude: "WindowsConstants.au3"},
	{Name: "$WS_MAXIMIZEBOX", Value: "0x00010000", Detail: "Window Style Constant", Description: "Creates a window that has a maximize button.", RequiredInclude: "WindowsConstants.au3"},
	{Name: "$WS_SIZEBOX", Value: "0x00040000", Detail: "Window Style Constant", Description: "Creates a window that has a sizing border.", RequiredInclude: "WindowsConstants.au3"},
	{Name: "$WS_POPUP", Value: "0x80000000", Detail: "Window Style Constant", Description: "Creates a pop-up window.", RequiredInclude: "WindowsConstants.au3"},
	{Name: "$WS_CHILD", Value: "0x40000000", Detail: "Window Style Constant", Description: "Creates a child window.", RequiredInclude: "WindowsConstants.au3"},
	{Name: "$WS_VISIBLE", Value: "0x10000000", Detail: "Window Style Constant", Description: "Creates a window that is initially visible.", RequiredInclude: "WindowsConstants.au3"},
	{Name: "$WS_DISABLED", Value: "0x08000000", Detail: "Window Style Constant", Description: "Creates a window that is initially disabled.", RequiredInclude: "WindowsConstants.au3"},
	{Name: "$WS_VSCROLL", Value: "0x00200000", Detail: "Window Style Constant", Description: "Creates a window that has a vertical scroll bar.", RequiredInclude: "WindowsConstants.au3"},
	{Name: "$WS_HSCROLL", Value: "0x00100000", Detail: "Window Style Constant", Description: "Creates a window that has a horizontal scroll bar.", RequiredInclude: "WindowsConstants.au3"},
	{Name: "$WS_EX_TOPMOST", Value: "0x00000008", Detail: "Extended Window Style Constant", Description: "Window should be placed above all non-topmost windows.", RequiredInclude: "WindowsConstants.au3"},
	{Name: "$WS_EX_ACCEPTFILES", Value: "0x00000010", Detail: "Extended Window Style Constant", Description: "Window accepts drag-and-drop files.", RequiredInclude: "WindowsConstants.au3"},
	{Name: "$WS_EX_TOOLWINDOW", Value: "0x00000080", Detail: "Extended Window Style Constant", Description: "Creates a floating toolbar window with a shorter title bar.", RequiredInclude: "WindowsConstants.au3"},
}

const completionKindConstant = 21

// mergeExtraConstants appends curated official AutoIt3 constants into ds.Hovers
// and ds.Completions whenever they are not already present (case-insensitive),
// without overwriting any existing entries.
func mergeExtraConstants(ds *dataset) {
	if ds == nil {
		return
	}

	existingHov := make(map[string]struct{}, len(ds.Hovers))
	for i := range ds.Hovers {
		if k := strings.ToLower(ds.Hovers[i].Name); k != "" {
			existingHov[k] = struct{}{}
		}
	}

	existingComp := make(map[string]struct{}, len(ds.Completions))
	for i := range ds.Completions {
		if k := strings.ToLower(ds.Completions[i].Label); k != "" {
			existingComp[k] = struct{}{}
		}
	}

	for _, c := range curatedExtraConstants {
		key := strings.ToLower(c.Name)
		if key == "" {
			continue
		}

		doc := formatExtraConstantDoc(c)
		sig := fmt.Sprintf("Global Const %s = %s", c.Name, c.Value)

		if _, exists := existingHov[key]; !exists {
			existingHov[key] = struct{}{}
			ds.Hovers = append(ds.Hovers, HoverEntry{
				Name:            c.Name,
				Kind:            completionKindConstant,
				Signature:       sig,
				Documentation:   doc,
				Detail:          c.Detail,
				RequiredInclude: c.RequiredInclude,
			})
		}

		if _, exists := existingComp[key]; !exists {
			existingComp[key] = struct{}{}
			ds.Completions = append(ds.Completions, CompletionEntry{
				Label:           c.Name,
				Kind:            completionKindConstant,
				Detail:          c.Detail,
				Documentation:   doc,
				RequiredInclude: c.RequiredInclude,
			})
		}
	}
}

func formatExtraConstantDoc(c extraConstantSpec) string {
	var parts []string
	if c.Value != "" {
		parts = append(parts, fmt.Sprintf("`= %s`", c.Value))
	}
	if c.Description != "" {
		parts = append(parts, c.Description)
	}
	if c.RequiredInclude != "" {
		parts = append(parts, fmt.Sprintf("```autoit\n#include <%s>\n```", c.RequiredInclude))
	}
	return strings.Join(parts, "\n\n")
}
