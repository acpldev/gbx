---
name: gbx-windows
description: Automate Windows desktop applications, windows, and system workflows using PowerShell, .NET Windows UI Automation (System.Windows.Automation), winget, and optional pywinauto/FlaUI without requiring macOS-specific tools.
---

# GBX Windows Desktop Automation

Drive Windows desktop applications cleanly via **PowerShell + Windows UI Automation (UIA)** first (structured control patterns that avoid stealing the mouse whenever possible), falling back to Win32 / visual capture only for custom-rendered canvases.

## 1. Tool Routing Decision Tree

### A. Process, Window & Package Lifecycle (PowerShell)
```powershell
# List visible top-level windows with PID and process name
Get-Process | Where-Object { $_.MainWindowHandle -ne 0 } |
  Select-Object Id, ProcessName, MainWindowTitle | Format-Table -AutoSize

# Launch app / URL / file without blocking
Start-Process "notepad.exe" -ArgumentList "C:\path\to\notes.txt"
Start-Process "https://example.com"

# Package and system queries
winget list --name "Chrome"
```

### B. Inspect & Operate Native Controls via Windows UI Automation (No Mouse Hijack)
Use built-in `.NET` `UIAutomationClient` directly from PowerShell (no third-party install required on Windows PowerShell 5.1; on PowerShell 7+, use `powershell.exe -NoProfile -Command ...` or `pywinauto`/`FlaUI`):
```powershell
# Dump interactive controls of a window matching a title substring
powershell.exe -NoProfile -Command '
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes
$root = [System.Windows.Automation.AutomationElement]::RootElement
$win = $root.FindAll("Children", [System.Windows.Automation.Condition]::TrueCondition) |
  Where-Object { $_.Current.Name -like "*Notepad*" } | Select-Object -First 1
if (-not $win) { throw "Window not found" }
$cond = New-Object System.Windows.Automation.PropertyCondition(
  [System.Windows.Automation.AutomationElement]::IsControlElementProperty, $true)
$win.FindAll("Descendants", $cond) | Select-Object -First 60 | ForEach-Object {
  $c = $_.Current
  [PSCustomObject]@{
    Name=$c.Name; Type=$c.ControlType.ProgrammaticName; Id=$c.AutomationId;
    Rect="$($c.BoundingRectangle.X),$($c.BoundingRectangle.Y),$($c.BoundingRectangle.Width),$($c.BoundingRectangle.Height)"
  }
} | ConvertTo-Json -Depth 3
'
```
- **Background pattern invocation (preferred over mouse clicks)**:
  - Buttons / menu items: `InvokePattern` (`$el.GetCurrentPattern([System.Windows.Automation.InvokePattern]::Pattern).Invoke()`).
  - Text boxes: `ValuePattern` (`SetValue("...")` — sets UTF-8/CJK text cleanly without touching the clipboard!).
  - Checkboxes / toggles: `TogglePattern` (`Toggle()`).
  - List / tab items: `SelectionItemPattern` (`Select()`).
  - Window minimize / maximize / close: `WindowPattern` (`SetWindowVisualState(...)`, `Close()`).

### C. Rich Python Automation & Visual Fallback
- For complex multi-step Win32 / WPF / WinUI / Qt flows, check if `pywinauto` (`backend="uia"`) is installed:
  ```powershell
  python -c "import pywinauto; print(pywinauto.__version__)"
  ```
- For visual verification screenshots (saves a clean PNG via `.NET System.Drawing`):
  ```powershell
  powershell.exe -NoProfile -Command '
  Add-Type -AssemblyName System.Windows.Forms, System.Drawing
  $b = [System.Windows.Forms.Screen]::PrimaryScreen.Bounds
  $bmp = New-Object System.Drawing.Bitmap($b.Width, $b.Height)
  $g = [System.Drawing.Graphics]::FromImage($bmp)
  $g.CopyFromScreen($b.Location, [System.Drawing.Point]::Empty, $b.Size)
  $bmp.Save("$env:TEMP\win-screen.png", [System.Drawing.Imaging.ImageFormat]::Png)
  '
  ```
- For browser tabs or Electron apps with remote debugging enabled, switch to the **`gbx-chrome`** skill (CDP / Playwright) instead of UIA or pixel clicks.

## 2. Guardrails
- Never attempt to bypass UAC prompts (`consent.exe`), Windows Security / Credential Manager dialogs, BitLocker, or password inputs.
- Prefer `ValuePattern.SetValue` over `Set-Clipboard` + `Ctrl+V` so the user's clipboard is preserved.
- Always pass `-NoProfile` when spawning `powershell.exe` / `pwsh` for deterministic, fast execution.
