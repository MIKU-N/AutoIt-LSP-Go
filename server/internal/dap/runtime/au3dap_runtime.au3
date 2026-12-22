#include-once

; =============================================================================
; AutoIt-LSP-Go Embedded Pure-AutoIt3 Debug Runtime (DAP)
; - Opt("MustDeclareVars", 1) safe (all globals/locals explicitly declared)
; - Win32 Named Pipe IPC via kernel32.dll (UTF-8 newline-delimited JSON)
; - Supports breakpoints (line, conditional, hit-count, logpoints), stepping,
;   call stack, locals/globals/arrays/maps inspection, evaluate, setVariable,
;   ConsoleWrite mirroring, and ShellExecute(Wait)("runas"/"runasuser") /
;   RunAs(Wait) cross-user elevation handoff.
; =============================================================================

; --- Pipe & IPC state ---
Global $__au3dap_Pipe = Ptr(-1)
Global $__au3dap_Kernel32 = -1
Global $__au3dap_ReadBin = Binary("")

; --- Session state ---
Global $__au3dap_Initialized = False
Global $__au3dap_Connected = False
Global $__au3dap_Exited = False
Global $__au3dap_PipeName = ""
Global $__au3dap_Token = ""
Global $__au3dap_OrigEntry = ""
Global $__au3dap_ShadowEntry = ""
Global $__au3dap_OrigEntryNorm = ""
Global $__au3dap_ShadowEntryNorm = ""
Global $__au3dap_OrigDir = ""
Global $__au3dap_OrigName = ""
Global $__au3dap_FollowElevation = False

; --- Reentrancy & in-scope hook bridge ---
Global $__au3dap_InHook = False
Global $__au3dap_Op = 0
Global $__au3dap_Arg = ""
Global $__au3dap_Arg2 = ""
Global $__au3dap_Res = 0
Global $__au3dap_ResErr = 0
Global $__au3dap_TmpVal = 0
Global $__au3dap_MapExpTmp = 0

; --- Call stack ---
Global $__au3dap_Depth = 0
Global $__au3dap_StackCap = 64
Global $__au3dap_StackName[64]
Global $__au3dap_StackFile[64]
Global $__au3dap_StackLine[64]

; --- Stepping state machine ---
; Mode: 0=continue, 1=stepIn, 2=next, 3=stepOut, 4=entry, 5=pause
Global $__au3dap_Mode = 0
Global $__au3dap_StepDepth = 0
Global $__au3dap_PollCount = 0
Global $__au3dap_LastPollTimer = 0

; --- Breakpoint table ---
Global $__au3dap_BpCount = 0
Global $__au3dap_BpCap = 32
Global $__au3dap_BpFile[32]
Global $__au3dap_BpLine[32]
Global $__au3dap_BpCond[32]
Global $__au3dap_BpHit[32]
Global $__au3dap_BpHits[32]
Global $__au3dap_BpLog[32]
Global $__au3dap_BpKeys = "|"

; --- Registered user globals ---
Global $__au3dap_GlobalCount = 0
Global $__au3dap_GlobalCap = 64
Global $__au3dap_GlobalNames[64]

; --- Wait / pause / logpoint state ---
; WaitPhase: 0=idle, 1=cond-eval, 2=logpoint-eval, 3=paused
Global $__au3dap_WaitPhase = 0
Global $__au3dap_WaitDepth = -1
Global $__au3dap_PauseErr = 0
Global $__au3dap_PauseExt = 0
Global $__au3dap_PauseFile = 0
Global $__au3dap_PauseLine = 0
Global $__au3dap_PendingCmd = ""
Global $__au3dap_PendingReqId = 0
Global $__au3dap_PendingPath = ""
Global $__au3dap_PendingRowIdx = 0
Global $__au3dap_PendingBpIdx = -1
Global $__au3dap_PendingStopReason = ""
Global $__au3dap_PendingVarName = ""
Global $__au3dap_LogTemplate = ""
Global $__au3dap_LogPos = 1
Global $__au3dap_LogOut = ""
Global $__au3dap_LogResumeStop = False
Global $__au3dap_LogResumeReason = ""
Global $__au3dap_LocalsJson = ""
Global $__au3dap_LocalsCount = 0

; =============================================================================
; Public Hook Entrypoints (called by instrumented shadow scripts)
; =============================================================================

Func __au3dap_SplitNames($sJoined)
	If $sJoined = "" Then Return 0
	Return StringSplit($sJoined, "|", 2)
EndFunc

Func __au3dap_AddGlobals($sJoined)
	If $sJoined = "" Then Return
	Local $aParts = StringSplit($sJoined, "|", 2)
	If Not IsArray($aParts) Then Return
	Local $i
	For $i = 0 To UBound($aParts) - 1
		If $aParts[$i] = "" Then ContinueLoop
		If $__au3dap_GlobalCount >= $__au3dap_GlobalCap Then
			$__au3dap_GlobalCap *= 2
			ReDim $__au3dap_GlobalNames[$__au3dap_GlobalCap]
		EndIf
		$__au3dap_GlobalNames[$__au3dap_GlobalCount] = $aParts[$i]
		$__au3dap_GlobalCount += 1
	Next
EndFunc

Func __au3dap_Init($sPipeName, $sToken, $sOrigEntry, $sShadowEntry, $bFollowElevation)
	$__au3dap_PipeName = $sPipeName
	$__au3dap_Token = $sToken
	$__au3dap_OrigEntry = $sOrigEntry
	$__au3dap_ShadowEntry = $sShadowEntry
	$__au3dap_OrigEntryNorm = __au3dap_NormPath($sOrigEntry)
	$__au3dap_ShadowEntryNorm = __au3dap_NormPath($sShadowEntry)
	$__au3dap_OrigDir = __au3dap_PathDir($sOrigEntry)
	$__au3dap_OrigName = __au3dap_PathBase($sOrigEntry)
	$__au3dap_FollowElevation = $bFollowElevation

	$__au3dap_Depth = 0
	$__au3dap_StackName[0] = "<main>"
	$__au3dap_StackFile[0] = 1
	$__au3dap_StackLine[0] = 1

	OnAutoItExitRegister("__au3dap_OnExit")

	$__au3dap_Kernel32 = DllOpen("kernel32.dll")
	If $__au3dap_Kernel32 = -1 Then
		$__au3dap_Initialized = True
		$__au3dap_Connected = False
		Return
	EndIf

	If Not __au3dap_PipeConnect($sPipeName) Then
		$__au3dap_Initialized = True
		$__au3dap_Connected = False
		Return
	EndIf

	$__au3dap_Connected = True
	$__au3dap_Initialized = True
	$__au3dap_LastPollTimer = TimerInit()

	Local $sElev = "false"
	If IsAdmin() Then $sElev = "true"
	Local $sHello = '{"type":"hello","token":' & __au3dap_JsonStr($sToken) & ',"pid":' & @AutoItPID & ',"elevated":' & $sElev & ',"user":' & __au3dap_JsonStr(@UserName) & '}'
	If Not __au3dap_SendJson($sHello) Then
		$__au3dap_Connected = False
		Return
	EndIf

	; Block until initial DAP config arrives so breakpoints & stopOnEntry apply before line 1.
	Local $sMsg = ""
	Local $sCmd = ""
	While $__au3dap_Connected
		$sMsg = __au3dap_ReadLineBlocking()
		If @error Or $sMsg = "" Then
			$__au3dap_Connected = False
			Return
		EndIf
		$sCmd = __au3dap_JsonGetStr($sMsg, "cmd")
		Switch $sCmd
			Case "config"
				__au3dap_ApplyConfig($sMsg)
				Return
			Case "setBreakpoints"
				__au3dap_ApplySetBreakpoints($sMsg)
			Case "terminate"
				__au3dap_DoTerminate()
				Return
		EndSwitch
	WEnd
EndFunc

Func __au3dap_Enter($sFuncName, $iFileId, $iLine)
	$__au3dap_Depth += 1
	If $__au3dap_Depth >= $__au3dap_StackCap Then
		$__au3dap_StackCap *= 2
		ReDim $__au3dap_StackName[$__au3dap_StackCap]
		ReDim $__au3dap_StackFile[$__au3dap_StackCap]
		ReDim $__au3dap_StackLine[$__au3dap_StackCap]
	EndIf
	$__au3dap_StackName[$__au3dap_Depth] = $sFuncName
	$__au3dap_StackFile[$__au3dap_Depth] = $iFileId
	$__au3dap_StackLine[$__au3dap_Depth] = $iLine
EndFunc

Func __au3dap_Leave()
	If $__au3dap_Depth > 0 Then
		$__au3dap_Depth -= 1
	EndIf
EndFunc

Func __au3dap_AddLocal($sName, $vVal)
	Local $sItem = __au3dap_BuildVarItem("$" & $sName, "$" & $sName, $vVal)
	If $__au3dap_LocalsCount > 0 Then $__au3dap_LocalsJson &= ","
	$__au3dap_LocalsJson &= $sItem
	$__au3dap_LocalsCount += 1
EndFunc

Func __au3dap_OnExit()
	If $__au3dap_Exited Then Return
	$__au3dap_Exited = True
	$__au3dap_InHook = True
	If $__au3dap_Connected Then
		__au3dap_SendJson('{"type":"exited","exitCode":' & @exitCode & '}')
		__au3dap_PipeClose()
	EndIf
	If $__au3dap_Kernel32 <> -1 Then
		DllClose($__au3dap_Kernel32)
		$__au3dap_Kernel32 = -1
	EndIf
EndFunc

Func __au3dap_DoTerminate()
	$__au3dap_Exited = True
	$__au3dap_InHook = True
	If $__au3dap_Connected Then
		__au3dap_SendJson('{"type":"exited","exitCode":0}')
		__au3dap_PipeClose()
	EndIf
	If $__au3dap_Kernel32 <> -1 Then
		DllClose($__au3dap_Kernel32)
		$__au3dap_Kernel32 = -1
	EndIf
	Exit 0
EndFunc

; =============================================================================
; Wrapped Built-ins: ConsoleWrite / ConsoleWriteError / ShellExecute(Wait) / RunAs(Wait)
; =============================================================================

Func __au3dap_ConsoleWrite($vData)
	Local $sStr = String($vData)
	If $__au3dap_Connected Then
		__au3dap_SendOutput("stdout", $sStr)
		Return SetError(0, 0, StringLen($sStr))
	EndIf
	Local $r = ConsoleWrite($vData)
	Return SetError(@error, @extended, $r)
EndFunc

Func __au3dap_ConsoleWriteError($vData)
	Local $sStr = String($vData)
	If $__au3dap_Connected Then
		__au3dap_SendOutput("stderr", $sStr)
		Return SetError(0, 0, StringLen($sStr))
	EndIf
	Local $r = ConsoleWriteError($vData)
	Return SetError(@error, @extended, $r)
EndFunc

Func __au3dap_SendOutput($sCategory, $sText)
	If Not $__au3dap_Connected Then Return
	Local $sJson = '{"type":"output","category":' & __au3dap_JsonStr($sCategory) & ',"text":' & __au3dap_JsonStr($sText) & '}'
	__au3dap_SendJson($sJson)
EndFunc

