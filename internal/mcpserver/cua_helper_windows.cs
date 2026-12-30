using System;
using System.Collections;
using System.Collections.Generic;
using System.Diagnostics;
using System.Drawing;
using System.Drawing.Drawing2D;
using System.Drawing.Imaging;
using System.IO;
using System.Runtime.InteropServices;
using System.Text;
using System.Threading;
using System.Web.Script.Serialization;
using System.Windows.Automation;

namespace GbxWindowsCua
{
    internal static class NativeMethods
    {
        public delegate bool EnumWindowsProc(IntPtr hWnd, IntPtr lParam);

        [StructLayout(LayoutKind.Sequential)]
        public struct RECT
        {
            public int Left;
            public int Top;
            public int Right;
            public int Bottom;
        }

        [StructLayout(LayoutKind.Sequential)]
        public struct POINT
        {
            public int X;
            public int Y;
        }

        [StructLayout(LayoutKind.Sequential)]
        public struct INPUT
        {
            public uint type;
            public InputUnion U;
        }

        [StructLayout(LayoutKind.Explicit)]
        public struct InputUnion
        {
            [FieldOffset(0)]
            public MOUSEINPUT mi;
            [FieldOffset(0)]
            public KEYBDINPUT ki;
            [FieldOffset(0)]
            public HARDWAREINPUT hi;
        }

        [StructLayout(LayoutKind.Sequential)]
        public struct MOUSEINPUT
        {
            public int dx;
            public int dy;
            public uint mouseData;
            public uint dwFlags;
            public uint time;
            public IntPtr dwExtraInfo;
        }

        [StructLayout(LayoutKind.Sequential)]
        public struct KEYBDINPUT
        {
            public ushort wVk;
            public ushort wScan;
            public uint dwFlags;
            public uint time;
            public IntPtr dwExtraInfo;
        }

        [StructLayout(LayoutKind.Sequential)]
        public struct HARDWAREINPUT
        {
            public uint uMsg;
            public ushort wParamL;
            public ushort wParamH;
        }

        public const int DWMWA_EXTENDED_FRAME_BOUNDS = 9;
        public const int DWMWA_CLOAKED = 14;

        public const uint PW_RENDERFULLCONTENT = 0x00000002;

        public const int SW_SHOWNOACTIVATE = 4;
        public const int SW_MINIMIZE = 6;
        public const int SW_RESTORE = 9;

        public const uint WM_CLOSE = 0x0010;
        public const uint WM_KEYDOWN = 0x0100;
        public const uint WM_KEYUP = 0x0101;
        public const uint WM_CHAR = 0x0102;
        public const uint WM_MOUSEMOVE = 0x0200;
        public const uint WM_LBUTTONDOWN = 0x0201;
        public const uint WM_LBUTTONUP = 0x0202;
        public const uint WM_LBUTTONDBLCLK = 0x0203;
        public const uint WM_RBUTTONDOWN = 0x0204;
        public const uint WM_RBUTTONUP = 0x0205;
        public const uint WM_MOUSEWHEEL = 0x020A;
        public const uint WM_MOUSEHWHEEL = 0x020E;

        public const uint INPUT_MOUSE = 0;
        public const uint INPUT_KEYBOARD = 1;

        public const uint MOUSEEVENTF_MOVE = 0x0001;
        public const uint MOUSEEVENTF_LEFTDOWN = 0x0002;
        public const uint MOUSEEVENTF_LEFTUP = 0x0004;
        public const uint MOUSEEVENTF_RIGHTDOWN = 0x0008;
        public const uint MOUSEEVENTF_RIGHTUP = 0x0010;
        public const uint MOUSEEVENTF_WHEEL = 0x0800;
        public const uint MOUSEEVENTF_HWHEEL = 0x1000;
        public const uint MOUSEEVENTF_VIRTUALDESK = 0x4000;
        public const uint MOUSEEVENTF_ABSOLUTE = 0x8000;

        public const uint KEYEVENTF_KEYUP = 0x0002;
        public const uint KEYEVENTF_UNICODE = 0x0004;

        public const int SM_XVIRTUALSCREEN = 76;
        public const int SM_YVIRTUALSCREEN = 77;
        public const int SM_CXVIRTUALSCREEN = 78;
        public const int SM_CYVIRTUALSCREEN = 79;

        public const int WHEEL_DELTA = 120;

        [DllImport("user32.dll")]
        public static extern bool EnumWindows(EnumWindowsProc lpEnumFunc, IntPtr lParam);

        [DllImport("user32.dll")]
        public static extern bool IsWindow(IntPtr hWnd);

        [DllImport("user32.dll")]
        public static extern bool IsWindowVisible(IntPtr hWnd);

        [DllImport("user32.dll")]
        public static extern bool IsIconic(IntPtr hWnd);

        [DllImport("user32.dll", CharSet = CharSet.Unicode)]
        public static extern int GetWindowTextLength(IntPtr hWnd);

        [DllImport("user32.dll", CharSet = CharSet.Unicode)]
        public static extern int GetWindowText(IntPtr hWnd, StringBuilder lpString, int nMaxCount);

        [DllImport("user32.dll")]
        public static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint lpdwProcessId);

        [DllImport("user32.dll")]
        public static extern bool GetWindowRect(IntPtr hWnd, out RECT lpRect);

        [DllImport("user32.dll")]
        public static extern IntPtr GetForegroundWindow();

        [DllImport("user32.dll")]
        public static extern bool SetForegroundWindow(IntPtr hWnd);

        [DllImport("user32.dll")]
        public static extern bool ShowWindow(IntPtr hWnd, int nCmdShow);

        [DllImport("user32.dll")]
        public static extern bool MoveWindow(IntPtr hWnd, int X, int Y, int nWidth, int nHeight, bool bRepaint);

        [DllImport("user32.dll")]
        public static extern bool PostMessage(IntPtr hWnd, uint Msg, IntPtr wParam, IntPtr lParam);

        [DllImport("user32.dll")]
        public static extern bool PrintWindow(IntPtr hWnd, IntPtr hdcBlt, uint nFlags);

        [DllImport("user32.dll", CharSet = CharSet.Unicode)]
        public static extern IntPtr FindWindow(string lpClassName, string lpWindowName);

        [DllImport("user32.dll", CharSet = CharSet.Unicode)]
        public static extern IntPtr FindWindowEx(IntPtr hwndParent, IntPtr hwndChildAfter, string lpszClass, string lpszWindow);

        [DllImport("user32.dll")]
        public static extern bool ScreenToClient(IntPtr hWnd, ref POINT lpPoint);

        [DllImport("user32.dll")]
        public static extern bool GetCursorPos(out POINT lpPoint);

        [DllImport("user32.dll")]
        public static extern bool SetCursorPos(int X, int Y);

        [DllImport("user32.dll")]
        public static extern int GetSystemMetrics(int nIndex);

        [DllImport("user32.dll", SetLastError = true)]
        public static extern uint SendInput(uint nInputs, INPUT[] pInputs, int cbSize);

        [DllImport("user32.dll")]
        public static extern bool SetProcessDPIAware();

        [DllImport("user32.dll")]
        public static extern bool SetProcessDpiAwarenessContext(IntPtr value);

        [DllImport("user32.dll")]
        public static extern uint GetDpiForWindow(IntPtr hwnd);

        [DllImport("dwmapi.dll")]
        public static extern int DwmGetWindowAttribute(IntPtr hwnd, int dwAttribute, out RECT pvAttribute, int cbAttribute);