Func __au3dap_NormPath($sPath)
	If IsKeyword($sPath) Then Return ""
	Local $s = StringStripWS(String($sPath), 3)
	If StringLen($s) >= 2 And StringLeft($s, 1) = '"' And StringRight($s, 1) = '"' Then
		$s = StringMid($s, 2, StringLen($s) - 2)
		$s = StringStripWS($s, 3)
	EndIf
	$s = StringReplace($s, "/", "\")
	While StringInStr($s, "\\", 0, 1, 3) > 0
		$s = StringLeft($s, 2) & StringReplace(StringMid($s, 3), "\\", "\")
	WEnd
	While StringLen($s) > 3 And StringRight($s, 1) = "\"
		$s = StringTrimRight($s, 1)
	WEnd
	Return $s
EndFunc

Func __au3dap_PathDir($sPath)
	Local $s = __au3dap_NormPath($sPath)
	Local $iSlash = StringInStr($s, "\", 0, -1)
	If $iSlash <= 0 Then Return ""
	If $iSlash = 3 And StringMid($s, 2, 1) = ":" Then Return StringLeft($s, 3)
	Return StringLeft($s, $iSlash - 1)
EndFunc

Func __au3dap_PathBase($sPath)
	Local $s = __au3dap_NormPath($sPath)
	Local $iSlash = StringInStr($s, "\", 0, -1)
	If $iSlash <= 0 Then Return $s
	Return StringMid($s, $iSlash + 1)
EndFunc

Func __au3dap_IsAutoItExe($sPath)
	Local $sNorm = __au3dap_NormPath($sPath)
	If $sNorm = "" Then Return False
	If StringCompare($sNorm, __au3dap_NormPath(@AutoItExe), 0) = 0 Then Return True
	Local $sBase = StringLower(__au3dap_PathBase($sNorm))
	Return ($sBase = "autoit3.exe" Or $sBase = "autoit3_x64.exe" Or $sBase = "autoit3" Or $sBase = "autoit3_x64")
EndFunc

Func __au3dap_WorkingDirMatchesEntry($sWorkingDir)
	If $__au3dap_OrigDir = "" Then Return False
	Local $sWd = __au3dap_NormPath($sWorkingDir)
	If $sWd = "" Or $sWd = "." Then
		$sWd = __au3dap_NormPath(@WorkingDir)
	EndIf
	Return (StringCompare($sWd, $__au3dap_OrigDir, 0) = 0)
EndFunc

Func __au3dap_IsSelfBaseName($sNormPath)
	If $__au3dap_OrigName = "" Or $sNormPath = "" Then Return False
	Local $sTest = $sNormPath
	If StringLeft($sTest, 2) = ".\" Then $sTest = StringMid($sTest, 3)
	If StringInStr($sTest, "\") > 0 Then Return False
	Return (StringCompare($sTest, $__au3dap_OrigName, 0) = 0)
EndFunc

Func __au3dap_FormatShadowArg($bWasQuoted)
	If $bWasQuoted Or StringInStr($__au3dap_ShadowEntry, " ") > 0 Or StringInStr($__au3dap_ShadowEntry, @TAB) > 0 Then
		Return '"' & $__au3dap_ShadowEntry & '"'
	EndIf
	Return $__au3dap_ShadowEntry
EndFunc

Func __au3dap_ReplaceOrigPathSpan(ByRef $sText)
	If $__au3dap_OrigEntryNorm = "" Then Return False
	Local $sNormText = StringReplace($sText, "/", "\")
	Local $iTextLen = StringLen($sText)
	If $__au3dap_ShadowEntryNorm <> "" And StringInStr($sNormText, $__au3dap_ShadowEntryNorm, 0) > 0 Then
		Return True
	EndIf

	Local $iOrigLen = StringLen($__au3dap_OrigEntryNorm)
	Local $iSearch = 1
	While $iSearch <= $iTextLen
		Local $iIdx = StringInStr($sNormText, $__au3dap_OrigEntryNorm, 0, 1, $iSearch)
		If $iIdx <= 0 Then Return False
		Local $iAfter = $iIdx + $iOrigLen
		Local $sPrev = ($iIdx > 1) ? StringMid($sText, $iIdx - 1, 1) : ""
		Local $sNext = ($iAfter <= $iTextLen) ? StringMid($sText, $iAfter, 1) : ""
		Local $bLeftOk = ($sPrev = "" Or $sPrev = '"' Or $sPrev = " " Or $sPrev = @TAB)
		Local $bRightOk = ($sNext = "" Or $sNext = '"' Or $sNext = " " Or $sNext = @TAB)
		If $bLeftOk And $bRightOk Then
			Local $bWasQuoted = ($sPrev = '"' And $sNext = '"')
			Local $sRepl = $bWasQuoted ? $__au3dap_ShadowEntry : __au3dap_FormatShadowArg(False)
			$sText = StringLeft($sText, $iIdx - 1) & $sRepl & StringMid($sText, $iAfter)
			Return True
		EndIf
		$iSearch = $iIdx + 1
	WEnd
	Return False
EndFunc

Func __au3dap_RewriteAutoItArgs(ByRef $sArgs, $iStartPos, $bAllowBasename, $sWorkingDir)
	Local $iLen = StringLen($sArgs)
	Local $iPos = $iStartPos
	Local $bWdOk = $bAllowBasename And __au3dap_WorkingDirMatchesEntry($sWorkingDir)

	While $iPos <= $iLen
		While $iPos <= $iLen
			Local $sWs = StringMid($sArgs, $iPos, 1)
			If $sWs <> " " And $sWs <> @TAB Then ExitLoop
			$iPos += 1
		WEnd
		If $iPos > $iLen Then ExitLoop

		Local $iTokStart = $iPos
		Local $bQuoted = False
		Local $sTokVal = ""
		Local $iTokEnd = $iPos

		If StringMid($sArgs, $iPos, 1) = '"' Then
			$bQuoted = True
			$iPos += 1
			Local $iClose = StringInStr($sArgs, '"', 1, 1, $iPos)
			If $iClose > 0 Then
				$sTokVal = StringMid($sArgs, $iPos, $iClose - $iPos)
				$iTokEnd = $iClose
				$iPos = $iClose + 1
			Else
				$sTokVal = StringMid($sArgs, $iPos)
				$iTokEnd = $iLen
				$iPos = $iLen + 1
			EndIf
		Else
			While $iPos <= $iLen
				Local $sCh = StringMid($sArgs, $iPos, 1)
				If $sCh = " " Or $sCh = @TAB Then ExitLoop
				$iPos += 1
			WEnd
			$iTokEnd = $iPos - 1
			$sTokVal = StringMid($sArgs, $iTokStart, $iTokEnd - $iTokStart + 1)
		EndIf

		Local $sLowTok = StringLower(StringStripWS($sTokVal, 3))
		If $sLowTok = "/autoit3executeline" Then
			Return False
		EndIf
		If (Not $bQuoted And StringLeft($sLowTok, 1) = "/") Or $sLowTok = "/errorstdout" Or $sLowTok = "/autoit3executescript" Or $sLowTok = "/restart" Then
			ContinueLoop
		EndIf

		Local $sNormTok = __au3dap_NormPath($sTokVal)
		If $sNormTok = "" Then ExitLoop

		If StringCompare($sNormTok, $__au3dap_ShadowEntryNorm, 0) = 0 Then
			Return True
		EndIf

		Local $bMatched = (StringCompare($sNormTok, $__au3dap_OrigEntryNorm, 0) = 0)
		If Not $bMatched And $bWdOk Then
			$bMatched = __au3dap_IsSelfBaseName($sNormTok)
		EndIf

		If $bMatched Then
			Local $sRepl = __au3dap_FormatShadowArg($bQuoted)
			$sArgs = StringLeft($sArgs, $iTokStart - 1) & $sRepl & StringMid($sArgs, $iTokEnd + 1)
			Return True
		EndIf

		; First non-flag argument is another script; do not rewrite user data arguments.
		ExitLoop
	WEnd

	Return False
EndFunc

Func __au3dap_RewriteElevationArgs(ByRef $sFilename, ByRef $sParameters, $sWorkingDir, $sVerb)
	If Not $__au3dap_FollowElevation Then Return False
	If IsKeyword($sVerb) Or IsKeyword($sFilename) Then Return False
	Local $sCleanVerb = StringLower(StringStripWS(String($sVerb), 3))
	If $sCleanVerb <> "runas" And $sCleanVerb <> "runasuser" Then Return False
	If $__au3dap_OrigEntryNorm = "" Or $__au3dap_ShadowEntryNorm = "" Then Return False

	Local $bSelf = False
	Local $sNormFile = __au3dap_NormPath($sFilename)
	Local $bIsAutoIt = __au3dap_IsAutoItExe($sNormFile)

	; Case 1: ShellExecute(@ScriptFullPath | @ScriptName, $args, $dir, "runas" | "runasuser")
	If StringCompare($sNormFile, $__au3dap_OrigEntryNorm, 0) = 0 Then
		$sFilename = $__au3dap_ShadowEntry
		$bSelf = True
	ElseIf StringCompare($sNormFile, $__au3dap_ShadowEntryNorm, 0) = 0 Then
		$bSelf = True
	ElseIf __au3dap_WorkingDirMatchesEntry($sWorkingDir) And __au3dap_IsSelfBaseName($sNormFile) Then
		$sFilename = $__au3dap_ShadowEntry
		$bSelf = True
	EndIf

	; Case 2: ShellExecute(@AutoItExe, '..."<origEntry|@ScriptName>"...', $dir, "runas" | "runasuser")
	If Not $bSelf And Not IsKeyword($sParameters) And String($sParameters) <> "" Then
		Local $sParams = String($sParameters)
		If $bIsAutoIt And __au3dap_RewriteAutoItArgs($sParams, 1, True, $sWorkingDir) Then
			$sParameters = $sParams
			$bSelf = True
		ElseIf __au3dap_ReplaceOrigPathSpan($sParams) Then
			$sParameters = $sParams
			$bSelf = True
		EndIf
	EndIf

	If $bSelf And $__au3dap_Connected Then
		__au3dap_SendJson('{"type":"elevating","pid":' & @AutoItPID & '}')
	EndIf
	Return $bSelf
EndFunc

Func __au3dap_RewriteRunAsArgs(ByRef $sProgram, $sWorkingDir)
	If Not $__au3dap_FollowElevation Then Return False
	If IsKeyword($sProgram) Then Return False
	If $__au3dap_OrigEntryNorm = "" Or $__au3dap_ShadowEntryNorm = "" Then Return False

	Local $sCmd = String($sProgram)
	Local $iLen = StringLen($sCmd)
	If $iLen = 0 Then Return False

	Local $iPos = 1
	While $iPos <= $iLen
		Local $sWs = StringMid($sCmd, $iPos, 1)
		If $sWs <> " " And $sWs <> @TAB Then ExitLoop
		$iPos += 1
	WEnd
	If $iPos > $iLen Then Return False

	Local $sExe = ""
	Local $iArgsStart = 0

	If StringMid($sCmd, $iPos, 1) = '"' Then
		Local $iClose = StringInStr($sCmd, '"', 1, 1, $iPos + 1)
		If $iClose > 0 Then
			$sExe = StringMid($sCmd, $iPos + 1, $iClose - $iPos - 1)
			$iArgsStart = $iClose + 1
		Else
			$sExe = StringMid($sCmd, $iPos + 1)
			$iArgsStart = $iLen + 1
		EndIf
	Else
		Local $sAiExe = @AutoItExe
		Local $iAiLen = StringLen($sAiExe)
		If $iAiLen > 0 And StringCompare(StringMid($sCmd, $iPos, $iAiLen), $sAiExe, 0) = 0 Then
			Local $iAfterAi = $iPos + $iAiLen
			Local $sNextAi = ($iAfterAi <= $iLen) ? StringMid($sCmd, $iAfterAi, 1) : ""
			If $sNextAi = "" Or $sNextAi = " " Or $sNextAi = @TAB Then
				$sExe = StringMid($sCmd, $iPos, $iAiLen)
				$iArgsStart = $iAfterAi
			EndIf
		EndIf
		If $iArgsStart = 0 Then
			Local $iExePos = StringInStr($sCmd, ".exe", 0, 1, $iPos)
			If $iExePos > 0 Then
				Local $iAfterExe = $iExePos + 4
				Local $sNextExe = ($iAfterExe <= $iLen) ? StringMid($sCmd, $iAfterExe, 1) : ""
				If $sNextExe = "" Or $sNextExe = " " Or $sNextExe = @TAB Then
					Local $sCandExe = StringMid($sCmd, $iPos, $iAfterExe - $iPos)
					If __au3dap_IsAutoItExe($sCandExe) Then
						$sExe = $sCandExe
						$iArgsStart = $iAfterExe
					EndIf
				EndIf
			EndIf
		EndIf
		If $iArgsStart = 0 Then
			Local $iEnd = $iPos
			While $iEnd <= $iLen
				Local $sCh = StringMid($sCmd, $iEnd, 1)
				If $sCh = " " Or $sCh = @TAB Then ExitLoop
				$iEnd += 1
			WEnd
			$sExe = StringMid($sCmd, $iPos, $iEnd - $iPos)
			$iArgsStart = $iEnd
		EndIf
	EndIf

	Local $bSelf = False
	If __au3dap_IsAutoItExe($sExe) And $iArgsStart <= $iLen Then
		If __au3dap_RewriteAutoItArgs($sCmd, $iArgsStart, True, $sWorkingDir) Then
			$sProgram = $sCmd
			$bSelf = True
		EndIf
	EndIf

	If Not $bSelf And __au3dap_ReplaceOrigPathSpan($sCmd) Then
		$sProgram = $sCmd
		$bSelf = True
	EndIf

	If $bSelf And $__au3dap_Connected Then
		__au3dap_SendJson('{"type":"elevating","pid":' & @AutoItPID & '}')
	EndIf
	Return $bSelf
EndFunc

Func __au3dap_ShellExecute($sFilename, $sParameters = "", $sWorkingDir = "", $sVerb = "", $iShowFlag = @SW_SHOW)
	Local $iNum = @NumParams
	Local $bElev = False
	If $iNum >= 4 Then
		$bElev = __au3dap_RewriteElevationArgs($sFilename, $sParameters, $sWorkingDir, $sVerb)
	EndIf
	Local $r
	Switch $iNum
		Case 1
			$r = ShellExecute($sFilename)
		Case 2
			$r = ShellExecute($sFilename, $sParameters)
		Case 3
			$r = ShellExecute($sFilename, $sParameters, $sWorkingDir)
		Case 4
			$r = ShellExecute($sFilename, $sParameters, $sWorkingDir, $sVerb)
		Case Else
			$r = ShellExecute($sFilename, $sParameters, $sWorkingDir, $sVerb, $iShowFlag)
	EndSwitch
	Local $iErr = @error
	Local $iExt = @extended
	If $bElev And ($iErr <> 0 Or $r = 0) And $__au3dap_Connected Then
		__au3dap_SendJson('{"type":"elevate_failed","pid":' & @AutoItPID & ',"error":' & $iErr & '}')
	EndIf
	Return SetError($iErr, $iExt, $r)
EndFunc

Func __au3dap_ShellExecuteWait($sFilename, $sParameters = "", $sWorkingDir = "", $sVerb = "", $iShowFlag = @SW_SHOW)
	Local $iNum = @NumParams
	Local $bElev = False
	If $iNum >= 4 Then
		$bElev = __au3dap_RewriteElevationArgs($sFilename, $sParameters, $sWorkingDir, $sVerb)
	EndIf
	Local $r
	Switch $iNum
		Case 1
			$r = ShellExecuteWait($sFilename)
		Case 2
			$r = ShellExecuteWait($sFilename, $sParameters)
		Case 3
			$r = ShellExecuteWait($sFilename, $sParameters, $sWorkingDir)
		Case 4
			$r = ShellExecuteWait($sFilename, $sParameters, $sWorkingDir, $sVerb)
		Case Else
			$r = ShellExecuteWait($sFilename, $sParameters, $sWorkingDir, $sVerb, $iShowFlag)
	EndSwitch
	Local $iErr = @error
	Local $iExt = @extended
	If $bElev And $iErr <> 0 And $__au3dap_Connected Then
		__au3dap_SendJson('{"type":"elevate_failed","pid":' & @AutoItPID & ',"error":' & $iErr & '}')
	EndIf
	Return SetError($iErr, $iExt, $r)
EndFunc

Func __au3dap_RunAs($sUser, $sDomain, $sPass, $iLogonFlag, $sProgram, $sWorkingDir = "", $iShowFlag = @SW_SHOW, $iOptFlag = 0)
	Local $iNum = @NumParams
	Local $bElev = __au3dap_RewriteRunAsArgs($sProgram, $sWorkingDir)
	Local $r
	Switch $iNum
		Case 5
			$r = RunAs($sUser, $sDomain, $sPass, $iLogonFlag, $sProgram)
		Case 6
			$r = RunAs($sUser, $sDomain, $sPass, $iLogonFlag, $sProgram, $sWorkingDir)
		Case 7
			$r = RunAs($sUser, $sDomain, $sPass, $iLogonFlag, $sProgram, $sWorkingDir, $iShowFlag)
		Case Else
			$r = RunAs($sUser, $sDomain, $sPass, $iLogonFlag, $sProgram, $sWorkingDir, $iShowFlag, $iOptFlag)
	EndSwitch
	Local $iErr = @error
	Local $iExt = @extended
	If $bElev And ($iErr <> 0 Or $r = 0) And $__au3dap_Connected Then
		__au3dap_SendJson('{"type":"elevate_failed","pid":' & @AutoItPID & ',"error":' & $iErr & '}')
	EndIf
	Return SetError($iErr, $iExt, $r)
EndFunc

Func __au3dap_RunAsWait($sUser, $sDomain, $sPass, $iLogonFlag, $sProgram, $sWorkingDir = "", $iShowFlag = @SW_SHOW, $iOptFlag = 0)
	Local $iNum = @NumParams
	Local $bElev = __au3dap_RewriteRunAsArgs($sProgram, $sWorkingDir)
	Local $r
	Switch $iNum
		Case 5
			$r = RunAsWait($sUser, $sDomain, $sPass, $iLogonFlag, $sProgram)
		Case 6
			$r = RunAsWait($sUser, $sDomain, $sPass, $iLogonFlag, $sProgram, $sWorkingDir)
		Case 7
			$r = RunAsWait($sUser, $sDomain, $sPass, $iLogonFlag, $sProgram, $sWorkingDir, $iShowFlag)
		Case Else
			$r = RunAsWait($sUser, $sDomain, $sPass, $iLogonFlag, $sProgram, $sWorkingDir, $iShowFlag, $iOptFlag)
	EndSwitch
	Local $iErr = @error
	Local $iExt = @extended
	If $bElev And $iErr <> 0 And $__au3dap_Connected Then
		__au3dap_SendJson('{"type":"elevate_failed","pid":' & @AutoItPID & ',"error":' & $iErr & '}')
	EndIf
	Return SetError($iErr, $iExt, $r)
EndFunc

; =============================================================================
; Core Stop Hook & Pause Dispatch State Machine
; =============================================================================

Func __au3dap_Wait($__au3dap_iFileId, $__au3dap_iLine, $__au3dap_iErr, $__au3dap_iExt)
	If Not $__au3dap_Initialized Or Not $__au3dap_Connected Then Return False

	; Reentrancy guard: allow ONLY the currently paused hook frame to re-enter after Op=1/2/3.
	If $__au3dap_InHook Then
		If $__au3dap_WaitPhase > 0 And $__au3dap_Depth = $__au3dap_WaitDepth And $__au3dap_iFileId = $__au3dap_PauseFile And $__au3dap_iLine = $__au3dap_PauseLine Then
			Return __au3dap_ResumeWaitPhase()
		EndIf
		Return False
	EndIf

	; Update current call frame location so caller frames retain their exact call-site line.
	$__au3dap_StackFile[$__au3dap_Depth] = $__au3dap_iFileId
	$__au3dap_StackLine[$__au3dap_Depth] = $__au3dap_iLine

	; Non-blocking poll for pause / live setBreakpoints / terminate during running loops.
	$__au3dap_PollCount += 1
	If $__au3dap_PollCount >= 32 Or TimerDiff($__au3dap_LastPollTimer) >= 25 Then
		$__au3dap_PollCount = 0
		$__au3dap_LastPollTimer = TimerInit()
		__au3dap_PollPipe()
		If Not $__au3dap_Connected Then Return False
	EndIf

	; Fast check: should stepping/entry/pause trigger on this line?
	Local $__au3dap_sStepReason = __au3dap_CheckStepStop()

	; Fast O(1) breakpoint presence filter.
	Local $__au3dap_iBpIdx = -1
	If StringInStr($__au3dap_BpKeys, "|" & $__au3dap_iFileId & ":" & $__au3dap_iLine & "|") > 0 Then
		$__au3dap_iBpIdx = __au3dap_FindBreakpoint($__au3dap_iFileId, $__au3dap_iLine)
	EndIf

	If $__au3dap_iBpIdx < 0 And $__au3dap_sStepReason = "" Then
		Return False
	EndIf

	; Entering hook processing for this line.
	$__au3dap_InHook = True
	$__au3dap_WaitDepth = $__au3dap_Depth
	$__au3dap_PauseFile = $__au3dap_iFileId
	$__au3dap_PauseLine = $__au3dap_iLine
	$__au3dap_PauseErr = $__au3dap_iErr
	$__au3dap_PauseExt = $__au3dap_iExt
	$__au3dap_PendingBpIdx = $__au3dap_iBpIdx
	$__au3dap_PendingStopReason = $__au3dap_sStepReason

	If $__au3dap_iBpIdx >= 0 Then
		Local $__au3dap_sCond = $__au3dap_BpCond[$__au3dap_iBpIdx]
		If $__au3dap_sCond <> "" Then
			Local $__au3dap_sPrep = __au3dap_PrepareExpr($__au3dap_sCond)
			If $__au3dap_Depth > 0 Then
				; Evaluate conditional breakpoint expression inside the function's local scope.
				$__au3dap_WaitPhase = 1
				$__au3dap_Op = 2
				$__au3dap_Arg = $__au3dap_sPrep
				Return True
			EndIf
			; Top-level (<main>): evaluate directly.
			$__au3dap_Res = Execute($__au3dap_sPrep)
			$__au3dap_ResErr = @error
			Return __au3dap_FinishCondCheck()
		EndIf
		Return __au3dap_HandleBreakpointMatched($__au3dap_iBpIdx)
	EndIf

	; No breakpoint on this line, stop due to step/entry/pause.
	Return __au3dap_EnterPauseLoop($__au3dap_sStepReason)
EndFunc

Func __au3dap_ResumeWaitPhase()
	Local $iPhase = $__au3dap_WaitPhase
	$__au3dap_Op = 0
	Switch $iPhase
		Case 1
			Return __au3dap_FinishCondCheck()
		Case 2
			Return __au3dap_StepLogpoint(True)
		Case 3
			Return __au3dap_ContinuePauseAfterOp()
	EndSwitch
	__au3dap_ResetWait()
	Return False
EndFunc

Func __au3dap_ResetWait()
	$__au3dap_WaitPhase = 0
	$__au3dap_WaitDepth = -1
	$__au3dap_Op = 0
	$__au3dap_PendingCmd = ""
	$__au3dap_PendingBpIdx = -1
	$__au3dap_InHook = False
EndFunc

Func __au3dap_CheckStepStop()
	Switch $__au3dap_Mode
		Case 1 ; stepIn
			Return "step"
		Case 2 ; next (stepOver)
			If $__au3dap_Depth <= $__au3dap_StepDepth Then Return "step"
		Case 3 ; stepOut
			If $__au3dap_Depth < $__au3dap_StepDepth Then Return "step"
		Case 4 ; entry
			Return "entry"
		Case 5 ; pause
			Return "pause"
	EndSwitch
	Return ""
EndFunc

Func __au3dap_FinishCondCheck()
	Local $bOk = ($__au3dap_ResErr = 0 And $__au3dap_Res)
	If $bOk Then
		Return __au3dap_HandleBreakpointMatched($__au3dap_PendingBpIdx)
	EndIf
	If $__au3dap_PendingStopReason <> "" Then
		Return __au3dap_EnterPauseLoop($__au3dap_PendingStopReason)
	EndIf
	__au3dap_ResetWait()
	Return False
EndFunc

Func __au3dap_HandleBreakpointMatched($iBpIdx)
	$__au3dap_BpHits[$iBpIdx] += 1
	Local $iHitTarget = $__au3dap_BpHit[$iBpIdx]
	If $iHitTarget > 0 And $__au3dap_BpHits[$iBpIdx] < $iHitTarget Then
		If $__au3dap_PendingStopReason <> "" Then
			Return __au3dap_EnterPauseLoop($__au3dap_PendingStopReason)
		EndIf
		__au3dap_ResetWait()
		Return False
	EndIf

	Local $sLog = $__au3dap_BpLog[$iBpIdx]
	If $sLog <> "" Then
		$__au3dap_LogTemplate = $sLog
		$__au3dap_LogPos = 1
		$__au3dap_LogOut = ""
		$__au3dap_LogResumeStop = ($__au3dap_PendingStopReason <> "")
		$__au3dap_LogResumeReason = $__au3dap_PendingStopReason
		$__au3dap_WaitPhase = 2
		Return __au3dap_StepLogpoint(False)
	EndIf

	Return __au3dap_EnterPauseLoop("breakpoint")
EndFunc

Func __au3dap_StepLogpoint($__au3dap_bHasEvalResult)
	If $__au3dap_bHasEvalResult Then
		If $__au3dap_ResErr <> 0 Then
			$__au3dap_LogOut &= "<error>"
		Else
			$__au3dap_LogOut &= __au3dap_FormatLogValue($__au3dap_Res)
		EndIf
	EndIf

	Local $__au3dap_iLen = StringLen($__au3dap_LogTemplate)
	While $__au3dap_LogPos <= $__au3dap_iLen
		Local $__au3dap_iOpen = StringInStr($__au3dap_LogTemplate, "{", 1, 1, $__au3dap_LogPos)
		If $__au3dap_iOpen = 0 Then
			$__au3dap_LogOut &= StringMid($__au3dap_LogTemplate, $__au3dap_LogPos)
			$__au3dap_LogPos = $__au3dap_iLen + 1
			ExitLoop
		EndIf
		Local $__au3dap_iClose = StringInStr($__au3dap_LogTemplate, "}", 1, 1, $__au3dap_iOpen + 1)
		If $__au3dap_iClose = 0 Then
			$__au3dap_LogOut &= StringMid($__au3dap_LogTemplate, $__au3dap_LogPos)
			$__au3dap_LogPos = $__au3dap_iLen + 1
			ExitLoop
		EndIf

		If $__au3dap_iOpen > $__au3dap_LogPos Then
			$__au3dap_LogOut &= StringMid($__au3dap_LogTemplate, $__au3dap_LogPos, $__au3dap_iOpen - $__au3dap_LogPos)
		EndIf
		Local $__au3dap_sExpr = StringStripWS(StringMid($__au3dap_LogTemplate, $__au3dap_iOpen + 1, $__au3dap_iClose - $__au3dap_iOpen - 1), 3)
		$__au3dap_LogPos = $__au3dap_iClose + 1
		If $__au3dap_sExpr = "" Then ContinueLoop

		Local $__au3dap_sPrep = __au3dap_PrepareExpr($__au3dap_sExpr)
		If $__au3dap_Depth > 0 Then
			$__au3dap_Op = 2
			$__au3dap_Arg = $__au3dap_sPrep
			Return True
		EndIf
		Local $__au3dap_vVal = Execute($__au3dap_sPrep)
		If @error Then
			$__au3dap_LogOut &= "<error>"
		Else
			$__au3dap_LogOut &= __au3dap_FormatLogValue($__au3dap_vVal)
		EndIf
	WEnd

	__au3dap_SendOutput("console", $__au3dap_LogOut & @LF)

	If $__au3dap_LogResumeStop Then
		Return __au3dap_EnterPauseLoop($__au3dap_LogResumeReason)
	EndIf
	__au3dap_ResetWait()
	Return False
EndFunc

Func __au3dap_EnterPauseLoop($sReason)
	$__au3dap_WaitPhase = 3
	$__au3dap_PendingCmd = ""

	Local $sStopped = '{"type":"stopped","reason":' & __au3dap_JsonStr($sReason) & _
		',"fileId":' & $__au3dap_PauseFile & _
		',"line":' & $__au3dap_PauseLine & _
		',"error":' & $__au3dap_PauseErr & _
		',"extended":' & $__au3dap_PauseExt & _
		',"stack":' & __au3dap_BuildStackJson() & '}'
	If Not __au3dap_SendJson($sStopped) Then
		$__au3dap_Connected = False
		__au3dap_ResetWait()
		Return False
	EndIf

	Return __au3dap_RunCommandLoop()
EndFunc

Func __au3dap_ContinuePauseAfterOp()
	Local $__au3dap_sCmd = $__au3dap_PendingCmd
	Local $__au3dap_iReqId = $__au3dap_PendingReqId
	$__au3dap_PendingCmd = ""

	Switch $__au3dap_sCmd
		Case "locals"
			__au3dap_SendJson('{"type":"vars","reqId":' & $__au3dap_iReqId & ',"items":[' & $__au3dap_LocalsJson & ']}')
		Case "expand"
			If $__au3dap_ResErr <> 0 Then
				__au3dap_SendJson('{"type":"vars","reqId":' & $__au3dap_iReqId & ',"items":[]}')
			Else
				__au3dap_SendJson('{"type":"vars","reqId":' & $__au3dap_iReqId & ',"items":[' & __au3dap_ExpandValueJson($__au3dap_Res, $__au3dap_PendingPath) & ']}')
			EndIf
		Case "expand_row"
			If $__au3dap_ResErr <> 0 Then
				__au3dap_SendJson('{"type":"vars","reqId":' & $__au3dap_iReqId & ',"items":[]}')
			Else
				__au3dap_SendJson('{"type":"vars","reqId":' & $__au3dap_iReqId & ',"items":[' & __au3dap_ExpandRowJson($__au3dap_Res, $__au3dap_PendingPath, $__au3dap_PendingRowIdx) & ']}')
			EndIf
		Case "eval"
			__au3dap_SendEvalResponse($__au3dap_iReqId, $__au3dap_PendingPath, $__au3dap_Res, $__au3dap_ResErr)
		Case "setvar"
			__au3dap_SendSetVarResponse($__au3dap_iReqId, $__au3dap_Res, $__au3dap_ResErr)
		Case "setvar_global"
			Local $__au3dap_vZero = 0
			If $__au3dap_ResErr <> 0 Then
				__au3dap_SendSetVarResponse($__au3dap_iReqId, $__au3dap_vZero, $__au3dap_ResErr)
			ElseIf IsDeclared($__au3dap_PendingVarName) = 1 And Assign($__au3dap_PendingVarName, $__au3dap_Res, 2) Then
				__au3dap_SendSetVarResponse($__au3dap_iReqId, $__au3dap_Res, 0)
			Else
				__au3dap_SendSetVarResponse($__au3dap_iReqId, $__au3dap_vZero, 2)
			EndIf
	EndSwitch

	Return __au3dap_RunCommandLoop()
EndFunc

Func __au3dap_RunCommandLoop()
	Local $sMsg = ""
	Local $sCmd = ""
	While $__au3dap_Connected
		$sMsg = __au3dap_ReadLineBlocking()
		If @error Or $sMsg = "" Then
			$__au3dap_Connected = False
			__au3dap_ResetWait()
			Return False
		EndIf

		$sCmd = __au3dap_JsonGetStr($sMsg, "cmd")
		Switch $sCmd
			Case "continue"
				$__au3dap_Mode = 0
				__au3dap_ResetWait()
				Return False

			Case "stepIn"
				$__au3dap_Mode = 1
				__au3dap_ResetWait()
				Return False

			Case "next"
				$__au3dap_Mode = 2
				$__au3dap_StepDepth = $__au3dap_Depth
				__au3dap_ResetWait()
				Return False

			Case "stepOut"
				$__au3dap_Mode = 3
				$__au3dap_StepDepth = $__au3dap_Depth
				__au3dap_ResetWait()
				Return False

			Case "pause"
				; Already paused.

			Case "terminate"
				__au3dap_DoTerminate()
				Return False

			Case "config"
				__au3dap_ApplyConfig($sMsg)

			Case "setBreakpoints"
				__au3dap_ApplySetBreakpoints($sMsg)

			Case "vars"
				If __au3dap_HandleVarsCmd($sMsg) Then Return True

			Case "eval"
				If __au3dap_HandleEvalCmd($sMsg) Then Return True

			Case "setvar"
				If __au3dap_HandleSetVarCmd($sMsg) Then Return True
		EndSwitch
	WEnd

	__au3dap_ResetWait()
	Return False
EndFunc

Func __au3dap_HandleVarsCmd($__au3dap_sMsg)
	Local $__au3dap_iReqId = __au3dap_JsonGetInt($__au3dap_sMsg, "reqId")
	Local $__au3dap_sScope = __au3dap_JsonGetStr($__au3dap_sMsg, "scope")
	Local $__au3dap_iFrameId = __au3dap_JsonGetInt($__au3dap_sMsg, "frameId")
	Local $__au3dap_sPath = __au3dap_JsonGetStr($__au3dap_sMsg, "path")

	Switch $__au3dap_sScope
		Case "globals"
			Local $__au3dap_sItems = ""
			Local $__au3dap_iCnt = 0
			Local $__au3dap_i
			For $__au3dap_i = 0 To $__au3dap_GlobalCount - 1
				Local $__au3dap_sG = $__au3dap_GlobalNames[$__au3dap_i]
				If IsDeclared($__au3dap_sG) = 1 Then
					Local $__au3dap_vGVal = Eval($__au3dap_sG)
					If $__au3dap_iCnt > 0 Then $__au3dap_sItems &= ","
					$__au3dap_sItems &= __au3dap_BuildVarItem("$" & $__au3dap_sG, "$" & $__au3dap_sG, $__au3dap_vGVal)
					$__au3dap_iCnt += 1
				EndIf
			Next
			__au3dap_SendJson('{"type":"vars","reqId":' & $__au3dap_iReqId & ',"items":[' & $__au3dap_sItems & ']}')
			Return False

		Case "locals"
			If $__au3dap_iFrameId <> 0 Or $__au3dap_Depth = 0 Then
				__au3dap_SendJson('{"type":"vars","reqId":' & $__au3dap_iReqId & ',"items":[]}')
				Return False
			EndIf
			$__au3dap_LocalsJson = ""
			$__au3dap_LocalsCount = 0
			$__au3dap_PendingCmd = "locals"
			$__au3dap_PendingReqId = $__au3dap_iReqId
			$__au3dap_Op = 1
			Return True

		Case "expand"
			Local $__au3dap_bIsRow = False
			Local $__au3dap_iRowIdx = 0
			Local $__au3dap_sBaseExpr = $__au3dap_sPath
			If StringLeft($__au3dap_sPath, 13) = "__au3dap_row:" Then
				Local $__au3dap_sRest = StringMid($__au3dap_sPath, 14)
				Local $__au3dap_iColon = StringInStr($__au3dap_sRest, ":")
				If $__au3dap_iColon > 1 Then
					$__au3dap_bIsRow = True
					$__au3dap_iRowIdx = Int(Number(StringLeft($__au3dap_sRest, $__au3dap_iColon - 1)))
					$__au3dap_sBaseExpr = StringMid($__au3dap_sRest, $__au3dap_iColon + 1)
				EndIf
			EndIf

			If $__au3dap_Depth > 0 And $__au3dap_iFrameId = 0 Then
				$__au3dap_PendingCmd = $__au3dap_bIsRow ? "expand_row" : "expand"
				$__au3dap_PendingReqId = $__au3dap_iReqId
				$__au3dap_PendingPath = $__au3dap_sBaseExpr
				$__au3dap_PendingRowIdx = $__au3dap_iRowIdx
				$__au3dap_Op = 2
				$__au3dap_Arg = $__au3dap_sBaseExpr
				Return True
			EndIf

			Local $__au3dap_vVal = Execute($__au3dap_sBaseExpr)
			If @error Then
				__au3dap_SendJson('{"type":"vars","reqId":' & $__au3dap_iReqId & ',"items":[]}')
			ElseIf $__au3dap_bIsRow Then
				__au3dap_SendJson('{"type":"vars","reqId":' & $__au3dap_iReqId & ',"items":[' & __au3dap_ExpandRowJson($__au3dap_vVal, $__au3dap_sBaseExpr, $__au3dap_iRowIdx) & ']}')
			Else
				__au3dap_SendJson('{"type":"vars","reqId":' & $__au3dap_iReqId & ',"items":[' & __au3dap_ExpandValueJson($__au3dap_vVal, $__au3dap_sBaseExpr) & ']}')
			EndIf
			Return False
	EndSwitch

	__au3dap_SendJson('{"type":"vars","reqId":' & $__au3dap_iReqId & ',"items":[]}')
	Return False
EndFunc

Func __au3dap_HandleEvalCmd($__au3dap_sMsg)
	Local $__au3dap_iReqId = __au3dap_JsonGetInt($__au3dap_sMsg, "reqId")
	Local $__au3dap_iFrameId = __au3dap_JsonGetInt($__au3dap_sMsg, "frameId")
	Local $__au3dap_sExpr = __au3dap_JsonGetStr($__au3dap_sMsg, "expr")
	Local $__au3dap_sPrep = __au3dap_PrepareExpr($__au3dap_sExpr)

	If $__au3dap_Depth > 0 And $__au3dap_iFrameId = 0 Then
		$__au3dap_PendingCmd = "eval"
		$__au3dap_PendingReqId = $__au3dap_iReqId
		$__au3dap_PendingPath = $__au3dap_sExpr
		$__au3dap_Op = 2
		$__au3dap_Arg = $__au3dap_sPrep
		Return True
	EndIf

	Local $__au3dap_vVal = Execute($__au3dap_sPrep)
	Local $__au3dap_iErr = @error
	__au3dap_SendEvalResponse($__au3dap_iReqId, $__au3dap_sExpr, $__au3dap_vVal, $__au3dap_iErr)
	Return False
EndFunc

Func __au3dap_HandleSetVarCmd($__au3dap_sMsg)
	Local $__au3dap_iReqId = __au3dap_JsonGetInt($__au3dap_sMsg, "reqId")
	Local $__au3dap_sScope = __au3dap_JsonGetStr($__au3dap_sMsg, "scope")
	Local $__au3dap_iFrameId = __au3dap_JsonGetInt($__au3dap_sMsg, "frameId")
	Local $__au3dap_sName = __au3dap_JsonGetStr($__au3dap_sMsg, "name")
	Local $__au3dap_sValExpr = __au3dap_JsonGetStr($__au3dap_sMsg, "value")

	Local $__au3dap_vEmpty = 0
	Local $__au3dap_sClean = $__au3dap_sName
	If StringLeft($__au3dap_sClean, 1) = "$" Then $__au3dap_sClean = StringMid($__au3dap_sClean, 2)
	If $__au3dap_sClean = "" Or StringLeft(StringLower($__au3dap_sClean), 9) = "__au3dap_" Then
		__au3dap_SendSetVarResponse($__au3dap_iReqId, $__au3dap_vEmpty, 3)
		Return False
	EndIf

	Local $__au3dap_sPrep = __au3dap_PrepareExpr($__au3dap_sValExpr)

	If $__au3dap_sScope = "globals" Or $__au3dap_Depth = 0 Then
		If $__au3dap_Depth > 0 And $__au3dap_iFrameId = 0 Then
			$__au3dap_PendingCmd = "setvar_global"
			$__au3dap_PendingReqId = $__au3dap_iReqId
			$__au3dap_PendingVarName = $__au3dap_sClean
			$__au3dap_Op = 2
			$__au3dap_Arg = $__au3dap_sPrep
			Return True
		EndIf
		Local $__au3dap_vNew = Execute($__au3dap_sPrep)
		Local $__au3dap_iErr = @error
		If $__au3dap_iErr <> 0 Then
			__au3dap_SendSetVarResponse($__au3dap_iReqId, $__au3dap_vEmpty, $__au3dap_iErr)
		ElseIf IsDeclared($__au3dap_sClean) = 1 And Assign($__au3dap_sClean, $__au3dap_vNew, 2) Then
			__au3dap_SendSetVarResponse($__au3dap_iReqId, $__au3dap_vNew, 0)
		Else
			__au3dap_SendSetVarResponse($__au3dap_iReqId, $__au3dap_vEmpty, 2)
		EndIf
		Return False
	EndIf

	If $__au3dap_iFrameId <> 0 Then
		__au3dap_SendJson('{"type":"setvar","reqId":' & $__au3dap_iReqId & ',"ok":false,"valueType":"","value":"","error":"Cannot modify locals in non-top stack frame"}')
		Return False
	EndIf

	$__au3dap_PendingCmd = "setvar"
	$__au3dap_PendingReqId = $__au3dap_iReqId
	$__au3dap_Op = 3
	$__au3dap_Arg = $__au3dap_sClean
	$__au3dap_Arg2 = $__au3dap_sPrep
	Return True
EndFunc

Func __au3dap_SendEvalResponse($iReqId, $sOrigExpr, ByRef $vVal, $iErr)
	If $iErr <> 0 And IsString($vVal) And $vVal = "" Then
		__au3dap_SendJson('{"type":"eval","reqId":' & $iReqId & ',"ok":false,"valueType":"","value":"","expandable":false,"path":"","error":' & __au3dap_JsonStr("Evaluation failed (@error=" & $iErr & ")") & '}')
		Return
	EndIf
	Local $sType = ""
	Local $sDisp = ""
	Local $bExpand = False
	__au3dap_FormatVal($vVal, $sType, $sDisp, $bExpand)
	Local $sPath = ""
	If $bExpand Then $sPath = StringStripWS($sOrigExpr, 3)
	Local $sExpBool = $bExpand ? "true" : "false"
	__au3dap_SendJson('{"type":"eval","reqId":' & $iReqId & ',"ok":true,"valueType":' & __au3dap_JsonStr($sType) & ',"value":' & __au3dap_JsonStr($sDisp) & ',"expandable":' & $sExpBool & ',"path":' & __au3dap_JsonStr($sPath) & ',"error":""}')
EndFunc

Func __au3dap_SendSetVarResponse($iReqId, ByRef $vVal, $iErr)
	If $iErr <> 0 Then
		Local $sErrMsg = "Failed to set variable"
		If $iErr = 1 Then $sErrMsg = "Invalid value expression"
		If $iErr = 2 Then $sErrMsg = "Cannot assign variable (undeclared or Const)"
		If $iErr = 3 Then $sErrMsg = "Invalid or reserved variable name"
		__au3dap_SendJson('{"type":"setvar","reqId":' & $iReqId & ',"ok":false,"valueType":"","value":"","error":' & __au3dap_JsonStr($sErrMsg) & '}')
		Return
	EndIf
	Local $sType = ""
	Local $sDisp = ""
	Local $bExpand = False
	__au3dap_FormatVal($vVal, $sType, $sDisp, $bExpand)
	__au3dap_SendJson('{"type":"setvar","reqId":' & $iReqId & ',"ok":true,"valueType":' & __au3dap_JsonStr($sType) & ',"value":' & __au3dap_JsonStr($sDisp) & ',"error":""}')
EndFunc

Func __au3dap_BuildStackJson()
	Local $sOut = "["
	Local $iId = 0
	Local $i
	For $i = $__au3dap_Depth To 0 Step -1
		If $iId > 0 Then $sOut &= ","
		$sOut &= '{"id":' & $iId & ',"name":' & __au3dap_JsonStr($__au3dap_StackName[$i]) & _
			',"fileId":' & $__au3dap_StackFile[$i] & ',"line":' & $__au3dap_StackLine[$i] & '}'
		$iId += 1
	Next
	$sOut &= "]"
	Return $sOut
EndFunc

; Replaces standalone @error / @extended outside quotes so Execute() evaluates saved user values.
Func __au3dap_PrepareExpr($sExpr)
	Local $iLen = StringLen($sExpr)
	Local $sOut = ""
	Local $i = 1
	Local $sQuote = ""
	Local $sCh = ""
	While $i <= $iLen
		$sCh = StringMid($sExpr, $i, 1)
		If $sQuote <> "" Then
			$sOut &= $sCh
			If $sCh = $sQuote Then
				If $i < $iLen And StringMid($sExpr, $i + 1, 1) = $sQuote Then
					$sOut &= $sQuote
					$i += 2
					ContinueLoop
				EndIf
				$sQuote = ""
			EndIf
			$i += 1
			ContinueLoop
		EndIf

		If $sCh = '"' Or $sCh = "'" Then
			$sQuote = $sCh
			$sOut &= $sCh
			$i += 1
			ContinueLoop
		EndIf

		If $sCh = "@" And ($i = 1 Or Not StringRegExp(StringMid($sExpr, $i - 1, 1), "[A-Za-z0-9_]")) Then
			Local $j = $i + 1
			While $j <= $iLen And StringRegExp(StringMid($sExpr, $j, 1), "[A-Za-z0-9_]")
				$j += 1
			WEnd
			Local $sMacro = StringLower(StringMid($sExpr, $i, $j - $i))
			If $sMacro = "@error" Then
				$sOut &= "$__au3dap_PauseErr"
				$i = $j
				ContinueLoop
			ElseIf $sMacro = "@extended" Then
				$sOut &= "$__au3dap_PauseExt"
				$i = $j
				ContinueLoop
			EndIf
		EndIf

		$sOut &= $sCh
		$i += 1
	WEnd
	Return $sOut
EndFunc

; =============================================================================
; Breakpoint Table Management
; =============================================================================

Func __au3dap_ClearAllBreakpoints()
	$__au3dap_BpCount = 0
	$__au3dap_BpKeys = "|"
EndFunc

Func __au3dap_ClearFileBreakpoints($iFileId)
	Local $iW = 0
	Local $i
	For $i = 0 To $__au3dap_BpCount - 1
		If $__au3dap_BpFile[$i] <> $iFileId Then
			If $iW <> $i Then
				$__au3dap_BpFile[$iW] = $__au3dap_BpFile[$i]
				$__au3dap_BpLine[$iW] = $__au3dap_BpLine[$i]
				$__au3dap_BpCond[$iW] = $__au3dap_BpCond[$i]
				$__au3dap_BpHit[$iW] = $__au3dap_BpHit[$i]
				$__au3dap_BpHits[$iW] = $__au3dap_BpHits[$i]
				$__au3dap_BpLog[$iW] = $__au3dap_BpLog[$i]
			EndIf
			$iW += 1
		EndIf
	Next
	$__au3dap_BpCount = $iW
	__au3dap_RebuildBpKeys()
EndFunc

Func __au3dap_AddBreakpoint($iFileId, $iLine, $sCond, $iHit, $sLog)
	If $iFileId <= 0 Or $iLine <= 0 Then Return
	If $__au3dap_BpCount >= $__au3dap_BpCap Then
		$__au3dap_BpCap *= 2
		ReDim $__au3dap_BpFile[$__au3dap_BpCap]
		ReDim $__au3dap_BpLine[$__au3dap_BpCap]
		ReDim $__au3dap_BpCond[$__au3dap_BpCap]
		ReDim $__au3dap_BpHit[$__au3dap_BpCap]
		ReDim $__au3dap_BpHits[$__au3dap_BpCap]
		ReDim $__au3dap_BpLog[$__au3dap_BpCap]
	EndIf
	Local $idx = $__au3dap_BpCount
	$__au3dap_BpFile[$idx] = $iFileId
	$__au3dap_BpLine[$idx] = $iLine
	$__au3dap_BpCond[$idx] = $sCond
	$__au3dap_BpHit[$idx] = $iHit
	$__au3dap_BpHits[$idx] = 0
	$__au3dap_BpLog[$idx] = $sLog
	$__au3dap_BpCount += 1
EndFunc

Func __au3dap_RebuildBpKeys()
	Local $sKeys = "|"
	Local $i
	For $i = 0 To $__au3dap_BpCount - 1
		$sKeys &= $__au3dap_BpFile[$i] & ":" & $__au3dap_BpLine[$i] & "|"
	Next
	$__au3dap_BpKeys = $sKeys
EndFunc

Func __au3dap_FindBreakpoint($iFileId, $iLine)
	Local $i
	For $i = 0 To $__au3dap_BpCount - 1
		If $__au3dap_BpFile[$i] = $iFileId And $__au3dap_BpLine[$i] = $iLine Then
			Return $i
		EndIf
	Next
	Return -1
EndFunc

Func __au3dap_ApplyConfig($sMsg)
	__au3dap_ClearAllBreakpoints()
	Local $sBpsObj = __au3dap_JsonGetRaw($sMsg, "breakpoints")
	If $sBpsObj <> "" And StringLeft($sBpsObj, 1) = "{" Then
		Local $aEntries = __au3dap_JsonObjectEntries($sBpsObj)
		If IsArray($aEntries) Then
			Local $i
			For $i = 0 To UBound($aEntries, 1) - 1
				Local $iFileId = Int(Number($aEntries[$i][0]))
				__au3dap_AddBreakpointsFromArray($iFileId, $aEntries[$i][1])
			Next
		EndIf
	EndIf
	__au3dap_RebuildBpKeys()

	If __au3dap_JsonGetBool($sMsg, "stopOnEntry") Then
		$__au3dap_Mode = 4
	Else
		$__au3dap_Mode = 0
	EndIf
EndFunc

Func __au3dap_ApplySetBreakpoints($sMsg)
	Local $iFileId = __au3dap_JsonGetInt($sMsg, "fileId")
	Local $sArr = __au3dap_JsonGetRaw($sMsg, "breakpoints")
	__au3dap_ClearFileBreakpoints($iFileId)
	__au3dap_AddBreakpointsFromArray($iFileId, $sArr)
	__au3dap_RebuildBpKeys()
EndFunc

Func __au3dap_AddBreakpointsFromArray($iFileId, $sArrJson)
	If $sArrJson = "" Or StringLeft($sArrJson, 1) <> "[" Then Return
	Local $aElems = __au3dap_JsonArrayElements($sArrJson)
	If Not IsArray($aElems) Then Return
	Local $i
	For $i = 0 To UBound($aElems) - 1
		Local $sBp = $aElems[$i]
		Local $iLine = __au3dap_JsonGetInt($sBp, "line")
		Local $sCond = __au3dap_JsonGetStr($sBp, "cond")
		Local $iHit = __au3dap_JsonGetInt($sBp, "hit")
		Local $sLog = __au3dap_JsonGetStr($sBp, "log")
		__au3dap_AddBreakpoint($iFileId, $iLine, $sCond, $iHit, $sLog)
	Next
EndFunc

; =============================================================================
; Safe Value Formatter & Array/Map Expansion
; =============================================================================

Func __au3dap_IsMap(ByRef $__au3dap_v)
	$__au3dap_TmpVal = $__au3dap_v
	Local $__au3dap_r = Execute("IsMap($__au3dap_TmpVal)")
	Local $__au3dap_e = @error
	$__au3dap_TmpVal = 0
	If $__au3dap_e Then Return False
	Return ($__au3dap_r = 1 Or $__au3dap_r = True)
EndFunc

Func __au3dap_MapKeys(ByRef $__au3dap_v)
	$__au3dap_TmpVal = $__au3dap_v
	Local $__au3dap_r = Execute("MapKeys($__au3dap_TmpVal)")
	Local $__au3dap_e = @error
	$__au3dap_TmpVal = 0
	If $__au3dap_e Then Return 0
	Return $__au3dap_r
EndFunc

Func __au3dap_AutoItQuote($s)
	Return '"' & StringReplace($s, '"', '""') & '"'
EndFunc

Func __au3dap_BuildVarItem($sName, $sPath, ByRef $vVal)
	Local $sType = ""
	Local $sDisp = ""
	Local $bExpand = False
	__au3dap_FormatVal($vVal, $sType, $sDisp, $bExpand)
	Local $sExpBool = $bExpand ? "true" : "false"
	Return '{"name":' & __au3dap_JsonStr($sName) & _
		',"type":' & __au3dap_JsonStr($sType) & _
		',"value":' & __au3dap_JsonStr($sDisp) & _
		',"expandable":' & $sExpBool & _
		',"path":' & __au3dap_JsonStr($sPath) & '}'
EndFunc

Func __au3dap_FormatVal(ByRef $v, ByRef $sType, ByRef $sDisp, ByRef $bExpand)
	$bExpand = False

	If IsArray($v) Then
		Local $iDims = UBound($v, 0)
		Local $sDims = ""
		Local $d
		For $d = 1 To $iDims
			$sDims &= "[" & UBound($v, $d) & "]"
		Next
		$sType = "Array"
		$sDisp = "Array" & $sDims
		If $iDims >= 1 And UBound($v, 1) > 0 Then $bExpand = True
		Return
	EndIf

	If __au3dap_IsMap($v) Then
		Local $aKeys = __au3dap_MapKeys($v)
		Local $iCnt = 0
		If IsArray($aKeys) Then $iCnt = UBound($aKeys)
		$sType = "Map"
		$sDisp = "Map[" & $iCnt & "]"
		If $iCnt > 0 Then $bExpand = True
		Return
	EndIf

	If IsObj($v) Then
		; Never register/overwrite user ObjEvent handlers when inspecting COM objects.
		Local $sObjName = ObjName($v)
		If @error Or $sObjName = "" Then $sObjName = "Object"
		$sType = "Object"
		$sDisp = "<Object: " & $sObjName & ">"
		Return
	EndIf

	If IsDllStruct($v) Then
		$sType = "DllStruct"
		$sDisp = "<DllStruct size=" & DllStructGetSize($v) & " ptr=" & DllStructGetPtr($v) & ">"
		Return
	EndIf

	If IsFunc($v) Then
		$sType = VarGetType($v)
		$sDisp = "<Func: " & FuncName($v) & ">"
		Return
	EndIf

	If IsBinary($v) Then
		Local $iBLen = BinaryLen($v)
		Local $sHex = String($v)
		If StringLen($sHex) > 66 Then $sHex = StringLeft($sHex, 66) & "..."
		$sType = "Binary"
		$sDisp = "Binary[" & $iBLen & "] " & $sHex
		Return
	EndIf

	If IsHWnd($v) Then
		$sType = "HWnd"
		$sDisp = String($v)
		Return
	EndIf

	If IsPtr($v) Then
		$sType = "Ptr"
		$sDisp = String($v)
		Return
	EndIf

	If IsBool($v) Then
		$sType = "Bool"
		$sDisp = $v ? "True" : "False"
		Return
	EndIf

	If IsKeyword($v) Then
		$sType = "Keyword"
		Switch IsKeyword($v)
			Case 1
				$sDisp = "Default"
			Case 2
				$sDisp = "Null"
			Case Else
				$sDisp = String($v)
		EndSwitch
		Return
	EndIf

	If IsString($v) Then
		$sType = "String"
		Local $iSLen = StringLen($v)
		Local $sPreview = $v
		If $iSLen > 512 Then $sPreview = StringLeft($v, 512) & "... (" & $iSLen & " chars)"
		$sDisp = '"' & $sPreview & '"'
		Return
	EndIf

	$sType = VarGetType($v)
	$sDisp = String($v)
EndFunc

Func __au3dap_FormatLogValue(ByRef $v)
	If IsString($v) Then Return $v
	Local $sType = ""
	Local $sDisp = ""
	Local $bExp = False
	__au3dap_FormatVal($v, $sType, $sDisp, $bExp)
	Return $sDisp
EndFunc

Func __au3dap_ExpandValueJson(ByRef $__au3dap_v, $__au3dap_sBasePath)
	Local $__au3dap_sItems = ""
	Local $__au3dap_iCnt = 0
	Local $__au3dap_iLimit = 200

	If IsArray($__au3dap_v) Then
		Local $__au3dap_iDims = UBound($__au3dap_v, 0)
		Local $__au3dap_iRows = UBound($__au3dap_v, 1)
		Local $__au3dap_iMax = $__au3dap_iRows
		If $__au3dap_iMax > $__au3dap_iLimit Then $__au3dap_iMax = $__au3dap_iLimit

		If $__au3dap_iDims = 1 Then
			Local $__au3dap_i
			For $__au3dap_i = 0 To $__au3dap_iMax - 1
				Local $__au3dap_vItem = $__au3dap_v[$__au3dap_i]
				If $__au3dap_iCnt > 0 Then $__au3dap_sItems &= ","
				$__au3dap_sItems &= __au3dap_BuildVarItem("[" & $__au3dap_i & "]", $__au3dap_sBasePath & "[" & $__au3dap_i & "]", $__au3dap_vItem)
				$__au3dap_iCnt += 1
			Next
			Return $__au3dap_sItems
		EndIf

		If $__au3dap_iDims = 2 Then
			Local $__au3dap_iCols = UBound($__au3dap_v, 2)
			Local $__au3dap_r
			For $__au3dap_r = 0 To $__au3dap_iMax - 1
				If $__au3dap_iCnt > 0 Then $__au3dap_sItems &= ","
				Local $__au3dap_sRowExp = ($__au3dap_iCols > 0) ? "true" : "false"
				Local $__au3dap_sRowPath = ($__au3dap_iCols > 0) ? ("__au3dap_row:" & $__au3dap_r & ":" & $__au3dap_sBasePath) : ""
				$__au3dap_sItems &= '{"name":' & __au3dap_JsonStr("[" & $__au3dap_r & "]") & _
					',"type":"ArrayRow","value":' & __au3dap_JsonStr("[" & $__au3dap_iCols & "]") & _
					',"expandable":' & $__au3dap_sRowExp & ',"path":' & __au3dap_JsonStr($__au3dap_sRowPath) & '}'
				$__au3dap_iCnt += 1
			Next
			Return $__au3dap_sItems
		EndIf

		; 3D+ arrays: show dimension metadata safely.
		Local $__au3dap_d
		For $__au3dap_d = 1 To $__au3dap_iDims
			If $__au3dap_iCnt > 0 Then $__au3dap_sItems &= ","
			$__au3dap_sItems &= '{"name":' & __au3dap_JsonStr("dim" & $__au3dap_d) & ',"type":"Int32","value":' & __au3dap_JsonStr(String(UBound($__au3dap_v, $__au3dap_d))) & ',"expandable":false,"path":""}'
			$__au3dap_iCnt += 1
		Next
		Return $__au3dap_sItems
	EndIf

	If __au3dap_IsMap($__au3dap_v) Then
		Local $__au3dap_aKeys = __au3dap_MapKeys($__au3dap_v)
		If Not IsArray($__au3dap_aKeys) Then Return ""
		Local $__au3dap_iKMax = UBound($__au3dap_aKeys)
		If $__au3dap_iKMax > $__au3dap_iLimit Then $__au3dap_iKMax = $__au3dap_iLimit
		Local $__au3dap_k
		For $__au3dap_k = 0 To $__au3dap_iKMax - 1
			Local $__au3dap_vKey = $__au3dap_aKeys[$__au3dap_k]
			Local $__au3dap_sKeyExpr = ""
			Local $__au3dap_sDispKey = ""
			If IsInt($__au3dap_vKey) Then
				$__au3dap_sKeyExpr = String($__au3dap_vKey)
				$__au3dap_sDispKey = "[" & $__au3dap_vKey & "]"
			Else
				$__au3dap_sKeyExpr = __au3dap_AutoItQuote(String($__au3dap_vKey))
				$__au3dap_sDispKey = "[" & $__au3dap_sKeyExpr & "]"
			EndIf
			$__au3dap_MapExpTmp = $__au3dap_v
			Local $__au3dap_vElem = Execute("$__au3dap_MapExpTmp[" & $__au3dap_sKeyExpr & "]")
			Local $__au3dap_iExecErr = @error
			$__au3dap_MapExpTmp = 0
			If $__au3dap_iExecErr Then ContinueLoop
			If $__au3dap_iCnt > 0 Then $__au3dap_sItems &= ","
			$__au3dap_sItems &= __au3dap_BuildVarItem($__au3dap_sDispKey, $__au3dap_sBasePath & "[" & $__au3dap_sKeyExpr & "]", $__au3dap_vElem)
			$__au3dap_iCnt += 1
		Next
		Return $__au3dap_sItems
	EndIf

	Return ""
EndFunc

Func __au3dap_ExpandRowJson(ByRef $v, $sBasePath, $iRowIdx)
	If Not IsArray($v) Or UBound($v, 0) <> 2 Then Return ""
	If $iRowIdx < 0 Or $iRowIdx >= UBound($v, 1) Then Return ""
	Local $iCols = UBound($v, 2)
	If $iCols > 200 Then $iCols = 200
	Local $sItems = ""
	Local $c
	For $c = 0 To $iCols - 1
		Local $vCell = $v[$iRowIdx][$c]
		If $c > 0 Then $sItems &= ","
		$sItems &= __au3dap_BuildVarItem("[" & $iRowIdx & "][" & $c & "]", $sBasePath & "[" & $iRowIdx & "][" & $c & "]", $vCell)
	Next
	Return $sItems
EndFunc

; =============================================================================
; Win32 Named Pipe Client (kernel32.dll) with UTF-8 Newline Framing
; =============================================================================

Func __au3dap_PipeConnect($sPipeName)
	Local $hTimer = TimerInit()
	Local $hPipe = Ptr(-1)
	While TimerDiff($hTimer) < 15000
		; GENERIC_READ | GENERIC_WRITE = 0xC0000000, OPEN_EXISTING = 3
		Local $aRet = DllCall($__au3dap_Kernel32, "handle", "CreateFileW", _
			"wstr", $sPipeName, _
			"dword", 0xC0000000, _
			"dword", 0, _
			"ptr", 0, _
			"dword", 3, _
			"dword", 0, _
			"handle", 0)
		If Not @error And $aRet[0] <> Ptr(-1) And $aRet[0] <> Ptr(0) Then
			$hPipe = $aRet[0]
			ExitLoop
		EndIf

		DllCall($__au3dap_Kernel32, "bool", "WaitNamedPipeW", "wstr", $sPipeName, "dword", 250)
		Sleep(25)
	WEnd

	If $hPipe = Ptr(-1) Or $hPipe = Ptr(0) Then Return False
	$__au3dap_Pipe = $hPipe
	$__au3dap_ReadBin = Binary("")
	Return True
EndFunc

Func __au3dap_PipeClose()
	If $__au3dap_Pipe <> Ptr(-1) And $__au3dap_Pipe <> Ptr(0) And $__au3dap_Kernel32 <> -1 Then
		DllCall($__au3dap_Kernel32, "bool", "CloseHandle", "handle", $__au3dap_Pipe)
	EndIf
	$__au3dap_Pipe = Ptr(-1)
	$__au3dap_Connected = False
EndFunc

Func __au3dap_SendJson($sJson)
	If Not $__au3dap_Connected Or $__au3dap_Pipe = Ptr(-1) Then Return False
	Local $bData = StringToBinary($sJson & @LF, 4)
	Local $iTotal = BinaryLen($bData)
	Local $iOff = 1
	While $iOff <= $iTotal
		Local $iChunk = $iTotal - $iOff + 1
		If $iChunk > 65536 Then $iChunk = 65536
		Local $tBuf = DllStructCreate("byte[" & $iChunk & "]")
		DllStructSetData($tBuf, 1, BinaryMid($bData, $iOff, $iChunk))
		Local $aRet = DllCall($__au3dap_Kernel32, "bool", "WriteFile", _
			"handle", $__au3dap_Pipe, _
			"struct*", $tBuf, _
			"dword", $iChunk, _
			"dword*", 0, _
			"ptr", 0)
		If @error Or Not $aRet[0] Or $aRet[4] <= 0 Then
			$__au3dap_Connected = False
			Return False
		EndIf
		$iOff += $aRet[4]
	WEnd
	Return True
EndFunc

; Returns >0 bytes available, 0 if none ready, or -1 if pipe is broken/closed.
Func __au3dap_PipePeek()
	If Not $__au3dap_Connected Or $__au3dap_Pipe = Ptr(-1) Then Return -1
	Local $aRet = DllCall($__au3dap_Kernel32, "bool", "PeekNamedPipe", _
		"handle", $__au3dap_Pipe, _
		"ptr", 0, _
		"dword", 0, _
		"dword*", 0, _
		"dword*", 0, _
		"dword*", 0)
	If @error Or Not $aRet[0] Then
		$__au3dap_Connected = False
		Return -1
	EndIf
	Return $aRet[5]
EndFunc

Func __au3dap_PipeReadAvail($iMaxBytes)
	If $iMaxBytes <= 0 Then Return True
	If $iMaxBytes > 16384 Then $iMaxBytes = 16384
	Local $tBuf = DllStructCreate("byte[" & $iMaxBytes & "]")
	Local $aRet = DllCall($__au3dap_Kernel32, "bool", "ReadFile", _
		"handle", $__au3dap_Pipe, _
		"struct*", $tBuf, _
		"dword", $iMaxBytes, _
		"dword*", 0, _
		"ptr", 0)
	If @error Or Not $aRet[0] Or $aRet[4] <= 0 Then
		$__au3dap_Connected = False
		Return False
	EndIf
	$__au3dap_ReadBin &= BinaryMid(DllStructGetData($tBuf, 1), 1, $aRet[4])
	Return True
EndFunc

; Extracts one complete LF-delimited UTF-8 line from $__au3dap_ReadBin without splitting multibyte UTF-8.
Func __au3dap_PopBufferedLine()
	Local $iLen = BinaryLen($__au3dap_ReadBin)
	If $iLen = 0 Then Return SetError(1, 0, "")
	; Locate byte 0x0A directly in the hex form ("0x...") so DBCS Windows ANSI locales
	; (CP936/GBK, CP932/Shift-JIS, CP949) never skew byte offsets.
	Local $sHex = String($__au3dap_ReadBin)
	Local $iPos = 3
	Local $iLf = 0
	While True
		$iPos = StringInStr($sHex, "0A", 0, 1, $iPos)
		If $iPos = 0 Then ExitLoop
		If Mod($iPos, 2) = 1 Then
			$iLf = Int(($iPos - 1) / 2)
			ExitLoop
		EndIf
		$iPos += 1
	WEnd
	If $iLf = 0 Then Return SetError(1, 0, "")
	Local $bLine = BinaryMid($__au3dap_ReadBin, 1, $iLf - 1)
	If $iLf < $iLen Then
		$__au3dap_ReadBin = BinaryMid($__au3dap_ReadBin, $iLf + 1)
	Else
		$__au3dap_ReadBin = Binary("")
	EndIf
	Local $sLine = BinaryToString($bLine, 4)
	If StringRight($sLine, 1) = @CR Then $sLine = StringTrimRight($sLine, 1)
	Return SetError(0, 0, $sLine)
EndFunc

Func __au3dap_ReadLineBlocking()
	While $__au3dap_Connected
		Local $sLine = __au3dap_PopBufferedLine()
		If Not @error Then Return SetError(0, 0, $sLine)
		Local $iAvail = __au3dap_PipePeek()
		If $iAvail < 0 Then Return SetError(1, 0, "")
		If $iAvail > 0 Then
			If Not __au3dap_PipeReadAvail($iAvail) Then Return SetError(1, 0, "")
		Else
			Sleep(10)
		EndIf
	WEnd
	Return SetError(1, 0, "")
EndFunc

Func __au3dap_PollPipe()
	If Not $__au3dap_Connected Then Return
	Local $iAvail = __au3dap_PipePeek()
	While $iAvail > 0
		If Not __au3dap_PipeReadAvail($iAvail) Then Return
		$iAvail = __au3dap_PipePeek()
	WEnd
	While True
		Local $sMsg = __au3dap_PopBufferedLine()
		If @error Then ExitLoop
		Local $sCmd = __au3dap_JsonGetStr($sMsg, "cmd")
		Switch $sCmd
			Case "pause"
				$__au3dap_Mode = 5
			Case "setBreakpoints"
				__au3dap_ApplySetBreakpoints($sMsg)
			Case "config"
				__au3dap_ApplyConfig($sMsg)
			Case "terminate"
				__au3dap_DoTerminate()
				Return
		EndSwitch
	WEnd
EndFunc

; =============================================================================
; Pure-AutoIt3 JSON Encoder & Decoder
; =============================================================================

Func __au3dap_JsonStr($s)
	Local $iLen = StringLen($s)
	Local $sOut = '"'
	Local $i
	For $i = 1 To $iLen
		Local $sCh = StringMid($s, $i, 1)
		Local $iCode = AscW($sCh)
		Switch $iCode
			Case 34 ; "
				$sOut &= '\"'
			Case 92 ; \
				$sOut &= '\\'
			Case 8 ; BS
				$sOut &= '\b'
			Case 12 ; FF
				$sOut &= '\f'
			Case 10 ; LF
				$sOut &= '\n'
			Case 13 ; CR
				$sOut &= '\r'
			Case 9 ; TAB
				$sOut &= '\t'
			Case Else
				If $iCode >= 0 And $iCode < 32 Then
					$sOut &= '\u' & StringLower(Hex($iCode, 4))
				Else
					$sOut &= $sCh
				EndIf
		EndSwitch
	Next
	Return $sOut & '"'
EndFunc

Func __au3dap_JsonSkipWS($s, $iPos, $iLen)
	While $iPos <= $iLen
		Local $sCh = StringMid($s, $iPos, 1)
		If $sCh <> " " And $sCh <> @TAB And $sCh <> @CR And $sCh <> @LF Then ExitLoop
		$iPos += 1
	WEnd
	Return $iPos
EndFunc

; Parses a JSON string starting at opening '"' and advances $iPos past the closing '"'.
Func __au3dap_JsonParseString($s, ByRef $iPos, $iLen)
	If $iPos > $iLen Or StringMid($s, $iPos, 1) <> '"' Then Return ""
	$iPos += 1
	Local $sOut = ""
	While $iPos <= $iLen
		Local $sCh = StringMid($s, $iPos, 1)
		If $sCh = '"' Then
			$iPos += 1
			Return $sOut
		EndIf
		If $sCh = '\' And $iPos < $iLen Then
			$iPos += 1
			Local $sEsc = StringMid($s, $iPos, 1)
			Switch $sEsc
				Case '"', '\', '/'
					$sOut &= $sEsc
				Case 'b'
					$sOut &= Chr(8)
				Case 'f'
					$sOut &= Chr(12)
				Case 'n'
					$sOut &= @LF
				Case 'r'
					$sOut &= @CR
				Case 't'
					$sOut &= @TAB
				Case 'u'
					If $iPos + 4 <= $iLen Then
						Local $iCp = Dec(StringMid($s, $iPos + 1, 4))
						$sOut &= ChrW($iCp)
						$iPos += 4
					EndIf
				Case Else
					$sOut &= $sEsc
			EndSwitch
			$iPos += 1
			ContinueLoop
		EndIf
		$sOut &= $sCh
		$iPos += 1
	WEnd
	Return $sOut
EndFunc

; Advances $iPos past one complete JSON value (string, object, array, number, bool, null)
; and returns the raw slice of that value.
Func __au3dap_JsonSkipValue($s, ByRef $iPos, $iLen)
	$iPos = __au3dap_JsonSkipWS($s, $iPos, $iLen)
	If $iPos > $iLen Then Return ""
	Local $iStart = $iPos
	Local $sCh = StringMid($s, $iPos, 1)

	If $sCh = '"' Then
		__au3dap_JsonParseString($s, $iPos, $iLen)
		Return StringMid($s, $iStart, $iPos - $iStart)
	EndIf

	If $sCh = "{" Or $sCh = "[" Then
		Local $iDepth = 0
		Local $bInStr = False
		While $iPos <= $iLen
			$sCh = StringMid($s, $iPos, 1)
			If $bInStr Then
				If $sCh = '\' Then
					$iPos += 2
					ContinueLoop
				EndIf
				If $sCh = '"' Then $bInStr = False
			Else
				If $sCh = '"' Then
					$bInStr = True
				ElseIf $sCh = "{" Or $sCh = "[" Then
					$iDepth += 1
				ElseIf $sCh = "}" Or $sCh = "]" Then
					$iDepth -= 1
					If $iDepth <= 0 Then
						$iPos += 1
						ExitLoop
					EndIf
				EndIf
			EndIf
			$iPos += 1
		WEnd
		Return StringMid($s, $iStart, $iPos - $iStart)
	EndIf

	; Number, boolean, or null literal.
	While $iPos <= $iLen
		$sCh = StringMid($s, $iPos, 1)
		If $sCh = "," Or $sCh = "}" Or $sCh = "]" Or $sCh = " " Or $sCh = @TAB Or $sCh = @CR Or $sCh = @LF Then ExitLoop
		$iPos += 1
	WEnd
	Return StringMid($s, $iStart, $iPos - $iStart)
EndFunc

; Returns the raw JSON value slice for a top-level key in a JSON object, or "" if absent.
Func __au3dap_JsonGetRaw($sObj, $sKey)
	Local $iLen = StringLen($sObj)
	Local $iPos = __au3dap_JsonSkipWS($sObj, 1, $iLen)
	If $iPos > $iLen Or StringMid($sObj, $iPos, 1) <> "{" Then Return ""
	$iPos += 1

	While $iPos <= $iLen
		$iPos = __au3dap_JsonSkipWS($sObj, $iPos, $iLen)
		If $iPos > $iLen Or StringMid($sObj, $iPos, 1) = "}" Then ExitLoop
		If StringMid($sObj, $iPos, 1) <> '"' Then ExitLoop
		Local $sCurKey = __au3dap_JsonParseString($sObj, $iPos, $iLen)
		$iPos = __au3dap_JsonSkipWS($sObj, $iPos, $iLen)
		If $iPos > $iLen Or StringMid($sObj, $iPos, 1) <> ":" Then ExitLoop
		$iPos += 1
		Local $sRawVal = __au3dap_JsonSkipValue($sObj, $iPos, $iLen)
		If $sCurKey == $sKey Then Return $sRawVal
		$iPos = __au3dap_JsonSkipWS($sObj, $iPos, $iLen)
		If $iPos <= $iLen And StringMid($sObj, $iPos, 1) = "," Then $iPos += 1
	WEnd
	Return ""
EndFunc

Func __au3dap_JsonGetStr($sObj, $sKey)
	Local $sRaw = __au3dap_JsonGetRaw($sObj, $sKey)
	If $sRaw = "" Or StringLeft($sRaw, 1) <> '"' Then Return ""
	Local $iPos = 1
	Return __au3dap_JsonParseString($sRaw, $iPos, StringLen($sRaw))
EndFunc

Func __au3dap_JsonGetInt($sObj, $sKey)
	Local $sRaw = __au3dap_JsonGetRaw($sObj, $sKey)
	If $sRaw = "" Or $sRaw = "null" Then Return 0
	Return Int(Number($sRaw))
EndFunc

Func __au3dap_JsonGetBool($sObj, $sKey)
	Return (__au3dap_JsonGetRaw($sObj, $sKey) == "true")
EndFunc

; Returns a 2D array [N][2] of top-level [key, rawValue] entries for a JSON object, or 0 if empty.
Func __au3dap_JsonObjectEntries($sObj)
	Local $iLen = StringLen($sObj)
	Local $iPos = __au3dap_JsonSkipWS($sObj, 1, $iLen)
	If $iPos > $iLen Or StringMid($sObj, $iPos, 1) <> "{" Then Return 0
	$iPos += 1

	Local $iCap = 8
	Local $iCnt = 0
	Local $aRes[8][2]

	While $iPos <= $iLen
		$iPos = __au3dap_JsonSkipWS($sObj, $iPos, $iLen)
		If $iPos > $iLen Or StringMid($sObj, $iPos, 1) = "}" Then ExitLoop
		If StringMid($sObj, $iPos, 1) <> '"' Then ExitLoop
		Local $sKey = __au3dap_JsonParseString($sObj, $iPos, $iLen)
		$iPos = __au3dap_JsonSkipWS($sObj, $iPos, $iLen)
		If $iPos > $iLen Or StringMid($sObj, $iPos, 1) <> ":" Then ExitLoop
		$iPos += 1
		Local $sRaw = __au3dap_JsonSkipValue($sObj, $iPos, $iLen)
		If $iCnt >= $iCap Then
			$iCap *= 2
			ReDim $aRes[$iCap][2]
		EndIf
		$aRes[$iCnt][0] = $sKey
		$aRes[$iCnt][1] = $sRaw
		$iCnt += 1
		$iPos = __au3dap_JsonSkipWS($sObj, $iPos, $iLen)
		If $iPos <= $iLen And StringMid($sObj, $iPos, 1) = "," Then $iPos += 1
	WEnd

	If $iCnt = 0 Then Return 0
	ReDim $aRes[$iCnt][2]
	Return $aRes
EndFunc

; Returns a 1D array [N] of raw JSON element slices for a JSON array, or 0 if empty.
Func __au3dap_JsonArrayElements($sArr)
	Local $iLen = StringLen($sArr)
	Local $iPos = __au3dap_JsonSkipWS($sArr, 1, $iLen)
	If $iPos > $iLen Or StringMid($sArr, $iPos, 1) <> "[" Then Return 0
	$iPos += 1

	Local $iCap = 8
	Local $iCnt = 0
	Local $aRes[8]

	While $iPos <= $iLen
		$iPos = __au3dap_JsonSkipWS($sArr, $iPos, $iLen)
		If $iPos > $iLen Or StringMid($sArr, $iPos, 1) = "]" Then ExitLoop
		Local $sElem = __au3dap_JsonSkipValue($sArr, $iPos, $iLen)
		If $sElem = "" Then ExitLoop
		If $iCnt >= $iCap Then
			$iCap *= 2
			ReDim $aRes[$iCap]
		EndIf
		$aRes[$iCnt] = $sElem
		$iCnt += 1
		$iPos = __au3dap_JsonSkipWS($sArr, $iPos, $iLen)
		If $iPos <= $iLen And StringMid($sArr, $iPos, 1) = "," Then $iPos += 1
	WEnd

	If $iCnt = 0 Then Return 0
	ReDim $aRes[$iCnt]
	Return $aRes
EndFunc