        [DllImport("dwmapi.dll")]
        public static extern int DwmGetWindowAttribute(IntPtr hwnd, int dwAttribute, out int pvAttribute, int cbAttribute);
    }

    internal sealed class WindowEntry
    {
        public IntPtr Hwnd;
        public long WindowId;
        public int Pid;
        public string App;
        public string BundleName;
        public string BundleId;
        public string Title;
        public bool Frontmost;
        public bool IsOnScreen;
        public int Layer;
        public double DisplayScale;
        public double X;
        public double Y;
        public double Width;
        public double Height;

        public Dictionary<string, object> ToMap()
        {
            Dictionary<string, object> bounds = new Dictionary<string, object>();
            bounds["x"] = X;
            bounds["y"] = Y;
            bounds["width"] = Width;
            bounds["height"] = Height;

            Dictionary<string, object> m = new Dictionary<string, object>();
            m["window_id"] = WindowId;
            m["pid"] = Pid;
            m["app"] = App;
            m["bundle_name"] = BundleName;
            m["bundle_id"] = BundleId;
            m["title"] = Title;
            m["frontmost"] = Frontmost;
            m["is_on_screen"] = IsOnScreen;
            m["layer"] = Layer;
            m["display_scale"] = DisplayScale;
            m["bounds"] = bounds;
            return m;
        }
    }

    internal sealed class RefEntry
    {
        public int SnapshotId;
        public string Scope;
        public string Ref;
        public string QualifiedRef;
        public string Role;
        public string Label;
        public AutomationElement Element;
        public IntPtr Hwnd;
        public int Pid;
        public string App;
        public string BundleName;
        public string BundleId;
        public double[] Box;
        public double[] LiveBox;
        public bool Secure;
        public bool Editable;
    }

    internal sealed class ShotMeta
    {
        public bool FullScreen;
        public long WindowId;
        public double WindowLeft;
        public double WindowTop;
        public double WindowWidth;
        public double WindowHeight;
        public double OriginX;
        public double OriginY;
        public double CropX;
        public double CropY;
        public double ScaleX;
        public double ScaleY;
        public int ImageWidth;
        public int ImageHeight;
    }

    public static class Program
    {
        private static readonly string[] ValidActions = new string[]
        {
            "press", "set_value", "focus", "activate", "raise", "menu",
            "move_window", "resize_window", "minimize_window", "unminimize_window", "close_window",
            "open_app", "quit_app",
            "click", "double_click", "right_click", "move", "drag", "scroll",
            "type", "hotkey", "key", "wait"
        };

        private static readonly HashSet<string> BlockedApps = new HashSet<string>(StringComparer.OrdinalIgnoreCase)
        {
            "consent", "consent.exe",
            "credentialuibroker", "credentialuibroker.exe",
            "logonui", "logonui.exe",
            "lockapp", "lockapp.exe",
            "sechealthui", "sechealthui.exe",
            "lsass", "lsass.exe",
            "winlogon", "winlogon.exe",
            "securityagent", "keychain access", "coreautha",
            "coreservicesuiagent", "localauthenticationuiagent", "authkituiservice",
            "usernotificationcenter", "screensaverengine", "loginwindow", "authorizationhost",
            "com.apple.securityagent", "com.apple.localauthentication.uiagent",
            "com.apple.coreservices.uiagent", "com.apple.authkituiservice",
            "com.apple.security.authorizationhost", "com.apple.usernotificationcenter",
            "com.apple.loginwindow", "com.apple.screensaver.engine", "com.apple.keychainaccess"
        };

        private static readonly JavaScriptSerializer Json = CreateSerializer();
        private static int _snapshotSeq = 0;
        private static readonly Dictionary<int, Dictionary<string, RefEntry>> _snapshots = new Dictionary<int, Dictionary<string, RefEntry>>();
        private static Dictionary<string, RefEntry> _latestRefs = new Dictionary<string, RefEntry>();
        private static readonly Dictionary<long, int> _latestSnapshotByWindow = new Dictionary<long, int>();
        private static readonly Dictionary<string, int> _latestSnapshotByScope = new Dictionary<string, int>(StringComparer.OrdinalIgnoreCase);
        private static ShotMeta _lastShot = null;

        private static JavaScriptSerializer CreateSerializer()
        {
            JavaScriptSerializer s = new JavaScriptSerializer();
            s.MaxJsonLength = 64 * 1024 * 1024;
            return s;
        }

        [STAThread]
        public static int Main(string[] args)
        {
            EnableDpiAwareness();
            Console.InputEncoding = new UTF8Encoding(false);
            Console.OutputEncoding = new UTF8Encoding(false);

            string line;
            while ((line = Console.In.ReadLine()) != null)
            {
                string trimmed = line.Trim();
                if (trimmed.Length == 0)
                {
                    continue;
                }
                Dictionary<string, object> resp = new Dictionary<string, object>();
                try
                {
                    Dictionary<string, object> req = Json.DeserializeObject(trimmed) as Dictionary<string, object>;
                    if (req == null)
                    {
                        throw new Exception("invalid JSON request");
                    }
                    string op = GetString(req, "op", "").ToLowerInvariant();
                    Dictionary<string, object> p = GetMap(req, "params");
                    if (p == null)
                    {
                        p = new Dictionary<string, object>();
                    }
                    object result;
                    switch (op)
                    {
                        case "status":
                            result = HandleStatus();
                            break;
                        case "list_windows":
                            result = HandleListWindows(p);
                            break;
                        case "inspect":
                            result = HandleInspect(p);
                            break;
                        case "screenshot":
                            result = HandleScreenshot(p);
                            break;
                        case "act":
                            result = HandleAct(p);
                            break;
                        case "ocr_image":
                            throw new Exception("host-native OCR (op=ocr_image) is currently implemented via Apple Vision on macOS; on Windows hosts use mobile_inspect or mobile_screenshot(detect_visual=true)");
                        case "selftest":
                            result = HandleSelfTest();
                            break;
                        default:
                            throw new Exception("unsupported op: " + op);
                    }
                    resp["ok"] = true;
                    resp["result"] = result;
                }
                catch (Exception ex)
                {
                    resp["ok"] = false;
                    resp["error"] = ex.Message;
                }
                Console.Out.WriteLine(Json.Serialize(resp));
                Console.Out.Flush();
            }
            return 0;
        }

        private static Dictionary<string, object> HandleStatus()
        {
            Dictionary<string, object> front = new Dictionary<string, object>();
            IntPtr fg = NativeMethods.GetForegroundWindow();
            if (fg != IntPtr.Zero)
            {
                uint pid = 0;
                NativeMethods.GetWindowThreadProcessId(fg, out pid);
                if (pid > 0)
                {
                    string procName = "";
                    try
                    {
                        using (Process proc = Process.GetProcessById((int)pid))
                        {
                            procName = proc.ProcessName;
                        }
                    }
                    catch { }
                    front["app"] = procName;
                    front["bundle_id"] = procName.Length > 0 ? (procName + ".exe").ToLowerInvariant() : "";
                    front["pid"] = (int)pid;
                }
            }
            Dictionary<string, object> res = new Dictionary<string, object>();
            res["accessibility"] = true;
            res["screen_recording"] = true;
            res["helper_pid"] = Process.GetCurrentProcess().Id;
            res["frontmost_app"] = front;
            return res;
        }

        private static List<string> ParseAllowedAppsPolicy(Dictionary<string, object> p, bool required)
        {
            if (p == null || !p.ContainsKey("allowed_apps"))
            {
                if (required)
                {
                    throw new Exception("allowed_apps policy missing from request");
                }
                return new List<string>();
            }
            object v = p["allowed_apps"];
            if (v == null || v is string || !(v is IEnumerable))
            {
                throw new Exception("allowed_apps must be an array of strings");
            }
            return GetStringList(p, "allowed_apps");
        }

        private static Dictionary<string, object> HandleSelfTest()
        {
            List<string> checks = new List<string>();
            if (!IsBlockedApp("consent", "consent.exe")) throw new Exception("selftest failed: block_consent");
            checks.Add("block_consent");
            if (!IsBlockedApp("CoreServicesUIAgent", "com.apple.coreservices.uiagent")) throw new Exception("selftest failed: block_coreservices");
            checks.Add("block_coreservices");
            List<string> allowCalc = new List<string> { "calc.exe" };
            if (IsAppPermitted("notepad", "notepad.exe", "notepad.exe", allowCalc)) throw new Exception("selftest failed: allowlist_blocks_notepad");
            if (!IsAppPermitted("calc", "calc.exe", "calc.exe", allowCalc)) throw new Exception("selftest failed: allowlist_allows_calc");
            checks.Add("allowlist_enforcement");

            bool missingThrew = false;
            try { ParseAllowedAppsPolicy(new Dictionary<string, object>(), true); }
            catch { missingThrew = true; }
            if (!missingThrew) throw new Exception("selftest failed: policy_absent_fails_closed");
            Dictionary<string, object> emptyPol = new Dictionary<string, object>();
            emptyPol["allowed_apps"] = new object[0];
            if (ParseAllowedAppsPolicy(emptyPol, true).Count != 0) throw new Exception("selftest failed: policy_empty_unrestricted");
            checks.Add("policy_absent_vs_empty");

            if (MapKeyToVK("enter") != 0x0D || MapKeyToVK("esc") != 0x1B || MapKeyToVK("a") != (ushort)'A')
                throw new Exception("selftest failed: map_vk");
            checks.Add("map_vk");

            if (Truncate("  hello world  ", 5) != "hello...") throw new Exception("selftest failed: truncate");
            checks.Add("truncate");

            if (NormalizeRoleRoot("web", false) != "Document" || NormalizeRoleRoot("AXWebArea", false) != "Document" || NormalizeRoleRoot("", true) != "Document" || NormalizeRoleRoot("dialog", false) != "dialog" || NormalizeRoleRoot("modal", true) != "dialog" || NormalizeRoleRoot("portal", false) != "dialog" || NormalizeRoleRoot("Pane", false) != "Pane" || NormalizeRoleRoot("", false) != "")
                throw new Exception("selftest failed: normalize_role_root");
            checks.Add("normalize_role_root");

            int parsedSid;
            string parsedBare;
            if (!ParseQualifiedRefKey("s7:e3", out parsedSid, out parsedBare) || parsedSid != 7 || parsedBare != "e3" || ParseQualifiedRefKey("e3", out parsedSid, out parsedBare))
                throw new Exception("selftest failed: parse_qualified_ref");
            checks.Add("parse_qualified_ref");

            if (EvaluateRefFreshness("s2:e1", 2, 2, 100, 100, true, "Button", "OK", false, true, true, "Button", "OK", false, true) != null)
                throw new Exception("selftest failed: ref_freshness_valid");
            if (EvaluateRefFreshness("s1:e1", 1, 2, 100, 100, true, "Button", "OK", false, true, true, "Button", "OK", false, true) == null)
                throw new Exception("selftest failed: ref_freshness_superseded");
            if (EvaluateRefFreshness("s2:e1", 2, 2, 100, 100, true, "Button", "Cancel", false, true, true, "Button", "Delete", false, true) == null)
                throw new Exception("selftest failed: ref_freshness_label_drift");
            if (EvaluateRefFreshness("s2:e1", 2, 2, 100, 100, true, "Button", "OK", false, true, false, "", "", false, false) == null)
                throw new Exception("selftest failed: ref_freshness_unavailable");
            checks.Add("ref_freshness");

            List<string> taRoles = new List<string> { "textarea" };
            if (!MatchesRoleFilter(taRoles, "EditText", "", true) || MatchesRoleFilter(taRoles, "Button", "", false))
                throw new Exception("selftest failed: role_filter");
            checks.Add("role_filter");

            Dictionary<string, object> res = new Dictionary<string, object>();
            res["ok"] = true;
            res["checks"] = checks;
            return res;
        }

        private static void EnableDpiAwareness()
        {
            try
            {
                // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
                NativeMethods.SetProcessDpiAwarenessContext(new IntPtr(-4));
                return;
            }
            catch
            {
            }
            try
            {
                NativeMethods.SetProcessDPIAware();
            }
            catch
            {
            }
        }

        private static bool IsBlockedApp(string app, string bundleId)
        {
            if (!string.IsNullOrEmpty(app) && BlockedApps.Contains(app.Trim()))
            {
                return true;
            }
            if (!string.IsNullOrEmpty(bundleId) && BlockedApps.Contains(bundleId.Trim()))
            {
                return true;
            }
            return false;
        }

        private static bool IsAppPermitted(string app, string bundleName, string bundleId, List<string> allowed)
        {
            if (IsBlockedApp(app, bundleId) || IsBlockedApp(bundleName, bundleId))
            {
                return false;
            }
            if (allowed == null || allowed.Count == 0)
            {
                return true;
            }
            for (int i = 0; i < allowed.Count; i++)
            {
                string want = allowed[i].Trim();
                if (want.Length == 0)
                {
                    continue;
                }
                if (string.Equals(app, want, StringComparison.OrdinalIgnoreCase) ||
                    string.Equals(bundleName, want, StringComparison.OrdinalIgnoreCase) ||
                    string.Equals(bundleId, want, StringComparison.OrdinalIgnoreCase))
                {
                    return true;
                }
            }
            return false;
        }

        private static List<WindowEntry> EnumerateWindows(bool includeOffscreen, string appFilter, List<string> allowed)
        {
            List<WindowEntry> list = new List<WindowEntry>();
            IntPtr fg = NativeMethods.GetForegroundWindow();
            Dictionary<uint, string> procCache = new Dictionary<uint, string>();
            int selfPid = Process.GetCurrentProcess().Id;
            int order = 0;

            NativeMethods.EnumWindows(delegate(IntPtr hWnd, IntPtr lParam)
            {
                bool visible = NativeMethods.IsWindowVisible(hWnd);
                if (!visible && !includeOffscreen)
                {
                    return true;
                }
                int cloaked = 0;
                try
                {
                    if (NativeMethods.DwmGetWindowAttribute(hWnd, NativeMethods.DWMWA_CLOAKED, out cloaked, Marshal.SizeOf(typeof(int))) == 0 && cloaked != 0)
                    {
                        if (!includeOffscreen)
                        {
                            return true;
                        }
                    }
                }
                catch
                {
                }

                int titleLen = NativeMethods.GetWindowTextLength(hWnd);
                string title = "";
                if (titleLen > 0)
                {
                    StringBuilder sb = new StringBuilder(titleLen + 1);
                    NativeMethods.GetWindowText(hWnd, sb, sb.Capacity);
                    title = sb.ToString();
                }

                uint pid;
                NativeMethods.GetWindowThreadProcessId(hWnd, out pid);
                if (pid == 0 || (int)pid == selfPid)
                {
                    return true;
                }

                string procName;
                if (!procCache.TryGetValue(pid, out procName))
                {
                    try
                    {
                        using (Process proc = Process.GetProcessById((int)pid))
                        {
                            procName = proc.ProcessName;
                        }
                    }
                    catch
                    {
                        procName = "";
                    }
                    procCache[pid] = procName;
                }
                if (string.IsNullOrEmpty(procName))
                {
                    return true;
                }

                NativeMethods.RECT rect;
                bool hasRect = false;
                try
                {
                    if (NativeMethods.DwmGetWindowAttribute(hWnd, NativeMethods.DWMWA_EXTENDED_FRAME_BOUNDS, out rect, Marshal.SizeOf(typeof(NativeMethods.RECT))) == 0)
                    {
                        hasRect = true;
                    }
                }
                catch
                {
                    rect = new NativeMethods.RECT();
                }
                if (!hasRect)
                {
                    if (!NativeMethods.GetWindowRect(hWnd, out rect))
                    {
                        return true;
                    }
                }

                int w = rect.Right - rect.Left;
                int h = rect.Bottom - rect.Top;
                bool iconic = NativeMethods.IsIconic(hWnd);
                bool onScreen = visible && !iconic && cloaked == 0 && w > 1 && h > 1;
                if (!onScreen && !includeOffscreen)
                {
                    return true;
                }
                if (string.IsNullOrEmpty(title) && !onScreen)
                {
                    return true;
                }

                string bundleName = procName + ".exe";
                string bundleId = bundleName.ToLowerInvariant();
                if (!IsAppPermitted(procName, bundleName, bundleId, allowed))
                {
                    return true;
                }
                if (!string.IsNullOrEmpty(appFilter))
                {
                    string f = appFilter.ToLowerInvariant();
                    if (procName.ToLowerInvariant().IndexOf(f) < 0 &&
                        bundleId.IndexOf(f) < 0 &&
                        title.ToLowerInvariant().IndexOf(f) < 0)
                    {
                        return true;
                    }
                }

                double scale = 1.0;
                try
                {
                    uint dpi = NativeMethods.GetDpiForWindow(hWnd);
                    if (dpi >= 96)
                    {
                        scale = Math.Round((double)dpi / 96.0, 2);
                    }
                }
                catch
                {
                }

                WindowEntry entry = new WindowEntry();
                entry.Hwnd = hWnd;
                entry.WindowId = hWnd.ToInt64();
                entry.Pid = (int)pid;
                entry.App = procName;
                entry.BundleName = bundleName;
                entry.BundleId = bundleId;
                entry.Title = title;
                entry.Frontmost = (hWnd == fg);
                entry.IsOnScreen = onScreen;
                entry.Layer = order++;
                entry.DisplayScale = scale;
                entry.X = rect.Left;
                entry.Y = rect.Top;
                entry.Width = Math.Max(0, w);
                entry.Height = Math.Max(0, h);
                list.Add(entry);
                return true;
            }, IntPtr.Zero);

            return list;
        }

        private static bool MatchesTitleSelector(string winTitle, string exactTitle, string containsTitle)
        {
            string exact = (exactTitle ?? "").Trim();
            string sub = (containsTitle ?? "").Trim();
            string wt = (winTitle ?? "").Trim();
            if (exact.Length > 0 && !string.Equals(wt, exact, StringComparison.OrdinalIgnoreCase))
            {
                return false;
            }
            if (sub.Length > 0 && wt.ToLowerInvariant().IndexOf(sub.ToLowerInvariant()) < 0)
            {
                return false;
            }
            return true;
        }

        private static WindowEntry ResolveTargetWindow(Dictionary<string, object> p, List<string> allowed, bool requireMatch)
        {
            long wid = GetLong(p, "window_id", 0);
            int pid = GetInt(p, "pid", 0);
            string app = GetString(p, "app", "").Trim();
            string exactTitle = GetString(p, "title", "").Trim();
            string containsTitle = GetString(p, "title_contains", "").Trim();
            bool hasTitle = exactTitle.Length > 0 || containsTitle.Length > 0;
            List<WindowEntry> all = EnumerateWindows(true, "", allowed);

            if (wid != 0)
            {
                for (int i = 0; i < all.Count; i++)
                {
                    if (all[i].WindowId == wid)
                    {
                        return all[i];
                    }
                }
                if (hasTitle)
                {
                    for (int i = 0; i < all.Count; i++)
                    {
                        WindowEntry w = all[i];
                        if (w.WindowId != wid && (pid <= 0 || w.Pid == pid) && MatchesTitleSelector(w.Title, exactTitle, containsTitle))
                        {
                            return w;
                        }
                    }
                }
                if (requireMatch)
                {
                    throw new Exception("window_id " + wid + " not found");
                }
                return null;
            }
            if (pid > 0)
            {
                WindowEntry best = null;
                for (int i = 0; i < all.Count; i++)
                {
                    if (all[i].Pid == pid && (!hasTitle || MatchesTitleSelector(all[i].Title, exactTitle, containsTitle)))
                    {
                        if (best == null || all[i].IsOnScreen)
                        {
                            best = all[i];
                            if (best.IsOnScreen)
                            {
                                break;
                            }
                        }
                    }
                }
                if (best != null)
                {
                    return best;
                }
                if (requireMatch)
                {
                    throw new Exception("no window found for pid " + pid);
                }
                return null;
            }
            if (app.Length > 0)
            {
                if (IsBlockedApp(app, app))
                {
                    throw new Exception("access to sensitive system application '" + app + "' is blocked");
                }
                string lower = app.ToLowerInvariant();
                WindowEntry best = null;
                for (int i = 0; i < all.Count; i++)
                {
                    WindowEntry w = all[i];
                    if ((string.Equals(w.App, app, StringComparison.OrdinalIgnoreCase) ||
                        string.Equals(w.BundleName, app, StringComparison.OrdinalIgnoreCase) ||
                        string.Equals(w.BundleId, app, StringComparison.OrdinalIgnoreCase)) &&
                        (!hasTitle || MatchesTitleSelector(w.Title, exactTitle, containsTitle)))
                    {
                        if (best == null || w.IsOnScreen)
                        {
                            best = w;
                            if (best.IsOnScreen)
                            {
                                break;
                            }
                        }
                    }
                }
                if (best == null)
                {
                    for (int i = 0; i < all.Count; i++)
                    {
                        WindowEntry w = all[i];
                        if ((w.App.ToLowerInvariant().IndexOf(lower) >= 0 ||
                            w.BundleId.IndexOf(lower) >= 0 ||
                            w.Title.ToLowerInvariant().IndexOf(lower) >= 0) &&
                            (!hasTitle || MatchesTitleSelector(w.Title, exactTitle, containsTitle)))
                        {
                            best = w;
                            if (w.IsOnScreen)
                            {
                                break;
                            }
                        }
                    }
                }
                if (best != null)
                {
                    return best;
                }
                if (requireMatch)
                {
                    throw new Exception("no window found matching app '" + app + "'");
                }
                return null;
            }
            if (hasTitle)
            {
                WindowEntry best = null;
                for (int i = 0; i < all.Count; i++)
                {
                    WindowEntry w = all[i];
                    if (MatchesTitleSelector(w.Title, exactTitle, containsTitle))
                    {
                        if (best == null || w.IsOnScreen)
                        {
                            best = w;
                            if (best.IsOnScreen)
                            {
                                break;
                            }
                        }
                    }
                }
                if (best != null)
                {
                    return best;
                }
                if (requireMatch)
                {
                    throw new Exception("no window found matching title selector");
                }
                return null;
            }

            for (int i = 0; i < all.Count; i++)
            {
                if (all[i].Frontmost && all[i].IsOnScreen)
                {
                    return all[i];
                }
            }
            for (int i = 0; i < all.Count; i++)
            {
                if (all[i].IsOnScreen)
                {
                    return all[i];
                }
            }
            return all.Count > 0 ? all[0] : null;
        }

        private static Dictionary<string, object> HandleListWindows(Dictionary<string, object> p)
        {
            string appFilter = GetString(p, "app", "").Trim();
            bool includeOffscreen = GetBool(p, "include_offscreen", false);
            List<string> allowed = GetStringList(p, "allowed_apps");
            List<WindowEntry> wins = EnumerateWindows(includeOffscreen, appFilter, allowed);

            List<object> winMaps = new List<object>(wins.Count);
            for (int i = 0; i < wins.Count; i++)
            {
                winMaps.Add(wins[i].ToMap());
            }

            Dictionary<string, object> res = new Dictionary<string, object>();
            res["accessibility"] = true;
            res["screen_recording"] = true;
            res["helper_pid"] = Process.GetCurrentProcess().Id;
            res["windows"] = winMaps;
            return res;
        }

        private static string ControlTypeToRole(ControlType ct)
        {
            if (ct == null)
            {
                return "Control";
            }
            if (ct == ControlType.Button) return "Button";
            if (ct == ControlType.Edit) return "EditText";
            if (ct == ControlType.Document) return "Document";
            if (ct == ControlType.Text) return "StaticText";
            if (ct == ControlType.CheckBox) return "CheckBox";
            if (ct == ControlType.RadioButton) return "RadioButton";
            if (ct == ControlType.ComboBox) return "ComboBox";
            if (ct == ControlType.ListItem) return "ListItem";
            if (ct == ControlType.List) return "List";
            if (ct == ControlType.MenuItem) return "MenuItem";
            if (ct == ControlType.MenuBar) return "MenuBar";
            if (ct == ControlType.Menu) return "Menu";
            if (ct == ControlType.TabItem) return "TabItem";
            if (ct == ControlType.Tab) return "Tab";
            if (ct == ControlType.TreeItem) return "TreeItem";
            if (ct == ControlType.Tree) return "Tree";
            if (ct == ControlType.Hyperlink) return "Link";
            if (ct == ControlType.Slider) return "Slider";
            if (ct == ControlType.Spinner) return "Spinner";
            if (ct == ControlType.SplitButton) return "SplitButton";
            if (ct == ControlType.DataItem) return "DataItem";
            if (ct == ControlType.ScrollBar) return "ScrollBar";
            if (ct == ControlType.ToolBar) return "ToolBar";
            if (ct == ControlType.Window) return "Window";
            if (ct == ControlType.Pane) return "Pane";
            if (ct == ControlType.Group) return "Group";
            if (ct == ControlType.Image) return "Image";
            string prog = ct.ProgrammaticName ?? "Control";
            int dot = prog.LastIndexOf('.');
            return dot >= 0 && dot + 1 < prog.Length ? prog.Substring(dot + 1) : prog;
        }

        private static bool IsInteractiveRole(string role)
        {
            switch (role)
            {
                case "Button":
                case "EditText":
                case "Document":
                case "CheckBox":
                case "RadioButton":
                case "ComboBox":
                case "ListItem":
                case "MenuItem":
                case "TabItem":
                case "TreeItem":
                case "Link":
                case "Slider":
                case "Spinner":
                case "SplitButton":
                case "DataItem":
                    return true;
                default:
                    return false;
            }
        }

        private static string Truncate(string s, int maxLen)
        {
            if (string.IsNullOrEmpty(s))
            {
                return "";
            }
            s = s.Trim();
            if (s.Length <= maxLen)
            {
                return s;
            }
            return s.Substring(0, maxLen) + "...";
        }

        private static string NormalizeRoleRoot(string roleRoot, bool webOnly)
        {
            string trimmed = (roleRoot ?? "").Trim();
            if (trimmed.Length > 0)
            {
                string lower = trimmed.ToLowerInvariant();
                if (lower == "web" || lower == "webarea" || lower == "axwebarea" || lower == "document")
                {
                    return "Document";
                }
                if (lower == "dialog" || lower == "modal" || lower == "alertdialog" || lower == "portal")
                {
                    return "dialog";
                }
                return trimmed;
            }
            return webOnly ? "Document" : "";
        }

        private static string RoleSearchAliases(string role, string localizedType, bool editable)
        {
            List<string> parts = new List<string>();
            string rl = (role ?? "").ToLowerInvariant();
            string lt = (localizedType ?? "").ToLowerInvariant();
            if (rl == "edittext" || (rl == "document" && editable))
            {
                parts.Add("textarea textfield input textbox edit");
            }
            else if (rl == "combobox")
            {
                parts.Add("select dropdown combobox input");
            }
            else if (rl == "checkbox")
            {
                parts.Add("checkbox input toggle");
            }
            else if (rl == "radiobutton")
            {
                parts.Add("radio input");
            }
            else if (rl == "button" || rl == "splitbutton")
            {
                parts.Add("button btn");
            }
            else if (rl == "hyperlink")
            {
                parts.Add("link anchor");
            }
            else if (rl == "slider")
            {
                parts.Add("slider range input");
            }
            if (lt.IndexOf("dialog") >= 0 || lt.IndexOf("modal") >= 0)
            {
                parts.Add("dialog modal alertdialog portal");
            }
            if (editable)
            {
                parts.Add("editable input");
            }
            return string.Join(" ", parts.ToArray());
        }

        private static bool MatchesRoleFilter(List<string> roles, string role, string localizedType, bool editable)
        {
            if (roles == null || roles.Count == 0) return true;
            string rl = (role ?? "").ToLowerInvariant();
            string lt = (localizedType ?? "").ToLowerInvariant();
            for (int i = 0; i < roles.Count; i++)
            {
                string want = (roles[i] ?? "").Trim().ToLowerInvariant();
                if (want.Length == 0) continue;
                if (rl == want || lt == want) return true;
                switch (want)
                {
                    case "textarea":
                        if (rl == "edittext" || (rl == "document" && editable)) return true;
                        break;
                    case "textfield":
                    case "textbox":
                        if (rl == "edittext" || rl == "combobox") return true;
                        break;
                    case "input":
                    case "field":
                    case "form":
                        if (editable || rl == "edittext" || rl == "combobox" || rl == "checkbox" || rl == "radiobutton" || rl == "slider") return true;
                        break;
                    case "button":
                    case "btn":
                        if (rl == "button" || rl == "splitbutton") return true;
                        break;
                    case "select":
                    case "dropdown":
                    case "combobox":
                        if (rl == "combobox") return true;
                        break;
                    case "checkbox":
                    case "switch":
                        if (rl == "checkbox") return true;
                        break;
                    case "radio":
                        if (rl == "radiobutton") return true;
                        break;
                    case "link":
                        if (rl == "hyperlink") return true;
                        break;
                    case "dialog":
                    case "modal":
                    case "alertdialog":
                    case "portal":
                    case "sheet":
                        if (rl == "window" || lt.IndexOf("dialog") >= 0 || lt.IndexOf("modal") >= 0) return true;
                        break;
                    case "text":
                        if (rl == "text") return true;
                        break;
                    case "image":
                    case "img":
                        if (rl == "image") return true;
                        break;
                    case "tab":
                        if (rl == "tabitem") return true;
                        break;
                    case "menuitem":
                        if (rl == "menuitem") return true;
                        break;
                    case "slider":
                        if (rl == "slider") return true;
                        break;
                    default:
                        if (rl.IndexOf(want) >= 0 || lt.IndexOf(want) >= 0) return true;
                        break;
                }
            }
            return false;
        }

        private static bool IsDialogElement(AutomationElement el, AutomationElement.AutomationElementInformation cur)
        {
            string lt = (cur.LocalizedControlType ?? "").Trim().ToLowerInvariant();
            if (lt.IndexOf("dialog") >= 0 || lt.IndexOf("modal") >= 0)
            {
                return true;
            }
            if (cur.ControlType == ControlType.Window)
            {
                return true;
            }
            try
            {
                object wpObj;
                if (el.TryGetCurrentPattern(WindowPattern.Pattern, out wpObj) && ((WindowPattern)wpObj).Current.IsModal)
                {
                    return true;
                }
            }
            catch { }
            return false;
        }

        private static AutomationElement FindDialogDescendant(AutomationElement root, int maxDepth, int maxVisited)
        {
            if (root == null) return null;
            TreeWalker walker = TreeWalker.ControlViewWalker;
            Stack<KeyValuePair<AutomationElement, int>> stack = new Stack<KeyValuePair<AutomationElement, int>>();
            stack.Push(new KeyValuePair<AutomationElement, int>(root, 0));
            int visited = 0;
            AutomationElement fallbackEl = null;

            while (stack.Count > 0 && visited < maxVisited)
            {
                KeyValuePair<AutomationElement, int> pair = stack.Pop();
                AutomationElement el = pair.Key;
                int depth = pair.Value;
                visited++;
                if (el == null) continue;

                System.Windows.Rect rect = System.Windows.Rect.Empty;
                bool isDlg = false;
                try
                {
                    AutomationElement.AutomationElementInformation cur = el.Current;
                    rect = cur.BoundingRectangle;
                    if (depth > 0 && !cur.IsOffscreen)
                    {
                        isDlg = IsDialogElement(el, cur);
                    }
                }
                catch
                {
                    continue;
                }

                if (isDlg)
                {
                    if (!rect.IsEmpty && !double.IsNaN(rect.X) && !double.IsInfinity(rect.X) && rect.Width > 40 && rect.Height > 40)
                    {
                        return el;
                    }
                    if (fallbackEl == null) fallbackEl = el;
                    continue;
                }

                if (depth < maxDepth)
                {
                    try
                    {
                        // Pushing in document order visits the LAST child first (React portals at end of <body>).
                        AutomationElement ch = walker.GetFirstChild(el);
                        int childLimit = 0;
                        while (ch != null && childLimit < 200)
                        {
                            stack.Push(new KeyValuePair<AutomationElement, int>(ch, depth + 1));
                            childLimit++;
                            ch = walker.GetNextSibling(ch);
                        }
                    }
                    catch { }
                }
            }
            return fallbackEl;
        }

        private static AutomationElement FindDescendantByRole(AutomationElement root, string targetRole, int maxDepth, int maxVisited)
        {
            if (root == null || string.IsNullOrEmpty(targetRole))
            {
                return null;
            }
            string want = targetRole.Trim().ToLowerInvariant();
            TreeWalker walker = TreeWalker.ControlViewWalker;
            Queue<KeyValuePair<AutomationElement, int>> queue = new Queue<KeyValuePair<AutomationElement, int>>();
            queue.Enqueue(new KeyValuePair<AutomationElement, int>(root, 0));
            int visited = 0;
            AutomationElement bestEl = null;
            double bestArea = 0;
            AutomationElement fallbackEl = null;

            while (queue.Count > 0 && visited < maxVisited)
            {
                KeyValuePair<AutomationElement, int> pair = queue.Dequeue();
                AutomationElement el = pair.Key;
                int depth = pair.Value;
                visited++;
                if (el == null) continue;

                string role = "";
                System.Windows.Rect rect = System.Windows.Rect.Empty;
                try
                {
                    AutomationElement.AutomationElementInformation cur = el.Current;
                    role = ControlTypeToRole(cur.ControlType);
                    rect = cur.BoundingRectangle;
                }
                catch
                {
                    continue;
                }

                if (depth > 0 && role.Length > 0 && role.ToLowerInvariant() == want)
                {
                    if (!rect.IsEmpty && !double.IsNaN(rect.X) && !double.IsInfinity(rect.X) && rect.Width > 50 && rect.Height > 50)
                    {
                        double area = rect.Width * rect.Height;
                        if (area > bestArea)
                        {
                            bestArea = area;
                            bestEl = el;
                        }
                    }
                    else if (fallbackEl == null)
                    {
                        fallbackEl = el;
                    }
                    continue;
                }

                if (depth < maxDepth)
                {
                    try
                    {
                        AutomationElement ch = walker.GetFirstChild(el);
                        int childLimit = 0;
                        while (ch != null && childLimit < 200)
                        {
                            queue.Enqueue(new KeyValuePair<AutomationElement, int>(ch, depth + 1));
                            childLimit++;
                            ch = walker.GetNextSibling(ch);
                        }
                    }
                    catch { }
                }
            }
            return bestEl != null ? bestEl : fallbackEl;
        }

        private static Dictionary<string, object> InspectElementTree(
            AutomationElement root,
            string scope,
            WindowEntry win,
            string query,
            bool interactiveOnly,
            int maxDepth,
            int maxNodes,
            bool recordSnapshot,
            out List<RefEntry> outRefs)
        {
            return InspectElementTree(root, scope, win, query, null, interactiveOnly, maxDepth, maxNodes, 160, 3500, recordSnapshot, out outRefs);
        }

        private static Dictionary<string, object> InspectElementTree(
            AutomationElement root,
            string scope,
            WindowEntry win,
            string query,
            List<string> roleFilters,
            bool interactiveOnly,
            int maxDepth,
            int maxNodes,
            int maxTextLength,
            int maxVisited,
            bool recordSnapshot,
            out List<RefEntry> outRefs)
        {
            outRefs = new List<RefEntry>();
            List<object> nodeMaps = new List<object>();
            bool truncated = false;
            string qLower = (query ?? "").Trim().ToLowerInvariant();
            TreeWalker walker = TreeWalker.ControlViewWalker;
            int visitedCount = 0;
            if (maxTextLength < 40) maxTextLength = 40;
            if (maxVisited < 100) maxVisited = 3500;

            Stack<KeyValuePair<AutomationElement, int>> stack = new Stack<KeyValuePair<AutomationElement, int>>();
            stack.Push(new KeyValuePair<AutomationElement, int>(root, 0));

            while (stack.Count > 0 && visitedCount < maxVisited)
            {
                KeyValuePair<AutomationElement, int> pair = stack.Pop();
                AutomationElement el = pair.Key;
                int depth = pair.Value;
                visitedCount++;

                if (el == null)
                {
                    continue;
                }

                string role = "Control";
                string localizedType = "";
                string title = "";
                string desc = "";
                string autoId = "";
                string val = "";
                bool disabled = false;
                bool focused = false;
                bool secure = false;
                bool editable = false;
                bool offscreen = false;
                double[] box = null;

                try
                {
                    AutomationElement.AutomationElementInformation cur = el.Current;
                    role = ControlTypeToRole(cur.ControlType);
                    localizedType = Truncate(cur.LocalizedControlType, 80);
                    title = Truncate(cur.Name, maxTextLength);
                    autoId = Truncate(cur.AutomationId, 120);
                    desc = Truncate(cur.HelpText, maxTextLength);
                    if (desc.Length == 0 && autoId.Length > 0)
                    {
                        desc = autoId;
                    }
                    disabled = !cur.IsEnabled;
                    focused = cur.HasKeyboardFocus;
                    secure = cur.IsPassword;
                    offscreen = cur.IsOffscreen;

                    System.Windows.Rect r = cur.BoundingRectangle;
                    if (!r.IsEmpty && !double.IsNaN(r.X) && !double.IsInfinity(r.X) && r.Width > 0 && r.Height > 0)
                    {
                        box = new double[] { Math.Round(r.X, 1), Math.Round(r.Y, 1), Math.Round(r.Width, 1), Math.Round(r.Height, 1) };
                    }

                    object vpObj;
                    if (el.TryGetCurrentPattern(ValuePattern.Pattern, out vpObj))
                    {
                        ValuePattern vp = (ValuePattern)vpObj;
                        editable = !vp.Current.IsReadOnly;
                        if (secure)
                        {
                            val = "<redacted>";
                        }
                        else
                        {
                            val = Truncate(vp.Current.Value, maxTextLength);
                        }
                    }
                    else if (role == "EditText" || role == "Document")
                    {
                        editable = true;
                        if (secure)
                        {
                            val = "<redacted>";
                        }
                    }
                    if (secure)
                    {
                        title = title.Length > 0 ? title : "Password";
                        val = "<redacted>";
                    }
                }
                catch
                {
                    continue;
                }

                bool isInter = IsInteractiveRole(role) || editable;
                bool hasInfo = title.Length > 0 || desc.Length > 0 || val.Length > 0;
                bool hasRoleFilter = roleFilters != null && roleFilters.Count > 0;
                bool explicitRoleMatch = hasRoleFilter && MatchesRoleFilter(roleFilters, role, localizedType, editable);
                bool keep = depth > 0 && box != null && !offscreen && (explicitRoleMatch || (interactiveOnly ? isInter : (isInter || hasInfo)));
                if (hasRoleFilter && !explicitRoleMatch)
                {
                    keep = false;
                }
                if (keep && qLower.Length > 0)
                {
                    string aliases = RoleSearchAliases(role, localizedType, editable);
                    string hay = (role + " " + localizedType + " " + title + " " + desc + " " + val + " " + autoId + " " + aliases).ToLowerInvariant();
                    if (hay.IndexOf(qLower) < 0)
                    {
                        keep = false;
                    }
                }

                if (keep)
                {
                    if (nodeMaps.Count >= maxNodes)
                    {
                        truncated = true;
                    }
                    else
                    {
                        int nextSnap = recordSnapshot ? (_snapshotSeq + 1) : _snapshotSeq;
                        string bareRef = "e" + (nodeMaps.Count + 1);
                        string qualRef = recordSnapshot ? ("s" + nextSnap + ":" + bareRef) : bareRef;
                        Dictionary<string, object> nm = new Dictionary<string, object>();
                        nm["ref"] = qualRef;
                        nm["role"] = role;
                        if (title.Length > 0) nm["title"] = title;
                        if (desc.Length > 0) nm["description"] = desc;
                        if (val.Length > 0) nm["value"] = val;
                        if (disabled) nm["disabled"] = true;
                        if (focused) nm["focused"] = true;
                        if (editable) nm["editable"] = true;
                        if (secure) nm["secure"] = true;
                        if (win != null)
                        {
                            nm["app"] = win.App;
                            nm["bundle_name"] = win.BundleName;
                            nm["bundle_id"] = win.BundleId;
                        }
                        nm["box"] = box;
                        nm["depth"] = depth;
                        nodeMaps.Add(nm);

                        RefEntry re = new RefEntry();
                        re.SnapshotId = nextSnap;
                        re.Scope = scope;
                        re.Ref = bareRef;
                        re.QualifiedRef = qualRef;
                        re.Role = role;
                        re.Label = title.Length > 0 ? title : (desc.Length > 0 ? desc : "");
                        re.Element = el;
                        re.Hwnd = win != null ? win.Hwnd : IntPtr.Zero;
                        re.Pid = win != null ? win.Pid : 0;
                        re.App = win != null ? win.App : "";
                        re.BundleName = win != null ? win.BundleName : "";
                        re.BundleId = win != null ? win.BundleId : "";
                        re.Box = box;
                        re.Secure = secure;
                        re.Editable = editable;
                        outRefs.Add(re);
                    }
                }

                if (depth < maxDepth)
                {
                    try
                    {
                        List<AutomationElement> children = new List<AutomationElement>();
                        AutomationElement ch = walker.GetFirstChild(el);
                        int childLimit = 0;
                        while (ch != null && childLimit < 200)
                        {
                            children.Add(ch);
                            childLimit++;
                            ch = walker.GetNextSibling(ch);
                        }
                        for (int i = children.Count - 1; i >= 0; i--)
                        {
                            stack.Push(new KeyValuePair<AutomationElement, int>(children[i], depth + 1));
                        }
                    }
                    catch
                    {
                    }
                }
            }

            int snapId = 0;
            if (recordSnapshot)
            {
                _snapshotSeq++;
                snapId = _snapshotSeq;
                Dictionary<string, RefEntry> map = new Dictionary<string, RefEntry>();
                for (int i = 0; i < outRefs.Count; i++)
                {
                    RefEntry re = outRefs[i];
                    map[re.Ref] = re;
                    map[re.QualifiedRef] = re;
                }
                _snapshots[snapId] = map;
                List<int> stale = new List<int>();
                foreach (int k in _snapshots.Keys)
                {
                    if (k < snapId - 4)
                    {
                        stale.Add(k);
                    }
                }
                for (int i = 0; i < stale.Count; i++)
                {
                    _snapshots.Remove(stale[i]);
                }
                _latestRefs = map;
                if (scope == "window" && win != null && win.WindowId != 0)
                {
                    _latestSnapshotByWindow[win.WindowId] = snapId;
                }
                else if (scope == "dock" || scope == "menubar")
                {
                    _latestSnapshotByScope[scope] = snapId;
                }
            }

            Dictionary<string, object> res = new Dictionary<string, object>();
            res["snapshot"] = snapId;
            res["scope"] = scope;
            if (win != null)
            {
                res["window_id"] = win.WindowId;
                res["pid"] = win.Pid;
                res["app"] = win.App;
                res["bundle_id"] = win.BundleId;
                res["title"] = win.Title;
            }
            res["node_count"] = nodeMaps.Count;
            res["truncated"] = truncated;
            res["nodes"] = nodeMaps;
            return res;
        }

        private static Dictionary<string, object> HandleInspect(Dictionary<string, object> p)
        {
            string scope = GetString(p, "scope", "window").Trim().ToLowerInvariant();
            if (scope.Length == 0) scope = "window";
            string query = GetString(p, "query", "");
            List<string> roleFilters = GetStringList(p, "roles");
            bool interactiveOnly = GetBool(p, "interactive_only", false);
            int maxDepth = ClampInt(GetInt(p, "max_depth", 14), 1, 30);
            bool webOnly = GetBool(p, "web_only", false);
            string rootRef = GetString(p, "root_ref", "").Trim();
            string targetRoleRoot = rootRef.Length == 0 ? NormalizeRoleRoot(GetString(p, "role_root", ""), webOnly) : "";
            int defaultMaxNodes = (targetRoleRoot == "Document" || targetRoleRoot == "dialog" || webOnly) ? 500 : 200;
            int maxNodes = ClampInt(GetInt(p, "max_nodes", defaultMaxNodes), 1, 1000);
            int maxTextLength = ClampInt(GetInt(p, "max_text_length", 160), 40, 4000);
            List<string> allowed = ParseAllowedAppsPolicy(p, true);

            AutomationElement root = null;
            WindowEntry win = null;

            if (scope == "dock" || scope == "menubar")
            {
                IntPtr tray = NativeMethods.FindWindow("Shell_TrayWnd", null);
                if (tray == IntPtr.Zero)
                {
                    throw new Exception("Windows taskbar (Shell_TrayWnd) not found");
                }
                IntPtr targetHwnd = tray;
                if (scope == "menubar")
                {
                    IntPtr notify = NativeMethods.FindWindowEx(tray, IntPtr.Zero, "TrayNotifyWnd", null);
                    if (notify != IntPtr.Zero)
                    {
                        targetHwnd = notify;
                    }
                }
                root = AutomationElement.FromHandle(targetHwnd);
                if (root == null)
                {
                    throw new Exception("failed to attach UI Automation to Windows " + scope);
                }
                win = new WindowEntry();
                win.Hwnd = targetHwnd;
                win.WindowId = targetHwnd.ToInt64();
                win.App = "explorer";
                win.BundleName = "explorer.exe";
                win.BundleId = "explorer.exe";
                win.Title = scope == "dock" ? "Taskbar" : "System Tray";
            }
            else if (rootRef.Length > 0)
            {
                long expectedWid = GetLong(p, "window_id", 0);
                string refWarn;
                RefEntry refEntry = LookupRef(rootRef, expectedWid, out refWarn, true);
                if (refEntry == null || refEntry.Element == null)
                {
                    throw new Exception("unknown or expired root_ref '" + rootRef + "'; call ui_inspect again");
                }
                if (!IsAppPermitted(refEntry.App, refEntry.BundleName, refEntry.BundleId, allowed))
                {
                    throw new Exception("ui ref '" + rootRef + "' belongs to a blocked or non-permitted application");
                }
                if (refEntry.Hwnd != IntPtr.Zero)
                {
                    Dictionary<string, object> wp = new Dictionary<string, object>();
                    wp["window_id"] = refEntry.Hwnd.ToInt64();
                    win = ResolveTargetWindow(wp, allowed, false);
                }
                if (win == null)
                {
                    win = ResolveTargetWindow(p, allowed, false);
                }
                int subVisited = maxNodes > 500 ? 15000 : 8000;
                List<RefEntry> subRefs;
                Dictionary<string, object> subRes = InspectElementTree(refEntry.Element, scope, win, query, roleFilters, interactiveOnly, maxDepth, maxNodes, maxTextLength, subVisited, true, out subRefs);
                subRes["root_ref"] = rootRef;
                double[] rbArr = refEntry.LiveBox ?? refEntry.Box;
                if (rbArr != null && rbArr.Length >= 4)
                {
                    Dictionary<string, object> rb = new Dictionary<string, object>();
                    rb["x"] = rbArr[0];
                    rb["y"] = rbArr[1];
                    rb["width"] = rbArr[2];
                    rb["height"] = rbArr[3];
                    subRes["root_bounds"] = rb;
                }
                return subRes;
            }
            else
            {
                win = ResolveTargetWindow(p, allowed, true);
                if (win == null)
                {
                    throw new Exception("no target window found");
                }
                root = AutomationElement.FromHandle(win.Hwnd);
                if (root == null)
                {
                    throw new Exception("failed to attach UI Automation to window_id " + win.WindowId);
                }
            }

            if (scope == "window" && targetRoleRoot.Length > 0)
            {
                AutomationElement matched = null;
                AutomationElement docEl = null;
                if (targetRoleRoot == "dialog")
                {
                    docEl = FindDescendantByRole(root, "Document", 24, 6000);
                    if (docEl != null)
                    {
                        matched = FindDialogDescendant(docEl, 28, 12000);
                    }
                    if (matched == null && !webOnly)
                    {
                        matched = FindDialogDescendant(root, 24, 10000);
                    }
                }
                else
                {
                    matched = FindDescendantByRole(root, targetRoleRoot, 24, 6000);
                    if (targetRoleRoot == "Document") docEl = matched;
                }
                if (matched == null)
                {
                    Dictionary<string, object> emptyRes = new Dictionary<string, object>();
                    emptyRes["snapshot"] = _snapshotSeq;
                    emptyRes["scope"] = scope;
                    if (win != null)
                    {
                        emptyRes["window_id"] = win.WindowId;
                        emptyRes["pid"] = win.Pid;
                        emptyRes["app"] = win.App;
                        emptyRes["bundle_id"] = win.BundleId;
                        emptyRes["title"] = win.Title;
                    }
                    emptyRes["node_count"] = 0;
                    emptyRes["truncated"] = false;
                    emptyRes["nodes"] = new List<object>();
                    emptyRes["role_root"] = targetRoleRoot;
                    emptyRes["role_root_found"] = false;
                    emptyRes["hint"] = targetRoleRoot == "dialog"
                        ? "no open dialog/modal/portal found in window; try web_only=true with roles=['textarea','textfield','button'] or higher max_nodes"
                        : "role_root '" + targetRoleRoot + "' not found in window; omit web_only/role_root to inspect the full window";
                    return emptyRes;
                }

                int webVisited = maxNodes > 500 ? 20000 : 16000;
                List<RefEntry> webRefs;
                Dictionary<string, object> webRes = InspectElementTree(matched, scope, win, query, roleFilters, interactiveOnly, maxDepth, maxNodes, maxTextLength, webVisited, true, out webRefs);
                webRes["role_root"] = targetRoleRoot;
                webRes["role_root_found"] = true;
                try
                {
                    System.Windows.Rect r = matched.Current.BoundingRectangle;
                    if (!r.IsEmpty && !double.IsNaN(r.X) && !double.IsInfinity(r.X) && r.Width > 0 && r.Height > 0)
                    {
                        Dictionary<string, object> rb = new Dictionary<string, object>();
                        rb["x"] = Math.Round(r.X, 1);
                        rb["y"] = Math.Round(r.Y, 1);
                        rb["width"] = Math.Round(r.Width, 1);
                        rb["height"] = Math.Round(r.Height, 1);
                        webRes["root_bounds"] = rb;
                    }
                    if (docEl != null)
                    {
                        string docTitle = Truncate(docEl.Current.Name, maxTextLength);
                        if (docTitle.Length > 0) webRes["web_title"] = docTitle;
                        object vpObj;
                        if (docEl.TryGetCurrentPattern(ValuePattern.Pattern, out vpObj))
                        {
                            string v = (((ValuePattern)vpObj).Current.Value ?? "").Trim();
                            string vl = v.ToLowerInvariant();
                            if (vl.StartsWith("http://") || vl.StartsWith("https://") || vl.StartsWith("file://") || vl.StartsWith("about:"))
                            {
                                webRes["web_url"] = v;
                            }
                        }
                    }
                }
                catch { }
                if (GetBool(webRes, "truncated", false) && (targetRoleRoot == "Document" || webOnly))
                {
                    webRes["hint"] = "tree truncated at max_nodes=" + maxNodes + "; for open modals/portals pass role_root='dialog', for unlabeled form fields pass roles=['textarea','textfield','button'], pass root_ref='<ref>' for a subtree, or raise max_nodes up to 1000";
                }
                return webRes;
            }

            int maxVisited = maxNodes > 500 ? 10000 : 3500;
            List<RefEntry> refs;
            return InspectElementTree(root, scope, win, query, roleFilters, interactiveOnly, maxDepth, maxNodes, maxTextLength, maxVisited, true, out refs);
        }

        private static bool IsBitmapMostlyBlank(Bitmap bmp)
        {
            int w = bmp.Width;
            int h = bmp.Height;
            if (w <= 0 || h <= 0) return true;
            int stepX = Math.Max(1, w / 24);
            int stepY = Math.Max(1, h / 24);
            Color first = bmp.GetPixel(0, 0);
            for (int y = 0; y < h; y += stepY)
            {
                for (int x = 0; x < w; x += stepX)
                {
                    Color c = bmp.GetPixel(x, y);
                    if (c.R != first.R || c.G != first.G || c.B != first.B)
                    {
                        return false;
                    }
                }
            }
            return first.R == 0 && first.G == 0 && first.B == 0;
        }

        private static Bitmap CaptureWindowBitmap(WindowEntry win, bool backgroundOnly, out string engine)
        {
            int w = Math.Max(1, (int)Math.Round(win.Width));
            int h = Math.Max(1, (int)Math.Round(win.Height));
            Bitmap bmp = new Bitmap(w, h, PixelFormat.Format32bppArgb);
            bool ok = false;
            using (Graphics g = Graphics.FromImage(bmp))
            {
                IntPtr hdc = g.GetHdc();
                try
                {
                    ok = NativeMethods.PrintWindow(win.Hwnd, hdc, NativeMethods.PW_RENDERFULLCONTENT);
                }
                finally
                {
                    g.ReleaseHdc(hdc);
                }
            }
            if (ok && !IsBitmapMostlyBlank(bmp))
            {
                engine = "print_window";
                return bmp;
            }
            // Fallback to screen region copy if PrintWindow returned blank and the window is visible on screen.
            if (win.IsOnScreen && !backgroundOnly)
            {
                using (Graphics g = Graphics.FromImage(bmp))
                {
                    g.CopyFromScreen((int)Math.Round(win.X), (int)Math.Round(win.Y), 0, 0, new Size(w, h), CopyPixelOperation.SourceCopy);
                }
                engine = "gdi_screen";
                return bmp;
            }
            engine = "print_window";
            return bmp;
        }

        private static ImageCodecInfo GetJpegCodec()
        {
            ImageCodecInfo[] codecs = ImageCodecInfo.GetImageEncoders();
            for (int i = 0; i < codecs.Length; i++)
            {
                if (codecs[i].FormatID == ImageFormat.Jpeg.Guid)
                {
                    return codecs[i];
                }
            }
            return null;
        }

        private static int MaskBlockedWindowsOnBitmap(Bitmap bmp, Rectangle screenBounds)
        {
            List<Rectangle> blockedRects = new List<Rectangle>();
            NativeMethods.EnumWindows(delegate(IntPtr hWnd, IntPtr lParam)
            {
                if (!NativeMethods.IsWindowVisible(hWnd) || NativeMethods.IsIconic(hWnd)) return true;
                int cloaked = 0;
                try
                {
                    if (NativeMethods.DwmGetWindowAttribute(hWnd, NativeMethods.DWMWA_CLOAKED, out cloaked, Marshal.SizeOf(typeof(int))) == 0 && cloaked != 0)
                    {
                        return true;
                    }
                }
                catch { }

                uint pid = 0;
                NativeMethods.GetWindowThreadProcessId(hWnd, out pid);
                if (pid == 0) return true;
                string procName = "";
                try
                {
                    using (Process proc = Process.GetProcessById((int)pid))
                    {
                        procName = proc.ProcessName;
                    }
                }
                catch { return true; }
                if (string.IsNullOrEmpty(procName)) return true;
                string bundleId = (procName + ".exe").ToLowerInvariant();
                if (!IsBlockedApp(procName, bundleId)) return true;

                NativeMethods.RECT r;
                bool hasRect = false;
                try
                {
                    if (NativeMethods.DwmGetWindowAttribute(hWnd, NativeMethods.DWMWA_EXTENDED_FRAME_BOUNDS, out r, Marshal.SizeOf(typeof(NativeMethods.RECT))) == 0)
                    {
                        hasRect = true;
                    }
                }
                catch { r = new NativeMethods.RECT(); }
                if (!hasRect && !NativeMethods.GetWindowRect(hWnd, out r)) return true;

                Rectangle wr = Rectangle.FromLTRB(r.Left, r.Top, r.Right, r.Bottom);
                Rectangle inter = Rectangle.Intersect(wr, screenBounds);
                if (inter.Width >= 2 && inter.Height >= 2)
                {
                    blockedRects.Add(new Rectangle(inter.X - screenBounds.X, inter.Y - screenBounds.Y, inter.Width, inter.Height));
                }
                return true;
            }, IntPtr.Zero);

            if (blockedRects.Count > 0)
            {
                using (Graphics g = Graphics.FromImage(bmp))
                {
                    for (int i = 0; i < blockedRects.Count; i++)
                    {
                        g.FillRectangle(Brushes.Black, blockedRects[i]);
                    }
                }
            }
            return blockedRects.Count;
        }

        private static Dictionary<string, object> HandleScreenshot(Dictionary<string, object> p)
        {
            bool fullScreen = GetBool(p, "full_screen", false);
            bool webOnly = GetBool(p, "web_only", false);
            if (fullScreen && webOnly)
            {
                throw new Exception("web_only screenshot cannot be combined with full_screen=true");
            }
            bool annotate = GetBool(p, "annotate", false);
            bool interactiveOnly = GetBool(p, "interactive_only", true);
            string query = GetString(p, "query", "");
            int maxDim = ClampInt(GetInt(p, "max_dim", 1280), 320, 2048);
            string format = GetString(p, "format", "png").Trim().ToLowerInvariant();
            if (format != "jpeg") format = "png";
            bool backgroundOnly = GetBool(p, "background_only", false);
            List<string> allowed = ParseAllowedAppsPolicy(p, true);

            WindowEntry win = null;
            Bitmap srcBmp = null;
            string captureEngine = "gdi_screen";
            double originX = 0;
            double originY = 0;
            double winW = 0;
            double winH = 0;
            int redactedBlockedCount = 0;

            if (fullScreen)
            {
                if (allowed != null && allowed.Count > 0)
                {
                    throw new Exception("full_screen capture is disabled when --allow-app restricts target apps");
                }
                Rectangle sb = System.Windows.Forms.Screen.PrimaryScreen.Bounds;
                originX = sb.X;
                originY = sb.Y;
                winW = sb.Width;
                winH = sb.Height;
                srcBmp = new Bitmap(sb.Width, sb.Height, PixelFormat.Format32bppArgb);
                using (Graphics g = Graphics.FromImage(srcBmp))
                {
                    g.CopyFromScreen(sb.X, sb.Y, 0, 0, sb.Size, CopyPixelOperation.SourceCopy);
                }
                redactedBlockedCount = MaskBlockedWindowsOnBitmap(srcBmp, sb);
            }
            else
            {
                win = ResolveTargetWindow(p, allowed, true);
                if (win == null)
                {
                    throw new Exception("no target window found for screenshot");
                }
                originX = win.X;
                originY = win.Y;
                winW = win.Width;
                winH = win.Height;
                srcBmp = CaptureWindowBitmap(win, backgroundOnly, out captureEngine);
            }

            try
            {
                int srcW = srcBmp.Width;
                int srcH = srcBmp.Height;
                int cropX = 0, cropY = 0, cropW = srcW, cropH = srcH;
                AutomationElement webDocEl = null;
                string shotWebUrl = "";
                string shotWebTitle = "";
                if (webOnly && win != null)
                {
                    AutomationElement winRoot = AutomationElement.FromHandle(win.Hwnd);
                    webDocEl = winRoot != null ? FindDescendantByRole(winRoot, "Document", 24, 6000) : null;
                    if (webDocEl == null)
                    {
                        throw new Exception("web_only screenshot failed: no visible Document found in window_id " + win.WindowId + "; omit web_only to capture the full window");
                    }
                    System.Windows.Rect wr = webDocEl.Current.BoundingRectangle;
                    if (wr.IsEmpty || double.IsNaN(wr.X) || double.IsInfinity(wr.X) || wr.Width <= 4 || wr.Height <= 4)
                    {
                        throw new Exception("web_only screenshot failed: webpage viewport has empty bounds in window_id " + win.WindowId);
                    }
                    cropX = ClampInt((int)Math.Round(wr.X - originX), 0, Math.Max(0, srcW - 1));
                    cropY = ClampInt((int)Math.Round(wr.Y - originY), 0, Math.Max(0, srcH - 1));
                    cropW = ClampInt((int)Math.Round(wr.Width), 1, srcW - cropX);
                    cropH = ClampInt((int)Math.Round(wr.Height), 1, srcH - cropY);
                    try
                    {
                        shotWebTitle = Truncate(webDocEl.Current.Name, 300);
                        object vpObj;
                        if (webDocEl.TryGetCurrentPattern(ValuePattern.Pattern, out vpObj))
                        {
                            string v = (((ValuePattern)vpObj).Current.Value ?? "").Trim();
                            string vl = v.ToLowerInvariant();
                            if (vl.StartsWith("http://") || vl.StartsWith("https://") || vl.StartsWith("file://") || vl.StartsWith("about:"))
                            {
                                shotWebUrl = v;
                            }
                        }
                    }
                    catch { }
                }
                Dictionary<string, object> region = GetMap(p, "region");
                if (region != null)
                {
                    double rx = GetDouble(region, "x", 0);
                    double ry = GetDouble(region, "y", 0);
                    double rw = GetDouble(region, "width", 0);
                    double rh = GetDouble(region, "height", 0);
                    if (rw > 0 && rh > 0)
                    {
                        int baseX = cropX;
                        int baseY = cropY;
                        int maxW = cropW;
                        int maxH = cropH;
                        int subX = ClampInt((int)Math.Round(rx), 0, Math.Max(0, maxW - 1));
                        int subY = ClampInt((int)Math.Round(ry), 0, Math.Max(0, maxH - 1));
                        cropX = baseX + subX;
                        cropY = baseY + subY;
                        cropW = ClampInt((int)Math.Round(rw), 1, maxW - subX);
                        cropH = ClampInt((int)Math.Round(rh), 1, maxH - subY);
                    }
                }

                int dstW = cropW;
                int dstH = cropH;
                int longest = Math.Max(cropW, cropH);
                if (longest > maxDim)
                {
                    double ratio = (double)maxDim / (double)longest;
                    dstW = Math.Max(1, (int)Math.Round(cropW * ratio));
                    dstH = Math.Max(1, (int)Math.Round(cropH * ratio));
                }

                double scaleX = Math.Round((double)cropW / (double)dstW, 4);
                double scaleY = Math.Round((double)cropH / (double)dstH, 4);

                int snapId = 0;
                bool didAnnotate = false;
                string annotateError = null;
                List<object> legend = new List<object>();
                List<RefEntry> annoRefs = null;
                if (annotate)
                {
                    if (fullScreen || win == null)
                    {
                        annotateError = "annotate is not supported with full_screen=true; specify window_id or app";
                    }
                    else
                    {
                        try
                        {
                            AutomationElement root = (webOnly && webDocEl != null) ? webDocEl : AutomationElement.FromHandle(win.Hwnd);
                            if (root == null)
                            {
                                annotateError = "failed to attach UI Automation to window_id " + win.WindowId;
                            }
                            else
                            {
                                Dictionary<string, object> insp = InspectElementTree(root, "window", win, query, interactiveOnly, 14, 120, true, out annoRefs);
                                snapId = GetInt(insp, "snapshot", 0);
                                didAnnotate = true;
                            }
                        }
                        catch (Exception ex)
                        {
                            annotateError = ex.Message;
                        }
                    }
                }

                using (Bitmap outBmp = new Bitmap(dstW, dstH, PixelFormat.Format32bppArgb))
                {
                    using (Graphics g = Graphics.FromImage(outBmp))
                    {
                        g.InterpolationMode = InterpolationMode.HighQualityBicubic;
                        g.DrawImage(srcBmp, new Rectangle(0, 0, dstW, dstH), new Rectangle(cropX, cropY, cropW, cropH), GraphicsUnit.Pixel);

                        if (didAnnotate && annoRefs != null && annoRefs.Count > 0)
                        {
                            Color[] palette = new Color[]
                            {
                                Color.FromArgb(255, 59, 48),
                                Color.FromArgb(0, 122, 255),
                                Color.FromArgb(52, 199, 89),
                                Color.FromArgb(255, 149, 0),
                                Color.FromArgb(175, 82, 222)
                            };
                            using (Font font = new Font(FontFamily.GenericSansSerif, 9f, FontStyle.Bold))
                            {
                                for (int i = 0; i < annoRefs.Count; i++)
                                {
                                    RefEntry re = annoRefs[i];
                                    if (re.Box == null || re.Box.Length < 4) continue;
                                    float bx = (float)((re.Box[0] - originX - cropX) / scaleX);
                                    float by = (float)((re.Box[1] - originY - cropY) / scaleY);
                                    float bw = (float)(re.Box[2] / scaleX);
                                    float bh = (float)(re.Box[3] / scaleY);
                                    if (bx + bw < 0 || by + bh < 0 || bx >= dstW || by >= dstH) continue;

                                    Color col = palette[i % palette.Length];
                                    using (Pen pen = new Pen(col, 2f))
                                    {
                                        g.DrawRectangle(pen, bx, by, Math.Max(2f, bw), Math.Max(2f, bh));
                                    }
                                    string lbl = !string.IsNullOrEmpty(re.QualifiedRef) ? re.QualifiedRef : re.Ref;
                                    SizeF sz = g.MeasureString(lbl, font);
                                    float lx = Math.Max(0f, Math.Min(dstW - sz.Width, bx));
                                    float ly = Math.Max(0f, by - sz.Height);
                                    using (SolidBrush br = new SolidBrush(col))
                                    {
                                        g.FillRectangle(br, lx, ly, sz.Width, sz.Height);
                                    }
                                    g.DrawString(lbl, font, Brushes.White, lx, ly);

                                    Dictionary<string, object> le = new Dictionary<string, object>();
                                    le["ref"] = lbl;
                                    le["role"] = !string.IsNullOrEmpty(re.Role) ? re.Role : (re.Editable ? "EditText" : "Control");
                                    le["label"] = !string.IsNullOrEmpty(re.Label) ? re.Label : lbl;
                                    le["box"] = re.Box;
                                    legend.Add(le);
                                }
                            }
                        }
                    }

                    byte[] imgBytes;
                    string mimeType;
                    using (MemoryStream ms = new MemoryStream())
                    {
                        if (format == "jpeg")
                        {
                            ImageCodecInfo jpg = GetJpegCodec();
                            if (jpg != null)
                            {
                                EncoderParameters ep = new EncoderParameters(1);
                                ep.Param[0] = new EncoderParameter(System.Drawing.Imaging.Encoder.Quality, 84L);
                                outBmp.Save(ms, jpg, ep);
                                mimeType = "image/jpeg";
                            }
                            else
                            {
                                outBmp.Save(ms, ImageFormat.Png);
                                mimeType = "image/png";
                            }
                        }
                        else
                        {
                            outBmp.Save(ms, ImageFormat.Png);
                            mimeType = "image/png";
                        }
                        imgBytes = ms.ToArray();
                    }

                    ShotMeta meta = new ShotMeta();
                    meta.FullScreen = fullScreen;
                    meta.WindowId = win != null ? win.WindowId : 0;
                    meta.WindowLeft = originX;
                    meta.WindowTop = originY;
                    meta.WindowWidth = winW;
                    meta.WindowHeight = winH;
                    meta.OriginX = originX;
                    meta.OriginY = originY;
                    meta.CropX = cropX;
                    meta.CropY = cropY;
                    meta.ScaleX = scaleX;
                    meta.ScaleY = scaleY;
                    meta.ImageWidth = dstW;
                    meta.ImageHeight = dstH;
                    _lastShot = meta;

                    Dictionary<string, object> boundsMap = new Dictionary<string, object>();
                    boundsMap["x"] = originX + cropX;
                    boundsMap["y"] = originY + cropY;
                    boundsMap["width"] = cropW;
                    boundsMap["height"] = cropH;

                    Dictionary<string, object> res = new Dictionary<string, object>();
                    res["full_screen"] = fullScreen;
                    if (webOnly)
                    {
                        res["web_only"] = true;
                        if (shotWebUrl.Length > 0) res["web_url"] = shotWebUrl;
                        if (shotWebTitle.Length > 0) res["web_title"] = shotWebTitle;
                    }
                    res["capture_engine"] = captureEngine;
                    if (redactedBlockedCount > 0)
                    {
                        res["redacted_blocked_windows"] = redactedBlockedCount;
                    }
                    if (win != null)
                    {
                        res["window_id"] = win.WindowId;
                        res["app"] = win.App;
                        res["bundle_id"] = win.BundleId;
                        res["title"] = win.Title;
                    }
                    res["bounds"] = boundsMap;
                    res["image_width"] = dstW;
                    res["image_height"] = dstH;
                    res["scale_x"] = scaleX;
                    res["scale_y"] = scaleY;
                    res["mime_type"] = mimeType;
                    res["bytes"] = imgBytes.Length;
                    res["image_base64"] = Convert.ToBase64String(imgBytes);
                    if (annotate)
                    {
                        res["annotated"] = didAnnotate;
                        if (!string.IsNullOrEmpty(annotateError))
                        {
                            res["annotate_error"] = annotateError;
                        }
                        if (didAnnotate)
                        {
                            res["snapshot"] = snapId;
                            res["annotated_count"] = legend.Count;
                            res["elements"] = legend;
                        }
                    }
                    return res;
                }
            }
            finally
            {
                if (srcBmp != null) srcBmp.Dispose();
            }
        }

        private static bool ParseQualifiedRefKey(string raw, out int snapId, out string bare)
        {
            snapId = 0;
            bare = "";
            if (string.IsNullOrEmpty(raw)) return false;
            string t = raw.Trim();
            if (!t.StartsWith("s", StringComparison.Ordinal)) return false;
            int colon = t.IndexOf(':');
            if (colon <= 1 || colon >= t.Length - 1) return false;
            int parsed;
            if (!int.TryParse(t.Substring(1, colon - 1), out parsed) || parsed <= 0) return false;
            string b = t.Substring(colon + 1).Trim();
            if (b.Length == 0) return false;
            snapId = parsed;
            bare = b;
            return true;
        }

        private static string EvaluateRefFreshness(
            string refKey,
            int entrySnapshotId,
            int latestTargetSnapshotId,
            long expectedWindowId,
            long entryWindowId,
            bool windowStillExists,
            string entryRole,
            string entryLabel,
            bool entryEditable,
            bool entryHadBox,
            bool elementAvailable,
            string liveRole,
            string liveLabel,
            bool liveOffscreen,
            bool liveHasVisibleBox)
        {
            if (latestTargetSnapshotId > 0 && entrySnapshotId < latestTargetSnapshotId)
            {
                return "stale ui ref '" + refKey + "': snapshot s" + entrySnapshotId + " has been superseded by snapshot s" + latestTargetSnapshotId + "; use a ref from s" + latestTargetSnapshotId + " or re-run ui_inspect";
            }
            if (expectedWindowId != 0 && entryWindowId != 0 && entryWindowId != expectedWindowId)
            {
                return "stale ui ref '" + refKey + "': handle belongs to window_id " + entryWindowId + ", not requested window_id " + expectedWindowId + "; re-run ui_inspect";
            }
            if (entryWindowId != 0 && !windowStillExists)
            {
                return "stale ui ref '" + refKey + "': target window_id " + entryWindowId + " no longer exists; call ui_list_windows and ui_inspect again";
            }
            if (!elementAvailable)
            {
                return "stale ui ref '" + refKey + "': UI Automation element is no longer available (DOM or window changed); call ui_inspect again";
            }
            if (string.IsNullOrEmpty(liveRole))
            {
                return "stale ui ref '" + refKey + "': UI Automation element is detached or has no live role; call ui_inspect again";
            }
            if (!string.IsNullOrEmpty(entryRole) && !string.Equals(entryRole, liveRole, StringComparison.OrdinalIgnoreCase))
            {
                return "stale ui ref '" + refKey + "': element role changed from '" + entryRole + "' to '" + liveRole + "' (DOM or UI changed); call ui_inspect again";
            }
            if (entryHadBox && (liveOffscreen || !liveHasVisibleBox))
            {
                return "stale ui ref '" + refKey + "': element is no longer visible (detached, offscreen, or zero-sized); call ui_inspect again";
            }
            if (!entryEditable &&
                !string.Equals(entryRole, "EditText", StringComparison.OrdinalIgnoreCase) &&
                !string.Equals(entryRole, "ComboBox", StringComparison.OrdinalIgnoreCase) &&
                !string.Equals(entryRole, "Document", StringComparison.OrdinalIgnoreCase) &&
                !string.Equals(entryRole, "Slider", StringComparison.OrdinalIgnoreCase) &&
                !string.Equals(entryRole, "Text", StringComparison.OrdinalIgnoreCase))
            {
                string oldLbl = (entryLabel ?? "").Trim();
                string newLbl = (liveLabel ?? "").Trim();
                if (oldLbl.Length > 0 && newLbl.Length > 0 && !string.Equals(oldLbl, newLbl, StringComparison.Ordinal))
                {
                    return "stale ui ref '" + refKey + "': element label changed from '" + oldLbl + "' to '" + newLbl + "' (DOM or UI changed); call ui_inspect again";
                }
            }
            return null;
        }

        private static void ValidateLiveRefEntry(RefEntry re, string refKey, long expectedWindowId)
        {
            long entryWid = re.Hwnd != IntPtr.Zero ? re.Hwnd.ToInt64() : 0;
            int latestSnap = 0;
            if (re.Scope == "window" && entryWid != 0)
            {
                _latestSnapshotByWindow.TryGetValue(entryWid, out latestSnap);
            }
            else if (!string.IsNullOrEmpty(re.Scope))
            {
                _latestSnapshotByScope.TryGetValue(re.Scope, out latestSnap);
            }
            bool winExists = (re.Hwnd == IntPtr.Zero) || NativeMethods.IsWindow(re.Hwnd);

            bool available = true;
            string liveRole = "";
            string liveLabel = "";
            bool liveOffscreen = false;
            bool liveHasBox = false;
            double[] liveBox = null;

            if (re.Element == null)
            {
                available = false;
            }
            else if (latestSnap == 0 || re.SnapshotId >= latestSnap)
            {
                if (winExists && (expectedWindowId == 0 || entryWid == 0 || entryWid == expectedWindowId))
                {
                    try
                    {
                        AutomationElement.AutomationElementInformation cur = re.Element.Current;
                        liveRole = ControlTypeToRole(cur.ControlType);
                        string nm = Truncate(cur.Name, 160);
                        string ht = Truncate(cur.HelpText, 160);
                        string aid = Truncate(cur.AutomationId, 120);
                        liveLabel = nm.Length > 0 ? nm : (ht.Length > 0 ? ht : aid);
                        liveOffscreen = cur.IsOffscreen;
                        System.Windows.Rect r = cur.BoundingRectangle;
                        if (!r.IsEmpty && !double.IsNaN(r.X) && !double.IsInfinity(r.X) && r.Width >= 1 && r.Height >= 1)
                        {
                            liveHasBox = true;
                            liveBox = new double[] { Math.Round(r.X, 1), Math.Round(r.Y, 1), Math.Round(r.Width, 1), Math.Round(r.Height, 1) };
                        }
                    }
                    catch (ElementNotAvailableException)
                    {
                        available = false;
                    }
                    catch
                    {
                        available = false;
                    }
                }
            }

            string err = EvaluateRefFreshness(
                refKey,
                re.SnapshotId,
                latestSnap,
                expectedWindowId,
                entryWid,
                winExists,
                re.Role,
                re.Label,
                re.Editable,
                re.Box != null && re.Box.Length >= 4,
                available,
                liveRole,
                liveLabel,
                liveOffscreen,
                liveHasBox);
            if (!string.IsNullOrEmpty(err))
            {
                throw new Exception(err);
            }
            if (liveBox != null)
            {
                re.LiveBox = liveBox;
            }
        }

        private static RefEntry LookupRef(string refKey, long expectedWindowId, out string refWarning, bool validateLive = true)
        {
            refWarning = null;
            if (string.IsNullOrEmpty(refKey)) return null;
            string k = refKey.Trim();
            bool isQualified = k.IndexOf(':') >= 0;
            RefEntry re = null;
            int qualSnap;
            string qualBare;
            if (ParseQualifiedRefKey(k, out qualSnap, out qualBare))
            {
                Dictionary<string, RefEntry> snap;
                if (_snapshots.TryGetValue(qualSnap, out snap))
                {
                    if (!snap.TryGetValue(k, out re))
                    {
                        snap.TryGetValue(qualBare, out re);
                    }
                }
                if (re == null)
                {
                    if (qualSnap > _snapshotSeq)
                    {
                        throw new Exception("invalid ui ref '" + k + "': snapshot s" + qualSnap + " does not exist (current snapshot is s" + _snapshotSeq + "); call ui_inspect again");
                    }
                    if (!_snapshots.ContainsKey(qualSnap))
                    {
                        throw new Exception("expired ui ref '" + k + "': snapshot s" + qualSnap + " is no longer active (current snapshot is s" + _snapshotSeq + "); call ui_inspect again");
                    }
                    throw new Exception("unknown ui ref '" + k + "' in snapshot s" + qualSnap + "; call ui_inspect again");
                }
            }
            else if (_latestRefs != null && _latestRefs.TryGetValue(k, out re))
            {
                // resolved from latest snapshot
            }
            else
            {
                List<int> ids = new List<int>(_snapshots.Keys);
                ids.Sort();
                for (int i = ids.Count - 1; i >= 0; i--)
                {
                    if (_snapshots[ids[i]].TryGetValue(k, out re))
                    {
                        break;
                    }
                }
            }
            if (re == null) return null;
            if (expectedWindowId != 0 && re.Hwnd != IntPtr.Zero && re.Hwnd.ToInt64() != expectedWindowId)
            {
                string prefix = isQualified ? "stale ui ref" : "bare ref";
                throw new Exception(prefix + " '" + k + "' belongs to window_id " + re.Hwnd.ToInt64() + ", not requested window_id " + expectedWindowId + "; pass a ref from window_id " + expectedWindowId + " or re-run ui_inspect");
            }
            if (validateLive)
            {
                ValidateLiveRefEntry(re, k, expectedWindowId);
            }
            if (!isQualified && _snapshotSeq > 1 && _snapshots.Count > 1)
            {
                refWarning = "bare ref '" + k + "' resolved against latest snapshot s" + re.SnapshotId + "; pass qualified '" + re.QualifiedRef + "' to avoid stale handle mismatches";
            }
            return re;
        }

        private static void ValidateLastShotFreshness(ShotMeta shot)
        {
            if (shot == null || shot.FullScreen || shot.WindowId == 0) return;
            IntPtr hwnd = new IntPtr(shot.WindowId);
            if (!NativeMethods.IsWindow(hwnd))
            {
                throw new Exception("last ui_screenshot for window_id " + shot.WindowId + " is stale (window closed); call ui_screenshot again");
            }
            NativeMethods.RECT r;
            bool hasRect = false;
            try
            {
                if (NativeMethods.DwmGetWindowAttribute(hwnd, NativeMethods.DWMWA_EXTENDED_FRAME_BOUNDS, out r, Marshal.SizeOf(typeof(NativeMethods.RECT))) == 0)
                {
                    hasRect = true;
                }
            }
            catch { r = new NativeMethods.RECT(); }
            if (!hasRect && !NativeMethods.GetWindowRect(hwnd, out r))
            {
                throw new Exception("last ui_screenshot for window_id " + shot.WindowId + " is stale; call ui_screenshot again");
            }
            double w = r.Right - r.Left;
            double h = r.Bottom - r.Top;
            if (Math.Abs(r.Left - shot.WindowLeft) > 2.0 ||
                Math.Abs(r.Top - shot.WindowTop) > 2.0 ||
                Math.Abs(w - shot.WindowWidth) > 2.0 ||
                Math.Abs(h - shot.WindowHeight) > 2.0)
            {
                throw new Exception("last ui_screenshot for window_id " + shot.WindowId + " is stale (window moved or resized since capture); call ui_screenshot again");
            }
        }

        private static bool TryInvokeBackgroundPattern(AutomationElement el, out string method)
        {
            method = "";
            if (el == null) return false;
            object pat;
            if (el.TryGetCurrentPattern(InvokePattern.Pattern, out pat))
            {
                ((InvokePattern)pat).Invoke();
                method = "uia_invoke";
                return true;
            }
            if (el.TryGetCurrentPattern(TogglePattern.Pattern, out pat))
            {
                ((TogglePattern)pat).Toggle();
                method = "uia_toggle";
                return true;
            }
            if (el.TryGetCurrentPattern(SelectionItemPattern.Pattern, out pat))
            {
                ((SelectionItemPattern)pat).Select();
                method = "uia_select";
                return true;
            }
            if (el.TryGetCurrentPattern(ExpandCollapsePattern.Pattern, out pat))
            {
                ExpandCollapsePattern ecp = (ExpandCollapsePattern)pat;
                if (ecp.Current.ExpandCollapseState == ExpandCollapseState.Expanded)
                {
                    ecp.Collapse();
                }
                else
                {
                    ecp.Expand();
                }
                method = "uia_expand_collapse";
                return true;
            }
            return false;
        }

        private static void ResolveScreenPoint(Dictionary<string, object> p, WindowEntry win, RefEntry re, string xKey, string yKey, out int sx, out int sy)
        {
            double[] refBox = re != null ? (re.LiveBox ?? re.Box) : null;
            if (re != null && !p.ContainsKey(xKey) && !p.ContainsKey(yKey) && refBox != null && refBox.Length >= 4)
            {
                sx = (int)Math.Round(refBox[0] + refBox[2] / 2.0);
                sy = (int)Math.Round(refBox[1] + refBox[3] / 2.0);
                return;
            }
            if (!p.ContainsKey(xKey) || !p.ContainsKey(yKey))
            {
                throw new Exception("coordinates (" + xKey + ", " + yKey + ") or ref required");
            }
            double x = GetDouble(p, xKey, 0);
            double y = GetDouble(p, yKey, 0);
            string space = GetString(p, "coord_space", "").Trim().ToLowerInvariant();
            if (space.Length == 0)
            {
                space = win != null ? "window" : "screen";
            }
            if (space == "image")
            {
                if (_lastShot == null)
                {
                    throw new Exception("coord_space='image' requires a prior ui_screenshot");
                }
                ValidateLastShotFreshness(_lastShot);
                sx = (int)Math.Round(_lastShot.OriginX + _lastShot.CropX + x * _lastShot.ScaleX);
                sy = (int)Math.Round(_lastShot.OriginY + _lastShot.CropY + y * _lastShot.ScaleY);
                return;
            }
            if (space == "percent" || space == "fraction")
            {
                if (win == null || win.Width <= 0 || win.Height <= 0)
                {
                    throw new Exception("coord_space='" + space + "' requires a target window with non-empty bounds");
                }
                double div = 1.0;
                if (space == "percent")
                {
                    double explicitDiv = GetDouble(p, "percent_divisor", 0);
                    if (explicitDiv > 0)
                    {
                        div = explicitDiv;
                    }
                    else
                    {
                        string[] keys = new string[] { "x", "y", "from_x", "from_y", "to_x", "to_y", "dx", "dy" };
                        double maxAbs = 0;
                        for (int ki = 0; ki < keys.Length; ki++)
                        {
                            if (p.ContainsKey(keys[ki]))
                            {
                                double av = Math.Abs(GetDouble(p, keys[ki], 0));
                                if (av > maxAbs) maxAbs = av;
                            }
                        }
                        div = maxAbs > 1.0 ? 100.0 : 1.0;
                    }
                }
                sx = (int)Math.Round(win.X + (x / div) * win.Width);
                sy = (int)Math.Round(win.Y + (y / div) * win.Height);
                return;
            }
            if (space == "window")
            {
                if (win == null)
                {
                    throw new Exception("coord_space='window' requires a target window");
                }
                sx = (int)Math.Round(win.X + x);
                sy = (int)Math.Round(win.Y + y);
                return;
            }
            sx = (int)Math.Round(x);
            sy = (int)Math.Round(y);
        }

        private static void SendMouseAbs(int sx, int sy, uint flags, uint mouseData)
        {
            int vx = NativeMethods.GetSystemMetrics(NativeMethods.SM_XVIRTUALSCREEN);
            int vy = NativeMethods.GetSystemMetrics(NativeMethods.SM_YVIRTUALSCREEN);
            int vw = Math.Max(1, NativeMethods.GetSystemMetrics(NativeMethods.SM_CXVIRTUALSCREEN));
            int vh = Math.Max(1, NativeMethods.GetSystemMetrics(NativeMethods.SM_CYVIRTUALSCREEN));

            int nx = (int)Math.Round(((double)(sx - vx) * 65535.0) / Math.Max(1, vw - 1));
            int ny = (int)Math.Round(((double)(sy - vy) * 65535.0) / Math.Max(1, vh - 1));

            NativeMethods.INPUT[] inp = new NativeMethods.INPUT[1];
            inp[0].type = NativeMethods.INPUT_MOUSE;
            inp[0].U.mi.dx = nx;
            inp[0].U.mi.dy = ny;
            inp[0].U.mi.mouseData = mouseData;
            inp[0].U.mi.dwFlags = flags | NativeMethods.MOUSEEVENTF_ABSOLUTE | NativeMethods.MOUSEEVENTF_VIRTUALDESK;
            NativeMethods.SendInput(1, inp, Marshal.SizeOf(typeof(NativeMethods.INPUT)));
        }

        private static void SendUnicodeString(string text)
        {
            if (string.IsNullOrEmpty(text)) return;
            for (int i = 0; i < text.Length; i++)
            {
                ushort ch = (ushort)text[i];
                NativeMethods.INPUT[] pair = new NativeMethods.INPUT[2];
                pair[0].type = NativeMethods.INPUT_KEYBOARD;
                pair[0].U.ki.wScan = ch;
                pair[0].U.ki.dwFlags = NativeMethods.KEYEVENTF_UNICODE;
                pair[1].type = NativeMethods.INPUT_KEYBOARD;
                pair[1].U.ki.wScan = ch;
                pair[1].U.ki.dwFlags = NativeMethods.KEYEVENTF_UNICODE | NativeMethods.KEYEVENTF_KEYUP;
                NativeMethods.SendInput(2, pair, Marshal.SizeOf(typeof(NativeMethods.INPUT)));
            }
        }

        private static void SendKeyChord(List<ushort> vks)
        {
            if (vks.Count == 0) return;
            List<NativeMethods.INPUT> seq = new List<NativeMethods.INPUT>();
            for (int i = 0; i < vks.Count; i++)
            {
                NativeMethods.INPUT down = new NativeMethods.INPUT();
                down.type = NativeMethods.INPUT_KEYBOARD;
                down.U.ki.wVk = vks[i];
                seq.Add(down);
            }
            for (int i = vks.Count - 1; i >= 0; i--)
            {
                NativeMethods.INPUT up = new NativeMethods.INPUT();
                up.type = NativeMethods.INPUT_KEYBOARD;
                up.U.ki.wVk = vks[i];
                up.U.ki.dwFlags = NativeMethods.KEYEVENTF_KEYUP;
                seq.Add(up);
            }
            NativeMethods.SendInput((uint)seq.Count, seq.ToArray(), Marshal.SizeOf(typeof(NativeMethods.INPUT)));
        }

        private static ushort MapKeyToVK(string raw)
        {
            string k = (raw ?? "").Trim().ToLowerInvariant();
            switch (k)
            {
                case "ctrl":
                case "control": return 0x11;
                case "alt":
                case "option": return 0x12;
                case "shift": return 0x10;
                case "win":
                case "cmd":
                case "command":
                case "meta":
                case "super": return 0x5B;
                case "enter":
                case "return": return 0x0D;
                case "esc":
                case "escape": return 0x1B;
                case "tab": return 0x09;
                case "space": return 0x20;
                case "backspace": return 0x08;
                case "delete":
                case "del": return 0x2E;
                case "up": return 0x26;
                case "down": return 0x28;
                case "left": return 0x25;
                case "right": return 0x27;
                case "home": return 0x24;
                case "end": return 0x23;
                case "pageup": return 0x21;
                case "pagedown": return 0x22;
                case "f1": return 0x70;
                case "f2": return 0x71;
                case "f3": return 0x72;
                case "f4": return 0x73;
                case "f5": return 0x74;
                case "f6": return 0x75;
                case "f7": return 0x76;
                case "f8": return 0x77;
                case "f9": return 0x78;
                case "f10": return 0x79;
                case "f11": return 0x7A;
                case "f12": return 0x7B;
            }
            if (k.Length == 1)
            {
                char c = char.ToUpperInvariant(k[0]);
                if ((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'))
                {
                    return (ushort)c;
                }
            }
            throw new Exception("unsupported key '" + raw + "'");
        }

        private static IntPtr MakeLParam(int lo, int hi)
        {
            int val = ((hi & 0xFFFF) << 16) | (lo & 0xFFFF);
            return new IntPtr(val);
        }

        private static void PostBackgroundClick(IntPtr hwnd, int sx, int sy, string action)
        {
            NativeMethods.POINT pt = new NativeMethods.POINT();
            pt.X = sx;
            pt.Y = sy;
            NativeMethods.ScreenToClient(hwnd, ref pt);
            IntPtr lp = MakeLParam(pt.X, pt.Y);
            if (action == "right_click")
            {
                NativeMethods.PostMessage(hwnd, NativeMethods.WM_RBUTTONDOWN, new IntPtr(2), lp);
                Thread.Sleep(20);
                NativeMethods.PostMessage(hwnd, NativeMethods.WM_RBUTTONUP, IntPtr.Zero, lp);
            }
            else if (action == "double_click")
            {
                NativeMethods.PostMessage(hwnd, NativeMethods.WM_LBUTTONDOWN, new IntPtr(1), lp);
                NativeMethods.PostMessage(hwnd, NativeMethods.WM_LBUTTONUP, IntPtr.Zero, lp);
                Thread.Sleep(40);
                NativeMethods.PostMessage(hwnd, NativeMethods.WM_LBUTTONDBLCLK, new IntPtr(1), lp);
                NativeMethods.PostMessage(hwnd, NativeMethods.WM_LBUTTONUP, IntPtr.Zero, lp);
            }
            else
            {
                NativeMethods.PostMessage(hwnd, NativeMethods.WM_LBUTTONDOWN, new IntPtr(1), lp);
                Thread.Sleep(20);
                NativeMethods.PostMessage(hwnd, NativeMethods.WM_LBUTTONUP, IntPtr.Zero, lp);
            }
        }

        private static Dictionary<string, object> HandleAct(Dictionary<string, object> p)
        {
            string action = GetString(p, "action", "").Trim().ToLowerInvariant();
            if (action.Length == 0)
            {
                throw new Exception("action is required");
            }
            bool backgroundOnly = GetBool(p, "background_only", false);
            bool explicitActivate = GetBool(p, "activate", false);
            bool background = GetBool(p, "background", !explicitActivate);
            if (explicitActivate) background = false;
            bool restoreFocus = GetBool(p, "restore_focus", action != "activate" && action != "raise" && action != "open_app");
            bool restoreCursor = GetBool(p, "restore_cursor", true);
            List<string> allowed = ParseAllowedAppsPolicy(p, true);

            if (backgroundOnly)
            {
                if (action == "activate" || action == "raise" || action == "drag" || action == "move")
                {
                    throw new Exception("action '" + action + "' requires foreground input, which is blocked in --background-only mode");
                }
                if (explicitActivate || !background)
                {
                    throw new Exception("foreground activation is blocked in --background-only mode");
                }
            }

            string refKey = GetString(p, "ref", "").Trim();
            long expectedWid = GetLong(p, "window_id", 0);
            string refWarning = null;
            RefEntry refEntry = refKey.Length > 0 ? LookupRef(refKey, expectedWid, out refWarning) : null;
            if (refKey.Length > 0 && refEntry == null)
            {
                throw new Exception("unknown ui ref '" + refKey + "'; call ui_inspect again");
            }
            if (refEntry != null && !IsAppPermitted(refEntry.App, refEntry.BundleName, refEntry.BundleId, allowed))
            {
                throw new Exception("ui ref '" + refKey + "' belongs to a blocked or non-permitted application");
            }

            WindowEntry win = null;
            if (action != "open_app" && action != "quit_app" && action != "wait")
            {
                if (refEntry != null && refEntry.Hwnd != IntPtr.Zero)
                {
                    Dictionary<string, object> wp = new Dictionary<string, object>();
                    wp["window_id"] = refEntry.Hwnd.ToInt64();
                    win = ResolveTargetWindow(wp, allowed, false);
                }
                if (win == null)
                {
                    win = ResolveTargetWindow(p, allowed, false);
                }
            }

            IntPtr prevFg = NativeMethods.GetForegroundWindow();
            NativeMethods.POINT prevCursor;
            bool hasPrevCursor = NativeMethods.GetCursorPos(out prevCursor);
            bool didForeground = false;
            bool didMoveCursor = false;

            string method = "";
            Dictionary<string, object> detail = new Dictionary<string, object>();

            try
            {
                switch (action)
                {
                    case "open_app":
                    {
                        string appName = GetString(p, "app", "").Trim();
                        if (appName.Length == 0) throw new Exception("open_app requires 'app'");
                        if (appName.IndexOf('\\') >= 0 || appName.IndexOf('/') >= 0 || appName.IndexOf("..") >= 0)
                        {
                            throw new Exception("invalid application name: file paths are not permitted");
                        }
                        if (!IsAppPermitted(appName, appName, appName, allowed))
                        {
                            throw new Exception("access to application '" + appName + "' is blocked or not permitted");
                        }
                        ProcessStartInfo psi = new ProcessStartInfo(appName);
                        psi.UseShellExecute = true;
                        if (background)
                        {
                            psi.WindowStyle = ProcessWindowStyle.Minimized;
                        }
                        Process.Start(psi);
                        method = background ? "process_start_background" : "process_start";
                        detail["app"] = appName;
                        break;
                    }
                    case "quit_app":
                    {
                        string appName = GetString(p, "app", "").Trim();
                        if (appName.Length == 0) throw new Exception("quit_app requires 'app'");
                        if (!IsAppPermitted(appName, appName, appName, allowed))
                        {
                            throw new Exception("access to application '" + appName + "' is blocked or not permitted");
                        }
                        string baseName = appName.EndsWith(".exe", StringComparison.OrdinalIgnoreCase)
                            ? appName.Substring(0, appName.Length - 4)
                            : appName;
                        Process[] procs = Process.GetProcessesByName(baseName);
                        int closed = 0;
                        for (int i = 0; i < procs.Length; i++)
                        {
                            try
                            {
                                if (procs[i].CloseMainWindow()) closed++;
                            }
                            catch { }
                            finally { procs[i].Dispose(); }
                        }
                        method = "close_main_window";
                        detail["app"] = appName;
                        detail["closed_windows"] = closed;
                        break;
                    }
                    case "activate":
                    case "raise":
                    {
                        if (win == null) throw new Exception(action + " requires a target window");
                        if (NativeMethods.IsIconic(win.Hwnd))
                        {
                            NativeMethods.ShowWindow(win.Hwnd, NativeMethods.SW_RESTORE);
                        }
                        NativeMethods.SetForegroundWindow(win.Hwnd);
                        method = "set_foreground_window";
                        detail["window_id"] = win.WindowId;
                        break;
                    }
                    case "minimize_window":
                    {
                        if (win == null) throw new Exception("minimize_window requires a target window");
                        NativeMethods.ShowWindow(win.Hwnd, NativeMethods.SW_MINIMIZE);
                        method = "show_window_minimize";
                        detail["window_id"] = win.WindowId;
                        break;
                    }
                    case "unminimize_window":
                    {
                        if (win == null) throw new Exception("unminimize_window requires a target window");
                        NativeMethods.ShowWindow(win.Hwnd, NativeMethods.SW_SHOWNOACTIVATE);
                        method = "show_window_noactivate";
                        detail["window_id"] = win.WindowId;
                        break;
                    }
                    case "close_window":
                    {
                        if (win == null) throw new Exception("close_window requires a target window");
                        bool closed = false;
                        try
                        {
                            AutomationElement el = AutomationElement.FromHandle(win.Hwnd);
                            object wp;
                            if (el != null && el.TryGetCurrentPattern(WindowPattern.Pattern, out wp))
                            {
                                ((WindowPattern)wp).Close();
                                closed = true;
                                method = "uia_window_close";
                            }
                        }
                        catch { }
                        if (!closed)
                        {
                            NativeMethods.PostMessage(win.Hwnd, NativeMethods.WM_CLOSE, IntPtr.Zero, IntPtr.Zero);
                            method = "wm_close";
                        }
                        detail["window_id"] = win.WindowId;
                        break;
                    }
                    case "move_window":
                    case "resize_window":
                    {
                        if (win == null) throw new Exception(action + " requires a target window");
                        int nx = p.ContainsKey("x") ? (int)Math.Round(GetDouble(p, "x", win.X)) : (int)Math.Round(win.X);
                        int ny = p.ContainsKey("y") ? (int)Math.Round(GetDouble(p, "y", win.Y)) : (int)Math.Round(win.Y);
                        int nw = p.ContainsKey("width") ? Math.Max(80, (int)Math.Round(GetDouble(p, "width", win.Width))) : (int)Math.Round(win.Width);
                        int nh = p.ContainsKey("height") ? Math.Max(60, (int)Math.Round(GetDouble(p, "height", win.Height))) : (int)Math.Round(win.Height);
                        NativeMethods.MoveWindow(win.Hwnd, nx, ny, nw, nh, true);
                        method = "win32_move_window";
                        detail["window_id"] = win.WindowId;
                        detail["x"] = nx;
                        detail["y"] = ny;
                        detail["width"] = nw;
                        detail["height"] = nh;
                        break;
                    }
                    case "focus":
                    {
                        if (refEntry != null && refEntry.Element != null)
                        {
                            refEntry.Element.SetFocus();
                            method = "uia_set_focus";
                        }
                        else if (win != null)
                        {
                            AutomationElement el = AutomationElement.FromHandle(win.Hwnd);
                            if (el != null) el.SetFocus();
                            method = "uia_window_focus";
                        }
                        else
                        {
                            throw new Exception("focus requires ref or target window");
                        }
                        break;
                    }
                    case "press":
                    {
                        if (refEntry == null || refEntry.Element == null)
                        {
                            throw new Exception("press requires ref from ui_inspect");
                        }
                        bool invoked = false;
                        try
                        {
                            invoked = TryInvokeBackgroundPattern(refEntry.Element, out method);
                        }
                        catch (ElementNotAvailableException)
                        {
                            throw new Exception("stale ui ref '" + refKey + "': UI Automation element became unavailable during press (DOM or UI changed); call ui_inspect again");
                        }
                        if (!invoked)
                        {
                            if (backgroundOnly)
                            {
                                throw new Exception("element " + refKey + " does not expose a background UIA invoke/toggle/select/expand pattern in --background-only mode");
                            }
                            if (win != null && refEntry.LiveBox != null && refEntry.LiveBox.Length >= 4)
                            {
                                int sx, sy;
                                ResolveScreenPoint(p, win, refEntry, "x", "y", out sx, out sy);
                                PostBackgroundClick(win.Hwnd, sx, sy, "click");
                                method = "wm_lbutton_click";
                            }
                            else
                            {
                                throw new Exception("element " + refKey + " cannot be invoked");
                            }
                        }
                        detail["ref"] = refKey;
                        break;
                    }
                    case "set_value":
                    {
                        if (refEntry == null || refEntry.Element == null)
                        {
                            throw new Exception("set_value requires ref from ui_inspect");
                        }
                        bool isPwd = refEntry.Secure;
                        if (!isPwd)
                        {
                            try { isPwd = refEntry.Element.Current.IsPassword; } catch { }
                        }
                        if (isPwd)
                        {
                            throw new Exception("refusing to set value on password field " + refKey);
                        }
                        string text = GetString(p, "text", "");
                        try
                        {
                            object vpObj;
                            if (!refEntry.Element.TryGetCurrentPattern(ValuePattern.Pattern, out vpObj))
                            {
                                throw new Exception("element " + refKey + " does not support ValuePattern");
                            }
                            ValuePattern vp = (ValuePattern)vpObj;
                            if (vp.Current.IsReadOnly)
                            {
                                throw new Exception("element " + refKey + " is read-only");
                            }
                            vp.SetValue(text);
                        }
                        catch (ElementNotAvailableException)
                        {
                            throw new Exception("stale ui ref '" + refKey + "': UI Automation element became unavailable during set_value (DOM or UI changed); call ui_inspect again");
                        }
                        if (GetBool(p, "press_enter", false) && win != null)
                        {
                            NativeMethods.PostMessage(win.Hwnd, NativeMethods.WM_KEYDOWN, new IntPtr(0x0D), IntPtr.Zero);
                            NativeMethods.PostMessage(win.Hwnd, NativeMethods.WM_KEYUP, new IntPtr(0x0D), IntPtr.Zero);
                        }
                        method = "uia_value_pattern";
                        detail["ref"] = refKey;
                        detail["length"] = text.Length;
                        break;
                    }
                    case "menu":
                    {
                        if (win == null) throw new Exception("menu requires a target window");
                        List<string> path = GetStringList(p, "menu_path");
                        if (path.Count == 0) throw new Exception("menu requires non-empty menu_path");
                        AutomationElement cur = AutomationElement.FromHandle(win.Hwnd);
                        if (cur == null) throw new Exception("failed to attach UI Automation to window_id " + win.WindowId);
                        for (int i = 0; i < path.Count; i++)
                        {
                            string seg = path[i].Trim();
                            Condition cond = new AndCondition(
                                new PropertyCondition(AutomationElement.ControlTypeProperty, ControlType.MenuItem),
                                new PropertyCondition(AutomationElement.NameProperty, seg, PropertyConditionFlags.IgnoreCase));
                            AutomationElement found = cur.FindFirst(TreeScope.Descendants, cond);
                            if (found == null)
                            {
                                throw new Exception("menu item '" + seg + "' not found");
                            }
                            if (i < path.Count - 1)
                            {
                                object ecp;
                                if (found.TryGetCurrentPattern(ExpandCollapsePattern.Pattern, out ecp))
                                {
                                    ((ExpandCollapsePattern)ecp).Expand();
                                    Thread.Sleep(80);
                                }
                                cur = found;
                            }
                            else
                            {
                                string invMethod;
                                if (!TryInvokeBackgroundPattern(found, out invMethod))
                                {
                                    throw new Exception("menu item '" + seg + "' cannot be invoked");
                                }
                                method = "uia_menu_" + invMethod;
                            }
                        }
                        detail["menu_path"] = path;
                        break;
                    }
                    case "click":
                    case "double_click":
                    case "right_click":
                    {
                        if (action == "click" && background && refEntry != null && refEntry.Element != null)
                        {
                            if (TryInvokeBackgroundPattern(refEntry.Element, out method))
                            {
                                detail["ref"] = refKey;
                                break;
                            }
                        }
                        int sx, sy;
                        ResolveScreenPoint(p, win, refEntry, "x", "y", out sx, out sy);
                        if (action == "click" && background && refEntry == null)
                        {
                            try
                            {
                                AutomationElement hit = AutomationElement.FromPoint(new System.Windows.Point(sx, sy));
                                if (hit != null)
                                {
                                    int hitPid = hit.Current.ProcessId;
                                    string hitApp = "";
                                    try
                                    {
                                        using (Process hp = Process.GetProcessById(hitPid)) { hitApp = hp.ProcessName; }
                                    }
                                    catch { }
                                    if (!IsAppPermitted(hitApp, hitApp + ".exe", (hitApp + ".exe").ToLowerInvariant(), allowed))
                                    {
                                        throw new Exception("target coordinate belongs to a blocked or non-permitted application");
                                    }
                                    if (TryInvokeBackgroundPattern(hit, out method))
                                    {
                                        detail["x"] = sx;
                                        detail["y"] = sy;
                                        break;
                                    }
                                }
                            }
                            catch (Exception ex)
                            {
                                if (ex.Message.IndexOf("blocked or non-permitted") >= 0) throw;
                            }
                        }
                        if (background)
                        {
                            if (win == null)
                            {
                                throw new Exception("background " + action + " requires a target window");
                            }
                            PostBackgroundClick(win.Hwnd, sx, sy, action);
                            method = "win32_postmessage_" + action;
                        }
                        else
                        {
                            if (win != null)
                            {
                                NativeMethods.SetForegroundWindow(win.Hwnd);
                                didForeground = true;
                                Thread.Sleep(50);
                            }
                            didMoveCursor = true;
                            if (action == "right_click")
                            {
                                SendMouseAbs(sx, sy, NativeMethods.MOUSEEVENTF_MOVE | NativeMethods.MOUSEEVENTF_RIGHTDOWN, 0);
                                Thread.Sleep(20);
                                SendMouseAbs(sx, sy, NativeMethods.MOUSEEVENTF_RIGHTUP, 0);
                            }
                            else if (action == "double_click")
                            {
                                SendMouseAbs(sx, sy, NativeMethods.MOUSEEVENTF_MOVE | NativeMethods.MOUSEEVENTF_LEFTDOWN, 0);
                                SendMouseAbs(sx, sy, NativeMethods.MOUSEEVENTF_LEFTUP, 0);
                                Thread.Sleep(50);
                                SendMouseAbs(sx, sy, NativeMethods.MOUSEEVENTF_LEFTDOWN, 0);
                                SendMouseAbs(sx, sy, NativeMethods.MOUSEEVENTF_LEFTUP, 0);
                            }
                            else
                            {
                                SendMouseAbs(sx, sy, NativeMethods.MOUSEEVENTF_MOVE | NativeMethods.MOUSEEVENTF_LEFTDOWN, 0);
                                Thread.Sleep(20);
                                SendMouseAbs(sx, sy, NativeMethods.MOUSEEVENTF_LEFTUP, 0);
                            }
                            method = "sendinput_" + action;
                        }
                        detail["x"] = sx;
                        detail["y"] = sy;
                        break;
                    }
                    case "move":
                    {
                        int sx, sy;
                        ResolveScreenPoint(p, win, refEntry, "x", "y", out sx, out sy);
                        didMoveCursor = true;
                        SendMouseAbs(sx, sy, NativeMethods.MOUSEEVENTF_MOVE, 0);
                        method = "sendinput_move";
                        detail["x"] = sx;
                        detail["y"] = sy;
                        break;
                    }
                    case "drag":
                    {
                        Dictionary<string, object> dragP = new Dictionary<string, object>(p);
                        if (!dragP.ContainsKey("from_x") || !dragP.ContainsKey("from_y") || !dragP.ContainsKey("to_x") || !dragP.ContainsKey("to_y"))
                        {
                            if (dragP.ContainsKey("x") && dragP.ContainsKey("y") && (dragP.ContainsKey("dx") || dragP.ContainsKey("dy")))
                            {
                                double sx0 = GetDouble(dragP, "x", 0);
                                double sy0 = GetDouble(dragP, "y", 0);
                                double ddx = GetDouble(dragP, "dx", 0);
                                double ddy = GetDouble(dragP, "dy", 0);
                                dragP["from_x"] = sx0;
                                dragP["from_y"] = sy0;
                                dragP["to_x"] = sx0 + ddx;
                                dragP["to_y"] = sy0 + ddy;
                            }
                            else
                            {
                                throw new Exception("drag requires either (from_x, from_y, to_x, to_y) or (x, y, dx, dy)");
                            }
                        }
                        int fx, fy, tx, ty;
                        ResolveScreenPoint(dragP, win, null, "from_x", "from_y", out fx, out fy);
                        ResolveScreenPoint(dragP, win, null, "to_x", "to_y", out tx, out ty);
                        if (win != null)
                        {
                            NativeMethods.SetForegroundWindow(win.Hwnd);
                            didForeground = true;
                            Thread.Sleep(50);
                        }
                        didMoveCursor = true;
                        SendMouseAbs(fx, fy, NativeMethods.MOUSEEVENTF_MOVE | NativeMethods.MOUSEEVENTF_LEFTDOWN, 0);
                        int steps = 12;
                        for (int i = 1; i <= steps; i++)
                        {
                            int mx = fx + (tx - fx) * i / steps;
                            int my = fy + (ty - fy) * i / steps;
                            Thread.Sleep(12);
                            SendMouseAbs(mx, my, NativeMethods.MOUSEEVENTF_MOVE, 0);
                        }
                        SendMouseAbs(tx, ty, NativeMethods.MOUSEEVENTF_LEFTUP, 0);
                        method = "sendinput_drag";
                        detail["from"] = new int[] { fx, fy };
                        detail["to"] = new int[] { tx, ty };
                        break;
                    }
                    case "scroll":
                    {
                        int dx = GetInt(p, "dx", 0);
                        int dy = GetInt(p, "dy", -3);
                        if (refEntry != null && refEntry.Element != null)
                        {
                            object spObj;
                            if (refEntry.Element.TryGetCurrentPattern(ScrollPattern.Pattern, out spObj))
                            {
                                ScrollPattern sp = (ScrollPattern)spObj;
                                ScrollAmount ha = dx == 0 ? ScrollAmount.NoAmount : (dx > 0 ? ScrollAmount.SmallIncrement : ScrollAmount.SmallDecrement);
                                ScrollAmount va = dy == 0 ? ScrollAmount.NoAmount : (dy < 0 ? ScrollAmount.SmallIncrement : ScrollAmount.SmallDecrement);
                                sp.Scroll(ha, va);
                                method = "uia_scroll_pattern";
                                detail["dx"] = dx;
                                detail["dy"] = dy;
                                break;
                            }
                        }
                        int sx = win != null ? (int)Math.Round(win.X + win.Width / 2.0) : 0;
                        int sy = win != null ? (int)Math.Round(win.Y + win.Height / 2.0) : 0;
                        if (p.ContainsKey("x") && p.ContainsKey("y"))
                        {
                            ResolveScreenPoint(p, win, refEntry, "x", "y", out sx, out sy);
                        }
                        if (background && win != null)
                        {
                            IntPtr lp = MakeLParam(sx, sy);
                            if (dy != 0)
                            {
                                int delta = dy * NativeMethods.WHEEL_DELTA;
                                NativeMethods.PostMessage(win.Hwnd, NativeMethods.WM_MOUSEWHEEL, MakeLParam(0, delta), lp);
                            }
                            if (dx != 0)
                            {
                                int delta = dx * NativeMethods.WHEEL_DELTA;
                                NativeMethods.PostMessage(win.Hwnd, NativeMethods.WM_MOUSEHWHEEL, MakeLParam(0, delta), lp);
                            }
                            method = "win32_postmessage_scroll";
                        }
                        else
                        {
                            if (win != null)
                            {
                                NativeMethods.SetForegroundWindow(win.Hwnd);
                                didForeground = true;
                                Thread.Sleep(40);
                            }
                            didMoveCursor = true;
                            if (dy != 0)
                            {
                                SendMouseAbs(sx, sy, NativeMethods.MOUSEEVENTF_MOVE | NativeMethods.MOUSEEVENTF_WHEEL, unchecked((uint)(dy * NativeMethods.WHEEL_DELTA)));
                            }
                            if (dx != 0)
                            {
                                SendMouseAbs(sx, sy, NativeMethods.MOUSEEVENTF_MOVE | NativeMethods.MOUSEEVENTF_HWHEEL, unchecked((uint)(dx * NativeMethods.WHEEL_DELTA)));
                            }
                            method = "sendinput_scroll";
                        }
                        detail["dx"] = dx;
                        detail["dy"] = dy;
                        break;
                    }
                    case "type":
                    {
                        if (refEntry != null)
                        {
                            bool isPwd = refEntry.Secure;
                            if (!isPwd && refEntry.Element != null)
                            {
                                try { isPwd = refEntry.Element.Current.IsPassword; } catch { }
                            }
                            if (isPwd)
                            {
                                throw new Exception("refusing to type into password field " + refKey);
                            }
                        }
                        if (refEntry == null && p.ContainsKey("x") && p.ContainsKey("y"))
                        {
                            int tx, ty;
                            ResolveScreenPoint(p, win, null, "x", "y", out tx, out ty);
                            try
                            {
                                AutomationElement hit = AutomationElement.FromPoint(new System.Windows.Point(tx, ty));
                                if (hit != null && hit.Current.IsPassword)
                                {
                                    throw new Exception("refusing to type into password field at coordinates");
                                }
                            }
                            catch (Exception ex)
                            {
                                if (ex.Message.IndexOf("password") >= 0) throw;
                            }
                        }
                        try
                        {
                            AutomationElement curFocus = AutomationElement.FocusedElement;
                            if (curFocus != null && (win == null || curFocus.Current.ProcessId == win.Pid) && curFocus.Current.IsPassword)
                            {
                                throw new Exception("refusing to type into focused password field");
                            }
                        }
                        catch (Exception ex)
                        {
                            if (ex.Message.IndexOf("password") >= 0) throw;
                        }
                        string text = GetString(p, "text", "");
                        string typeMethod = GetString(p, "method", "auto").Trim().ToLowerInvariant();
                        bool clear = GetBool(p, "clear", false);
                        bool pressEnter = GetBool(p, "press_enter", false);

                        if (typeMethod == "paste" && backgroundOnly)
                        {
                            throw new Exception("type with method='paste' is blocked in --background-only mode");
                        }

                        // Background-first: try UIA ValuePattern on ref or focused control.
                        bool done = false;
                        if (typeMethod != "paste" && typeMethod != "keystrokes")
                        {
                            AutomationElement targetEl = refEntry != null ? refEntry.Element : null;
                            if (targetEl == null && win != null)
                            {
                                try
                                {
                                    AutomationElement f = AutomationElement.FocusedElement;
                                    if (f != null && f.Current.ProcessId == win.Pid) targetEl = f;
                                }
                                catch { }
                            }
                            if (targetEl != null)
                            {
                                try
                                {
                                    if (targetEl.Current.IsPassword)
                                    {
                                        throw new Exception("refusing to type into password field");
                                    }
                                    object vpObj;
                                    if (targetEl.TryGetCurrentPattern(ValuePattern.Pattern, out vpObj))
                                    {
                                        ValuePattern vp = (ValuePattern)vpObj;
                                        if (!vp.Current.IsReadOnly)
                                        {
                                            string nextVal = clear ? text : ((vp.Current.Value ?? "") + text);
                                            vp.SetValue(nextVal);
                                            if (pressEnter && win != null)
                                            {
                                                NativeMethods.PostMessage(win.Hwnd, NativeMethods.WM_KEYDOWN, new IntPtr(0x0D), IntPtr.Zero);
                                                NativeMethods.PostMessage(win.Hwnd, NativeMethods.WM_KEYUP, new IntPtr(0x0D), IntPtr.Zero);
                                            }
                                            method = "uia_value_pattern";
                                            done = true;
                                        }
                                    }
                                }
                                catch (Exception ex)
                                {
                                    if (ex.Message.IndexOf("password") >= 0) throw;
                                }
                            }
                        }

                        if (!done && background)
                        {
                            if (win == null)
                            {
                                throw new Exception("background type requires ref or target window");
                            }
                            for (int i = 0; i < text.Length; i++)
                            {
                                NativeMethods.PostMessage(win.Hwnd, NativeMethods.WM_CHAR, new IntPtr((int)text[i]), IntPtr.Zero);
                            }
                            if (pressEnter)
                            {
                                NativeMethods.PostMessage(win.Hwnd, NativeMethods.WM_KEYDOWN, new IntPtr(0x0D), IntPtr.Zero);
                                NativeMethods.PostMessage(win.Hwnd, NativeMethods.WM_KEYUP, new IntPtr(0x0D), IntPtr.Zero);
                            }
                            method = "win32_postmessage_char";
                            done = true;
                        }

                        if (!done)
                        {
                            if (win != null)
                            {
                                NativeMethods.SetForegroundWindow(win.Hwnd);
                                didForeground = true;
                                Thread.Sleep(60);
                            }
                            if (refEntry != null && refEntry.Element != null)
                            {
                                try { refEntry.Element.SetFocus(); } catch { }
                            }
                            if (clear)
                            {
                                SendKeyChord(new List<ushort> { 0x11, (ushort)'A' });
                                Thread.Sleep(20);
                                SendKeyChord(new List<ushort> { 0x08 });
                                Thread.Sleep(20);
                            }
                            if (typeMethod == "paste")
                            {
                                string oldClip = null;
                                bool hadClip = false;
                                try
                                {
                                    if (System.Windows.Forms.Clipboard.ContainsText())
                                    {
                                        oldClip = System.Windows.Forms.Clipboard.GetText();
                                        hadClip = true;
                                    }
                                    System.Windows.Forms.Clipboard.SetText(text);
                                    Thread.Sleep(25);
                                    SendKeyChord(new List<ushort> { 0x11, (ushort)'V' });
                                    Thread.Sleep(35);
                                }
                                finally
                                {
                                    if (hadClip && oldClip != null)
                                    {
                                        try { System.Windows.Forms.Clipboard.SetText(oldClip); } catch { }
                                    }
                                }
                                method = "foreground_clipboard_paste";
                                detail["clipboard_used"] = true;
                            }
                            else
                            {
                                SendUnicodeString(text);
                                method = "sendinput_unicode";
                            }
                            if (pressEnter)
                            {
                                SendKeyChord(new List<ushort> { 0x0D });
                            }
                        }
                        detail["length"] = text.Length;
                        break;
                    }
                    case "hotkey":
                    case "key":
                    {
                        List<string> keys = GetStringList(p, "keys");
                        if (keys.Count == 0)
                        {
                            string single = GetString(p, "key", "").Trim();
                            if (single.Length > 0) keys.Add(single);
                        }
                        if (keys.Count == 0) throw new Exception(action + " requires non-empty 'keys' or 'key'");
                        List<ushort> vks = new List<ushort>(keys.Count);
                        for (int i = 0; i < keys.Count; i++)
                        {
                            vks.Add(MapKeyToVK(keys[i]));
                        }
                        if (background)
                        {
                            if (win == null)
                            {
                                throw new Exception("background " + action + " requires a target window");
                            }
                            if (vks.Count == 1)
                            {
                                NativeMethods.PostMessage(win.Hwnd, NativeMethods.WM_KEYDOWN, new IntPtr(vks[0]), IntPtr.Zero);
                                Thread.Sleep(15);
                                NativeMethods.PostMessage(win.Hwnd, NativeMethods.WM_KEYUP, new IntPtr(vks[0]), IntPtr.Zero);
                                method = "win32_postmessage_key";
                            }
                            else if (backgroundOnly)
                            {
                                throw new Exception("multi-key modifier hotkeys require foreground input, which is blocked in --background-only mode; use action='menu' or 'press' instead");
                            }
                            else
                            {
                                NativeMethods.SetForegroundWindow(win.Hwnd);
                                didForeground = true;
                                Thread.Sleep(50);
                                SendKeyChord(vks);
                                method = "sendinput_hotkey";
                            }
                        }
                        else
                        {
                            if (win != null)
                            {
                                NativeMethods.SetForegroundWindow(win.Hwnd);
                                didForeground = true;
                                Thread.Sleep(50);
                            }
                            SendKeyChord(vks);
                            method = "sendinput_hotkey";
                        }
                        detail["keys"] = keys;
                        break;
                    }
                    case "wait":
                    {
                        string wq = GetString(p, "wait_for_query", "").Trim();
                        if (wq.Length == 0)
                        {
                            int ms = ClampInt(GetInt(p, "wait_ms", 500), 10, 10000);
                            Thread.Sleep(ms);
                            method = "sleep";
                            detail["waited_ms"] = ms;
                        }
                        else
                        {
                            string until = GetString(p, "wait_until", "present").Trim().ToLowerInvariant();
                            if (until != "gone") until = "present";
                            int timeoutMs = ClampInt(GetInt(p, "timeout_ms", 5000), 200, 15000);
                            Stopwatch sw = Stopwatch.StartNew();
                            WindowEntry targetWin = ResolveTargetWindow(p, allowed, true);
                            if (targetWin == null)
                            {
                                throw new Exception("wait requires a target window");
                            }
                            while (true)
                            {
                                int count = 0;
                                AutomationElement root = AutomationElement.FromHandle(targetWin.Hwnd);
                                if (root != null)
                                {
                                    List<RefEntry> dummy;
                                    Dictionary<string, object> insp = InspectElementTree(root, "window", targetWin, wq, false, 14, 20, false, out dummy);
                                    count = GetInt(insp, "node_count", 0);
                                }
                                if ((until == "present" && count > 0) || (until == "gone" && count == 0))
                                {
                                    method = "poll_uia";
                                    detail["matched"] = true;
                                    detail["elapsed_ms"] = sw.ElapsedMilliseconds;
                                    break;
                                }
                                if (sw.ElapsedMilliseconds >= timeoutMs)
                                {
                                    throw new Exception("timed out waiting for '" + wq + "' to be " + until + " after " + timeoutMs + "ms");
                                }
                                Thread.Sleep(250);
                            }
                        }
                        break;
                    }
                    default:
                    {
                        string hint = (action == "shortcut" || action == "press_key") ? " (did you mean 'key' or 'hotkey'?)" : "";
                        throw new Exception("unsupported action '" + action + "'" + hint + "; valid actions: " + string.Join(", ", ValidActions));
                    }
                }
            }
            finally
            {
                if (didMoveCursor && restoreCursor && hasPrevCursor)
                {
                    try { NativeMethods.SetCursorPos(prevCursor.X, prevCursor.Y); } catch { }
                }
                if (didForeground && restoreFocus && prevFg != IntPtr.Zero && NativeMethods.IsWindow(prevFg))
                {
                    try { NativeMethods.SetForegroundWindow(prevFg); } catch { }
                }
            }

            bool inspectAfter = GetBool(p, "inspect_after", false);
            bool screenshotAfter = GetBool(p, "screenshot_after", false);
            if ((inspectAfter || screenshotAfter) && action != "wait")
            {
                bool hasExplicitWait = p != null && p.ContainsKey("wait_ms");
                int settle = ClampInt(GetInt(p, "wait_ms", 120), 0, 10000);
                if (settle > 0)
                {
                    Thread.Sleep(settle);
                    if (hasExplicitWait) detail["settled_ms"] = settle;
                }
            }

            bool usedForeground = didForeground || didMoveCursor || action == "activate" || action == "raise" || action == "move" || action == "drag";
            Dictionary<string, object> res = new Dictionary<string, object>();
            res["action"] = action;
            res["method"] = method;
            res["background"] = !usedForeground;
            if (usedForeground)
            {
                res["foreground_required"] = true;
            }
            if (!string.IsNullOrEmpty(refWarning))
            {
                res["ref_warning"] = refWarning;
            }
            res["detail"] = detail;

            if (inspectAfter)
            {
                try
                {
                    Dictionary<string, object> ip = new Dictionary<string, object>();
                    if (win != null) ip["window_id"] = win.WindowId;
                    ip["allowed_apps"] = allowed;
                    res["inspect"] = HandleInspect(ip);
                }
                catch { }
            }
            if (screenshotAfter)
            {
                try
                {
                    Dictionary<string, object> sp = new Dictionary<string, object>();
                    if (win != null) sp["window_id"] = win.WindowId;
                    sp["allowed_apps"] = allowed;
                    sp["background_only"] = backgroundOnly;
                    res["screenshot"] = HandleScreenshot(sp);
                }
                catch { }
            }
            return res;
        }

        private static string GetString(Dictionary<string, object> m, string key, string defVal)
        {
            object v;
            if (m == null || !m.TryGetValue(key, out v) || v == null) return defVal;
            return Convert.ToString(v) ?? defVal;
        }

        private static bool GetBool(Dictionary<string, object> m, string key, bool defVal)
        {
            object v;
            if (m == null || !m.TryGetValue(key, out v) || v == null) return defVal;
            if (v is bool) return (bool)v;
            bool parsed;
            if (bool.TryParse(Convert.ToString(v), out parsed)) return parsed;
            return defVal;
        }

        private static int GetInt(Dictionary<string, object> m, string key, int defVal)
        {
            object v;
            if (m == null || !m.TryGetValue(key, out v) || v == null) return defVal;
            try { return Convert.ToInt32(v); } catch { return defVal; }
        }

        private static long GetLong(Dictionary<string, object> m, string key, long defVal)
        {
            object v;
            if (m == null || !m.TryGetValue(key, out v) || v == null) return defVal;
            try { return Convert.ToInt64(v); } catch { return defVal; }
        }

        private static double GetDouble(Dictionary<string, object> m, string key, double defVal)
        {
            object v;
            if (m == null || !m.TryGetValue(key, out v) || v == null) return defVal;
            try { return Convert.ToDouble(v); } catch { return defVal; }
        }

        private static Dictionary<string, object> GetMap(Dictionary<string, object> m, string key)
        {
            object v;
            if (m == null || !m.TryGetValue(key, out v) || v == null) return null;
            return v as Dictionary<string, object>;
        }

        private static List<string> GetStringList(Dictionary<string, object> m, string key)
        {
            List<string> outList = new List<string>();
            object v;
            if (m == null || !m.TryGetValue(key, out v) || v == null) return outList;
            IEnumerable en = v as IEnumerable;
            if (en == null || v is string) return outList;
            foreach (object item in en)
            {
                if (item != null)
                {
                    string s = Convert.ToString(item);
                    if (!string.IsNullOrEmpty(s)) outList.Add(s);
                }
            }
            return outList;
        }

        private static int ClampInt(int v, int lo, int hi)
        {
            if (v < lo) return lo;
            if (v > hi) return hi;
            return v;
        }
    }
}
