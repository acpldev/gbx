import AppKit
import ApplicationServices
import Carbon.HIToolbox
import CoreGraphics
import CoreText
import Foundation
import ImageIO
import ScreenCaptureKit
import UniformTypeIdentifiers

struct RectDTO {
    var x: Double
    var y: Double
    var width: Double
    var height: Double

    func toDict() -> [String: Any] {
        [
            "x": x,
            "y": y,
            "width": width,
            "height": height
        ]
    }
}

struct DisplayDTO {
    var id: UInt32
    var x: Double
    var y: Double
    var width: Double
    var height: Double
    var scale: Double
    var main: Bool

    func toDict() -> [String: Any] {
        [
            "id": id,
            "x": x,
            "y": y,
            "width": width,
            "height": height,
            "scale": scale,
            "main": main
        ]
    }
}

struct WindowDTO {
    var window_id: Int
    var pid: Int32
    var app: String
    var bundle_name: String
    var bundle_id: String
    var title: String
    var frontmost: Bool
    var is_on_screen: Bool
    var layer: Int
    var bounds: RectDTO
    var display_scale: Double

    func toDict() -> [String: Any] {
        [
            "window_id": window_id,
            "pid": Int(pid),
            "app": app,
            "bundle_name": bundle_name,
            "bundle_id": bundle_id,
            "title": title,
            "frontmost": frontmost,
            "is_on_screen": is_on_screen,
            "layer": layer,
            "bounds": bounds.toDict(),
            "display_scale": display_scale
        ]
    }
}

struct UINodeDTO {
    var ref: String
    var role: String
    var subrole: String?
    var title: String?
    var description: String?
    var value: String?
    var placeholder: String?
    var disabled: Bool?
    var focused: Bool?
    var selected: Bool?
    var editable: Bool?
    var secure: Bool?
    var actions: [String]?
    var box: [Double]?
    var depth: Int

    func toDict() -> [String: Any] {
        var d: [String: Any] = [
            "ref": ref,
            "role": role,
            "depth": depth
        ]
        if let subrole { d["subrole"] = subrole }
        if let title { d["title"] = title }
        if let description { d["description"] = description }
        if let value { d["value"] = value }
        if let placeholder { d["placeholder"] = placeholder }
        if let disabled { d["disabled"] = disabled }
        if let focused { d["focused"] = focused }
        if let selected { d["selected"] = selected }
        if let editable { d["editable"] = editable }
        if let secure { d["secure"] = secure }
        if let actions { d["actions"] = actions }
        if let box { d["box"] = box }
        return d
    }
}

struct RefEntry {
    let snapshotID: Int
    let qualifiedRef: String
    let element: AXUIElement
    let pid: pid_t
    let appName: String
    let bundleName: String
    let bundleID: String
    let windowID: Int
    let windowBounds: CGRect
    let secure: Bool
}

struct LastShotMapping {
    let windowID: Int
    let pid: pid_t
    let appName: String
    let bundleName: String
    let bundleID: String
    let windowBounds: CGRect
    let bounds: CGRect
    let imageWidth: Int
    let imageHeight: Int
    let scaleX: Double
    let scaleY: Double
}

struct AppInstanceKey: Hashable {
    let pid: pid_t
    let launchTime: Int64
}

struct TopWindowHit {
    let windowID: Int
    let pid: pid_t
    let appName: String
    let bundleName: String
    let bundleID: String

    func toDict() -> [String: Any] {
        [
            "window_id": windowID,
            "pid": Int(pid),
            "app": appName,
            "bundle_id": bundleID
        ]
    }
}

final class LockedBox<T>: @unchecked Sendable {
    private let lock = NSLock()
    private var storage: T

    init(_ initial: T) {
        self.storage = initial
    }

    func set(_ value: T) {
        lock.lock()
        storage = value
        lock.unlock()
    }

    func get() -> T {
        lock.lock()
        defer { lock.unlock() }
        return storage
    }

    func withLock<R>(_ body: (inout T) -> R) -> R {
        lock.lock()
        defer { lock.unlock() }
        return body(&storage)
    }
}

final class CUAHelper {
    private var snapshotSeq: Int = 0
    private var snapshotRefs: [Int: [String: RefEntry]] = [:]
    private var latestRefs: [String: RefEntry] = [:]
    private var unlockedApps: [AppInstanceKey: Bool] = [:]
    private var lastShot: LastShotMapping?
    private var cachedLayoutID: String = ""
    private var cachedLayoutMap: [String: CGKeyCode] = [:]

    private let blockedBundleIDs: Set<String> = [
        "com.apple.securityagent",
        "com.apple.localauthentication.uiagent",
        "com.apple.coreservices.uiagent",
        "com.apple.authkituiservice",
        "com.apple.security.authorizationhost",
        "com.apple.usernotificationcenter",
        "com.apple.loginwindow",
        "com.apple.screensaver.engine",
        "com.apple.keychainaccess"
    ]

    private let blockedAppNames: Set<String> = [
        "securityagent",
        "keychain access",
        "coreautha",
        "coreservicesuiagent",
        "localauthenticationuiagent",
        "authkituiservice",
        "usernotificationcenter",
        "screensaverengine",
        "loginwindow",
        "authorizationhost"
    ]

    private static let validActions: [String] = [
        "press", "set_value", "focus", "activate", "raise", "menu",
        "move_window", "resize_window", "minimize_window", "unminimize_window", "close_window",
        "open_app", "quit_app",
        "click", "double_click", "right_click", "move", "drag", "scroll",
        "type", "hotkey", "wait"
    ]

    private static let ansiKeyCodeMap: [String: CGKeyCode] = [
        "a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9,
        "b": 11, "q": 12, "w": 13, "e": 14, "r": 15, "y": 16, "t": 17,
        "1": 18, "2": 19, "3": 20, "4": 21, "6": 22, "5": 23, "=": 24, "9": 25, "7": 26,
        "-": 27, "8": 28, "0": 29, "]": 30, "o": 31, "u": 32, "[": 33, "i": 34, "p": 35,
        "return": 36, "enter": 36, "l": 37, "j": 38, "'": 39, "k": 40, ";": 41, "\\": 42,
        ",": 43, "/": 44, "n": 45, "m": 46, ".": 47, "tab": 48, "space": 49, "`": 50,
        "backspace": 51, "delete": 51, "del": 117, "forwarddelete": 117, "forward_delete": 117,
        "esc": 53, "escape": 53, "capslock": 57, "caps_lock": 57,
        "kp_enter": 76, "numpad_enter": 76,
        "f1": 122, "f2": 120, "f3": 99, "f4": 118, "f5": 96, "f6": 97, "f7": 98, "f8": 100,
        "f9": 101, "f10": 109, "f11": 103, "f12": 111,
        "f13": 105, "f14": 107, "f15": 113, "f16": 106, "f17": 64, "f18": 79, "f19": 80, "f20": 90,
        "home": 115, "pageup": 116, "end": 119, "pagedown": 121,
        "left": 123, "right": 124, "down": 125, "up": 126
    ]

    private let interactiveRoles: Set<String> = [
        "AXButton", "AXTextField", "AXTextArea", "AXSearchField", "AXComboBox",
        "AXCheckBox", "AXRadioButton", "AXPopUpButton", "AXMenuItem", "AXMenuButton",
        "AXMenuBarItem", "AXTab", "AXLink", "AXSlider", "AXIncrementor", "AXSwitch",
        "AXDisclosureTriangle", "AXOutlineRow", "AXRow", "AXCell", "AXRadioGroup",
        "AXSegmentedControl", "AXColorWell", "AXDateField", "AXSecureTextField"
    ]

    private let containerRoles: Set<String> = [
        "AXGroup", "AXGenericElement", "AXSplitGroup", "AXSplitter", "AXLayoutArea",
        "AXLayoutItem", "AXScrollArea", "AXUnknown", "AXWebArea"
    ]

    private let informativeRoles: Set<String> = [
        "AXStaticText", "AXHeading", "AXImage", "AXToolbar", "AXTabGroup",
        "AXSheet", "AXDialog", "AXList", "AXTable"
    ]

    private let leafRoles: Set<String> = [
        "AXStaticText", "AXImage", "AXCheckBox", "AXRadioButton",
        "AXSlider", "AXIncrementor", "AXSwitch", "AXSecureTextField", "AXSeparator"
    ]

    private let nonEditableRoles: Set<String> = [
        "AXStaticText", "AXImage", "AXMenuBar", "AXSeparator", "AXScrollBar"
    ]

    private let primaryClickActions: Set<String> = [
        "AXPress", "AXConfirm", "AXPick", "AXIncrement", "AXDecrement"
    ]

    private let usefulActions: Set<String> = [
        "AXPress", "AXConfirm", "AXShowMenu", "AXIncrement", "AXDecrement",
        "AXCancel", "AXRaise", "AXPick", "AXScrollToVisible"
    ]

    private static let nodeBatchAttrs: CFArray = [
        kAXRoleAttribute as CFString,
        kAXSubroleAttribute as CFString,
        kAXTitleAttribute as CFString,
        kAXDescriptionAttribute as CFString,
        kAXPlaceholderValueAttribute as CFString,
        kAXValueAttribute as CFString,
        kAXEnabledAttribute as CFString
    ] as CFArray

    private static let frameBatchAttrs: CFArray = [
        kAXPositionAttribute as CFString,
        kAXSizeAttribute as CFString
    ] as CFArray

    private static let secureBatchAttrs: CFArray = [
        kAXRoleAttribute as CFString,
        kAXSubroleAttribute as CFString
    ] as CFArray

    private func pumpMainRunLoop() {
        var spins = 0
        while spins < 32 {
            let status = CFRunLoopRunInMode(CFRunLoopMode.defaultMode, 0, true)
            if status != .handledSource {
                break
            }
            spins += 1
        }
    }

    // Distinguish absent `allowed_apps` (fail closed on guarded ops) from an explicit
    // empty array `[]` (unrestricted mode).
    private func parseAllowedAppsPolicy(_ params: [String: Any], required: Bool = true) throws -> [String] {
        guard params.keys.contains("allowed_apps") else {
            if required {
                throw HelperError(message: "allowed_apps policy missing from request")
            }
            return []
        }
        guard let raw = params["allowed_apps"] as? [Any] else {
            throw HelperError(message: "allowed_apps must be an array of strings")
        }
        var out: [String] = []
        for item in raw {
            if let s = (item as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !s.isEmpty {
                out.append(s.lowercased())
            }
        }
        return out
    }

    private func isBlockedApp(appName: String, bundleName: String, bundleID: String) -> Bool {
        let bid = bundleID.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if !bid.isEmpty && blockedBundleIDs.contains(bid) {
            return true
        }
        let aLower = appName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let bLower = bundleName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if (!aLower.isEmpty && blockedAppNames.contains(aLower)) || (!bLower.isEmpty && blockedAppNames.contains(bLower)) {
            return true
        }
        return false
    }

    private func isAppPermitted(appName: String, bundleName: String, bundleID: String, allowedApps: [String]) -> Bool {
        if isBlockedApp(appName: appName, bundleName: bundleName, bundleID: bundleID) {
            return false
        }
        if allowedApps.isEmpty {
            return true
        }
        let aLower = appName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let bLower = bundleName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let idLower = bundleID.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        for want in allowedApps {
            if (!aLower.isEmpty && aLower == want) || (!bLower.isEmpty && bLower == want) || (!idLower.isEmpty && idLower == want) {
                return true
            }
        }
        return false
    }

    private func ensureAppPermitted(appName: String, bundleName: String, bundleID: String, allowedApps: [String]) throws {
        let label = !appName.isEmpty ? appName : (!bundleName.isEmpty ? bundleName : bundleID)
        if isBlockedApp(appName: appName, bundleName: bundleName, bundleID: bundleID) {
            throw HelperError(message: "access to sensitive system application \(label) (\(bundleID)) is blocked")
        }
        if !isAppPermitted(appName: appName, bundleName: bundleName, bundleID: bundleID, allowedApps: allowedApps) {
            throw HelperError(message: "application \(label) (\(bundleID)) is not permitted by --allow-app")
        }
    }

    func run() {
        while let line = readLine(strippingNewline: true) {
            let trimmed = line.trimmingCharacters(in: .whitespacesAndNewlines)
            if trimmed.isEmpty {
                continue
            }
            pumpMainRunLoop()
            guard let data = trimmed.data(using: .utf8),
                  let req = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
                  let op = req["op"] as? String
            else {
                emitError("invalid JSON request")
                continue
            }
            let params = (req["params"] as? [String: Any]) ?? [:]
            do {
                let result = try dispatch(op: op, params: params)
                emitOK(result)
            } catch let err as HelperError {
                emitError(err.message)
            } catch {
                emitError(error.localizedDescription)
            }
        }
    }

    struct HelperError: Error {
        let message: String
    }

    private func emitOK(_ result: Any) {
        let payload: [String: Any] = ["ok": true, "result": result]
        writeJSON(payload)
    }

    private func emitError(_ message: String) {
        let payload: [String: Any] = ["ok": false, "error": message]
        writeJSON(payload)
    }

    private func writeJSON(_ obj: [String: Any]) {
        guard let data = try? JSONSerialization.data(withJSONObject: obj, options: []),
              let str = String(data: data, encoding: .utf8)
        else {
            fputs("{\"ok\":false,\"error\":\"failed to serialize response\"}\n", stdout)
            fflush(stdout)
            return
        }
        fputs(str + "\n", stdout)
        fflush(stdout)
    }

    private func dispatch(op: String, params: [String: Any]) throws -> Any {
        switch op {
        case "status":
            return opStatus()
        case "list_windows":
            return opListWindows(params: params)
        case "inspect":
            return try opInspect(params: params)
        case "screenshot":
            return try opScreenshot(params: params)
        case "act":
            return try opAct(params: params)
        case "selftest":
            return try opSelfTest()
        default:
            throw HelperError(message: "unknown op \(op)")
        }
    }

    // MARK: - Displays & Status

    private func allDisplays() -> [DisplayDTO] {
        let screens = NSScreen.screens
        let primaryHeight = screens.first?.frame.height ?? 0
        var out: [DisplayDTO] = []
        for (idx, s) in screens.enumerated() {
            let num = (s.deviceDescription[NSDeviceDescriptionKey("NSScreenNumber")] as? NSNumber)?.uint32Value ?? UInt32(idx)
            let f = s.frame
            let cgY = primaryHeight - f.origin.y - f.height
            out.append(DisplayDTO(
                id: num,
                x: Double(f.origin.x),
                y: Double(cgY),
                width: Double(f.width),
                height: Double(f.height),
                scale: Double(s.backingScaleFactor),
                main: idx == 0
            ))
        }
        return out
    }

    private func displayScale(for rect: CGRect, displays: [DisplayDTO]) -> Double {
        let cx = Double(rect.midX)
        let cy = Double(rect.midY)
        for d in displays {
            if cx >= d.x && cx <= d.x + d.width && cy >= d.y && cy <= d.y + d.height {
                return d.scale
            }
        }
        return displays.first?.scale ?? 1.0
    }

    private func opStatus() -> [String: Any] {
        let displays = allDisplays()
        let front = NSWorkspace.shared.frontmostApplication
        var frontInfo: [String: Any] = [:]
        if let f = front {
            frontInfo = [
                "app": f.localizedName ?? "",
                "bundle_id": f.bundleIdentifier ?? "",
                "pid": Int(f.processIdentifier)
            ]
        }
        return [
            "accessibility": AXIsProcessTrusted(),
            "screen_recording": CGPreflightScreenCaptureAccess(),
            "frontmost_app": frontInfo,
            "displays": displays.map { $0.toDict() }
        ]
    }

    // MARK: - Window Discovery

    private func windowDTOFromCGInfo(_ info: [String: Any], displays: [DisplayDTO], frontPID: pid_t, appCache: inout [pid_t: NSRunningApplication], includeSmall: Bool) -> WindowDTO? {
        let layer = (info[kCGWindowLayer as String] as? Int) ?? 0
        if layer != 0 {
            return nil
        }
        guard let wid = info[kCGWindowNumber as String] as? Int,
              let pidNum = info[kCGWindowOwnerPID as String] as? Int32,
              let boundsDict = info[kCGWindowBounds as String] as? [String: Any],
              let rect = CGRect(dictionaryRepresentation: boundsDict as CFDictionary)
        else {
            return nil
        }
        if !includeSmall && (rect.width < 30 || rect.height < 30) {
            return nil
        }
        let running: NSRunningApplication?
        if let cached = appCache[pidNum] {
            running = cached
        } else {
            let r = NSRunningApplication(processIdentifier: pidNum)
            if let r { appCache[pidNum] = r }
            running = r
        }
        let ownerName = (info[kCGWindowOwnerName as String] as? String) ?? running?.localizedName ?? ""
        let bundleName = running?.bundleURL?.deletingPathExtension().lastPathComponent ?? ownerName
        let bundleID = running?.bundleIdentifier ?? ""
        let title = (info[kCGWindowName as String] as? String) ?? ""
        let onScreen = (info[kCGWindowIsOnscreen as String] as? Bool) ?? false

        return WindowDTO(
            window_id: wid,
            pid: pidNum,
            app: ownerName,
            bundle_name: bundleName,
            bundle_id: bundleID,
            title: title,
            frontmost: pidNum == frontPID,
            is_on_screen: onScreen,
            layer: layer,
            bounds: RectDTO(x: Double(rect.origin.x), y: Double(rect.origin.y), width: Double(rect.width), height: Double(rect.height)),
            display_scale: displayScale(for: rect, displays: displays)
        )
    }

    private func queryWindowByID(_ wid: Int) -> WindowDTO? {
        guard wid > 0 else { return nil }
        guard let rawList = CGWindowListCopyWindowInfo([.optionIncludingWindow], CGWindowID(wid)) as? [[String: Any]],
              let info = rawList.first
        else {
            return nil
        }
        let displays = allDisplays()
        let frontPID = NSWorkspace.shared.frontmostApplication?.processIdentifier ?? -1
        var appCache: [pid_t: NSRunningApplication] = [:]
        return windowDTOFromCGInfo(info, displays: displays, frontPID: frontPID, appCache: &appCache, includeSmall: true)
    }

    private func queryWindows(includeOffscreen: Bool, includeSmall: Bool, appFilter: String) -> [WindowDTO] {
        let opts: CGWindowListOption = includeOffscreen
            ? [.excludeDesktopElements]
            : [.optionOnScreenOnly, .excludeDesktopElements]
        guard let rawList = CGWindowListCopyWindowInfo(opts, kCGNullWindowID) as? [[String: Any]] else {
            return []
        }
        let displays = allDisplays()
        let frontPID = NSWorkspace.shared.frontmostApplication?.processIdentifier ?? -1
        let filterLower = appFilter.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()

        var appCache: [pid_t: NSRunningApplication] = [:]
        var out: [WindowDTO] = []

        for info in rawList {
            guard let dto = windowDTOFromCGInfo(info, displays: displays, frontPID: frontPID, appCache: &appCache, includeSmall: includeSmall) else {
                continue
            }
            if !filterLower.isEmpty {
                let matchName = dto.app.lowercased().contains(filterLower)
                let matchBundleName = dto.bundle_name.lowercased().contains(filterLower)
                let matchBundle = dto.bundle_id.lowercased().contains(filterLower)
                let matchTitle = dto.title.lowercased().contains(filterLower)
                if !matchName && !matchBundleName && !matchBundle && !matchTitle {
                    continue
                }
            }
            out.append(dto)
        }
        return out
    }

    private func opListWindows(params: [String: Any]) -> [String: Any] {
        let includeOffscreen = (params["include_offscreen"] as? Bool) ?? false
        let includeSmall = (params["include_small"] as? Bool) ?? false
        let appFilter = (params["app"] as? String) ?? ""
        let allowedApps = (try? parseAllowedAppsPolicy(params, required: false)) ?? []
        let windows = queryWindows(includeOffscreen: includeOffscreen, includeSmall: includeSmall, appFilter: appFilter)
            .filter { isAppPermitted(appName: $0.app, bundleName: $0.bundle_name, bundleID: $0.bundle_id, allowedApps: allowedApps) }
        return [
            "accessibility": AXIsProcessTrusted(),
            "screen_recording": CGPreflightScreenCaptureAccess(),
            "windows": windows.map { $0.toDict() }
        ]
    }

    private func resolveTargetWindow(params: [String: Any], allowedApps: [String]) throws -> WindowDTO {
        if let wid = intParam(params["window_id"]), wid > 0 {
            if let found = queryWindowByID(wid) {
                try ensureAppPermitted(appName: found.app, bundleName: found.bundle_name, bundleID: found.bundle_id, allowedApps: allowedApps)
                return found
            }
            let all = queryWindows(includeOffscreen: true, includeSmall: true, appFilter: "")
            if let found = all.first(where: { $0.window_id == wid }) {
                try ensureAppPermitted(appName: found.app, bundleName: found.bundle_name, bundleID: found.bundle_id, allowedApps: allowedApps)
                return found
            }
            throw HelperError(message: "window_id \(wid) not found (window may have closed or rebuilt; call ui_list_windows to refresh)")
        }

        let all = queryWindows(includeOffscreen: true, includeSmall: false, appFilter: "")
        if let pid = intParam(params["pid"]), pid > 0 {
            if let found = all.first(where: { $0.pid == Int32(pid) && $0.is_on_screen }) ?? all.first(where: { $0.pid == Int32(pid) }) {
                try ensureAppPermitted(appName: found.app, bundleName: found.bundle_name, bundleID: found.bundle_id, allowedApps: allowedApps)
                return found
            }
            throw HelperError(message: "no visible window found for pid \(pid)")
        }
        if let app = (params["app"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !app.isEmpty {
            let lower = app.lowercased()
            let exact = all.filter { $0.app.lowercased() == lower || $0.bundle_name.lowercased() == lower || $0.bundle_id.lowercased() == lower }
            if let w = exact.first(where: { $0.is_on_screen }) ?? exact.first {
                try ensureAppPermitted(appName: w.app, bundleName: w.bundle_name, bundleID: w.bundle_id, allowedApps: allowedApps)
                return w
            }
            let partial = all.filter { $0.app.lowercased().contains(lower) || $0.bundle_name.lowercased().contains(lower) || $0.bundle_id.lowercased().contains(lower) }
            if let w = partial.first(where: { $0.is_on_screen }) ?? partial.first {
                try ensureAppPermitted(appName: w.app, bundleName: w.bundle_name, bundleID: w.bundle_id, allowedApps: allowedApps)
                return w
            }
            throw HelperError(message: "no window found matching app \(app)")
        }
        let permitted = all.filter {
            isAppPermitted(appName: $0.app, bundleName: $0.bundle_name, bundleID: $0.bundle_id, allowedApps: allowedApps)
        }
        if let front = permitted.first(where: { $0.frontmost && $0.is_on_screen }) ?? permitted.first(where: { $0.is_on_screen }) {
            return front
        }
        if let blockedFront = all.first(where: { $0.frontmost && $0.is_on_screen }) ?? all.first(where: { $0.is_on_screen }) {
            try ensureAppPermitted(appName: blockedFront.app, bundleName: blockedFront.bundle_name, bundleID: blockedFront.bundle_id, allowedApps: allowedApps)
        }
        throw HelperError(message: "no visible desktop windows found")
    }

    // MARK: - Accessibility Tree Inspection

    private func requireAccessibility() throws {
        if !AXIsProcessTrusted() {
            throw HelperError(message: "macOS Accessibility permission is required; grant access to your terminal/host app in System Settings -> Privacy & Security -> Accessibility")
        }
    }

    // Always attach an explicit Mach messaging timeout so a hung app cannot stall the helper.
    private func makeAppAXElement(_ pid: pid_t, timeout: Float = 2.0) -> AXUIElement {
        let appEl = AXUIElementCreateApplication(pid)
        AXUIElementSetMessagingTimeout(appEl, timeout)
        return appEl
    }

    private func appInstanceKey(for pid: pid_t) -> AppInstanceKey {
        let launchSec = NSRunningApplication(processIdentifier: pid)?.launchDate?.timeIntervalSinceReferenceDate ?? 0
        return AppInstanceKey(pid: pid, launchTime: Int64((launchSec * 1000.0).rounded()))
    }

    @discardableResult
    private func unlockWebAccessibility(appElement: AXUIElement, pid: pid_t) -> Bool {
        let key = appInstanceKey(for: pid)
        if let cached = unlockedApps[key] {
            if cached {
                _ = AXUIElementSetAttributeValue(appElement, "AXManualAccessibility" as CFString, kCFBooleanTrue)
                _ = AXUIElementSetAttributeValue(appElement, "AXEnhancedUserInterface" as CFString, kCFBooleanTrue)
            }
            return cached
        }
        let errManual = AXUIElementSetAttributeValue(appElement, "AXManualAccessibility" as CFString, kCFBooleanTrue)
        let errEnhanced = AXUIElementSetAttributeValue(appElement, "AXEnhancedUserInterface" as CFString, kCFBooleanTrue)
        let supported = (errManual == .success || errEnhanced == .success)
        if unlockedApps.count >= 64 {
            let alivePIDs = Set(NSWorkspace.shared.runningApplications.map { $0.processIdentifier })
            unlockedApps = unlockedApps.filter { alivePIDs.contains($0.key.pid) }
        }
        unlockedApps[key] = supported
        if supported {
            // Give Chromium/Electron renderers a brief moment on first unlock to materialize AXWebArea.
            usleep(90_000)
        }
        return supported
    }

    private func asAXElement(_ val: CFTypeRef?) -> AXUIElement? {
        guard let val, CFGetTypeID(val) == AXUIElementGetTypeID() else {
            return nil
        }
        return (val as! AXUIElement)
    }

    private func isAXErrorSentinel(_ val: Any) -> Bool {
        let cf = val as CFTypeRef
        guard CFGetTypeID(cf) == AXValueGetTypeID() else { return false }
        return AXValueGetType(cf as! AXValue) == .axError
    }

    private func cfToString(_ val: Any?) -> String? {
        guard let val, !isAXErrorSentinel(val) else { return nil }
        if let s = val as? String { return s }
        if let n = val as? NSNumber { return n.stringValue }
        return nil
    }

    private func cfToBool(_ val: Any?) -> Bool? {
        guard let val, !isAXErrorSentinel(val) else { return nil }
        if let b = val as? Bool { return b }
        if let n = val as? NSNumber { return n.boolValue }
        return nil
    }

    private func cfToCGPoint(_ val: Any?) -> CGPoint? {
        guard let val, !isAXErrorSentinel(val) else { return nil }
        let cf = val as CFTypeRef
        guard CFGetTypeID(cf) == AXValueGetTypeID() else { return nil }
        var pt = CGPoint.zero
        return AXValueGetValue(cf as! AXValue, .cgPoint, &pt) ? pt : nil
    }

    private func cfToCGSize(_ val: Any?) -> CGSize? {
        guard let val, !isAXErrorSentinel(val) else { return nil }
        let cf = val as CFTypeRef
        guard CFGetTypeID(cf) == AXValueGetTypeID() else { return nil }
        var sz = CGSize.zero
        return AXValueGetValue(cf as! AXValue, .cgSize, &sz) ? sz : nil
    }

    private func axCopyMultiple(_ el: AXUIElement, _ attrs: CFArray) -> [Any]? {
        var rawValues: CFArray?
        let status = AXUIElementCopyMultipleAttributeValues(el, attrs, AXCopyMultipleAttributeOptions(rawValue: 0), &rawValues)
        guard status == .success, let arr = rawValues as? [Any] else {
            return nil
        }
        return arr
    }

    private func axURL(_ el: AXUIElement, _ attr: String) -> URL? {
        var raw: CFTypeRef?
        guard AXUIElementCopyAttributeValue(el, attr as CFString, &raw) == .success, let val = raw else {
            return nil
        }
        if let url = val as? URL {
            return url
        }
        if let s = val as? String {
            if let u = URL(string: s), u.scheme != nil {
                return u
            }
            return URL(fileURLWithPath: s)
        }
        return nil
    }

    private func axString(_ el: AXUIElement, _ attr: String) -> String? {
        var raw: CFTypeRef?
        guard AXUIElementCopyAttributeValue(el, attr as CFString, &raw) == .success, let val = raw else {
            return nil
        }
        return cfToString(val)
    }

    private func axBool(_ el: AXUIElement, _ attr: String) -> Bool? {
        var raw: CFTypeRef?
        guard AXUIElementCopyAttributeValue(el, attr as CFString, &raw) == .success, let val = raw else {
            return nil
        }
        return cfToBool(val)
    }

    private func axInt(_ el: AXUIElement, _ attr: String) -> Int? {
        var raw: CFTypeRef?
        guard AXUIElementCopyAttributeValue(el, attr as CFString, &raw) == .success, let val = raw else {
            return nil
        }
        if let i = val as? Int { return i }
        if let n = val as? NSNumber { return n.intValue }
        return nil
    }

    private func axPoint(_ el: AXUIElement, _ attr: String) -> CGPoint? {
        var raw: CFTypeRef?
        guard AXUIElementCopyAttributeValue(el, attr as CFString, &raw) == .success, let val = raw else {
            return nil
        }
        return cfToCGPoint(val)
    }

    private func axSize(_ el: AXUIElement, _ attr: String) -> CGSize? {
        var raw: CFTypeRef?
        guard AXUIElementCopyAttributeValue(el, attr as CFString, &raw) == .success, let val = raw else {
            return nil
        }
        return cfToCGSize(val)
    }

    private func axFrame(_ el: AXUIElement) -> CGRect? {
        if let vals = axCopyMultiple(el, CUAHelper.frameBatchAttrs), vals.count == 2 {
            if let pt = cfToCGPoint(vals[0]), let sz = cfToCGSize(vals[1]), sz.width > 0, sz.height > 0 {
                return CGRect(origin: pt, size: sz)
            }
            return nil
        }
        guard let pt = axPoint(el, kAXPositionAttribute),
              let sz = axSize(el, kAXSizeAttribute),
              sz.width > 0, sz.height > 0
        else {
            return nil
        }
        return CGRect(origin: pt, size: sz)
    }

    private func isSecureAXElement(_ el: AXUIElement) -> Bool {
        if let vals = axCopyMultiple(el, CUAHelper.secureBatchAttrs), vals.count == 2 {
            let role = cfToString(vals[0]) ?? ""
            let subrole = cfToString(vals[1]) ?? ""
            return role == "AXSecureTextField" || subrole == "AXSecureTextField"
        }
        let role = axString(el, kAXRoleAttribute) ?? ""
        let subrole = axString(el, kAXSubroleAttribute) ?? ""
        return role == "AXSecureTextField" || subrole == "AXSecureTextField"
    }

    private func axActions(_ el: AXUIElement) -> [String] {
        var names: CFArray?
        guard AXUIElementCopyActionNames(el, &names) == .success, let list = names as? [String] else {
            return []
        }
        return list.filter { usefulActions.contains($0) }
    }

    private func axIsSettable(_ el: AXUIElement, _ attr: String) -> Bool {
        var settable: DarwinBoolean = false
        return AXUIElementIsAttributeSettable(el, attr as CFString, &settable) == .success && settable.boolValue
    }

    private func axChildren(_ el: AXUIElement, role: String) -> [AXUIElement] {
        if leafRoles.contains(role) {
            return []
        }
        if role == "AXTable" || role == "AXOutline" || role == "AXList" {
            var vis: CFTypeRef?
            if AXUIElementCopyAttributeValue(el, kAXVisibleChildrenAttribute as CFString, &vis) == .success,
               let arr = vis as? [AXUIElement], !arr.isEmpty
            {
                return arr
            }
        }
        var raw: CFTypeRef?
        if AXUIElementCopyAttributeValue(el, kAXChildrenAttribute as CFString, &raw) == .success,
           let arr = raw as? [AXUIElement]
        {
            return arr
        }
        return []
    }

    private func findAXWindow(for win: WindowDTO) -> AXUIElement? {
        let appEl = makeAppAXElement(win.pid)
        unlockWebAccessibility(appElement: appEl, pid: win.pid)

        var rawWins: CFTypeRef?
        let targetRect = CGRect(x: win.bounds.x, y: win.bounds.y, width: win.bounds.width, height: win.bounds.height)
        if AXUIElementCopyAttributeValue(appEl, kAXWindowsAttribute as CFString, &rawWins) == .success,
           let axWins = rawWins as? [AXUIElement], !axWins.isEmpty
        {
            var best: AXUIElement?
            var bestScore = Double.greatestFiniteMagnitude
            for candidate in axWins {
                AXUIElementSetMessagingTimeout(candidate, 1.5)
                if let frame = axFrame(candidate) {
                    let dist = abs(frame.origin.x - targetRect.origin.x)
                        + abs(frame.origin.y - targetRect.origin.y)
                        + abs(frame.width - targetRect.width)
                        + abs(frame.height - targetRect.height)
                    var score = Double(dist)
                    if !win.title.isEmpty, axString(candidate, kAXTitleAttribute) == win.title {
                        score -= 10.0
                    }
                    if score < bestScore {
                        bestScore = score
                        best = candidate
                    }
                }
            }
            if let best, bestScore < 40.0 {
                return best
            }
            if !win.title.isEmpty, let byTitle = axWins.first(where: { axString($0, kAXTitleAttribute) == win.title }) {
                return byTitle
            }
            return axWins.first
        }

        var focused: CFTypeRef?
        if AXUIElementCopyAttributeValue(appEl, kAXFocusedWindowAttribute as CFString, &focused) == .success,
           let fEl = asAXElement(focused)
        {
            AXUIElementSetMessagingTimeout(fEl, 1.5)
            return fEl
        }
        var mainWin: CFTypeRef?
        if AXUIElementCopyAttributeValue(appEl, kAXMainWindowAttribute as CFString, &mainWin) == .success,
           let mEl = asAXElement(mainWin)
        {
            AXUIElementSetMessagingTimeout(mEl, 1.5)
            return mEl
        }
        return nil
    }

    private func truncateText(_ s: String?, limit: Int = 180) -> String? {
        guard let s else { return nil }
        let clean = s.trimmingCharacters(in: .whitespacesAndNewlines)
        if clean.isEmpty { return nil }
        if clean.count <= limit { return clean }
        return String(clean.prefix(limit)) + "..."
    }

    private func shouldKeepNode(
        role: String,
        subrole: String?,
        title: String?,
        desc: String?,
        val: String?,
        placeholder: String?,
        editable: Bool,
        actions: [String],
        interactiveOnly: Bool,
        parentLabel: String?,
        query: String
    ) -> Bool {
        let primaryLabel = title ?? desc ?? val
        let hasLabel = (primaryLabel != nil || placeholder != nil)
        let hasPrimaryAction = actions.contains { primaryClickActions.contains($0) }
        let isContainer = containerRoles.contains(role)

        let isInteractive: Bool
        if isContainer {
            isInteractive = (editable || hasPrimaryAction) && hasLabel
        } else {
            isInteractive = interactiveRoles.contains(role) || editable || hasPrimaryAction
        }
        let isInformative = informativeRoles.contains(role) && hasLabel

        var keep = isInteractive || (!interactiveOnly && isInformative)
        if keep && role == "AXStaticText" && !editable && parentLabel != nil && primaryLabel == parentLabel {
            keep = false
        }
        if keep && !hasLabel && !editable && (role == "AXButton" || role == "AXCell" || role == "AXRow" || role == "AXOutlineRow") && actions.isEmpty {
            keep = false
        }
        if keep && !query.isEmpty {
            let hay = [role, subrole ?? "", title ?? "", desc ?? "", val ?? "", placeholder ?? ""]
                .joined(separator: " ")
                .lowercased()
            if !hay.contains(query) {
                keep = false
            }
        }
        return keep
    }

    private func normalizeRoleRoot(roleRoot: String, webOnly: Bool) -> String? {
        let trimmed = roleRoot.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmed.isEmpty {
            switch trimmed.lowercased() {
            case "web", "webarea", "axwebarea", "document":
                return "AXWebArea"
            default:
                return trimmed
            }
        }
        return webOnly ? "AXWebArea" : nil
    }

    private func findDescendantByRole(_ root: AXUIElement, role targetRole: String, maxDepth: Int = 24, maxVisited: Int = 6000) -> AXUIElement? {
        let want = targetRole.lowercased()
        var queue: [(AXUIElement, Int)] = [(root, 0)]
        var idx = 0
        var visited = 0
        var bestEl: AXUIElement?
        var bestArea: Double = 0
        var fallbackEl: AXUIElement?
        while idx < queue.count && visited < maxVisited {
            let (el, depth) = queue[idx]
            idx += 1
            visited += 1
            let role = axString(el, kAXRoleAttribute) ?? ""
            if !role.isEmpty && role.lowercased() == want {
                if let frame = axFrame(el), frame.width > 50, frame.height > 50 {
                    let area = Double(frame.width * frame.height)
                    if area > bestArea {
                        bestArea = area
                        bestEl = el
                    }
                } else if fallbackEl == nil {
                    fallbackEl = el
                }
                continue
            }
            if depth >= maxDepth { continue }
            for child in axChildren(el, role: role) {
                queue.append((child, depth + 1))
            }
        }
        return bestEl ?? fallbackEl
    }

    private func findDescendantBySubrole(_ root: AXUIElement, subrole: String, maxDepth: Int = 14) -> AXUIElement? {
        var queue: [(AXUIElement, Int)] = [(root, 0)]
        var idx = 0
        var visited = 0
        while idx < queue.count && visited < 4000 {
            let (el, depth) = queue[idx]
            idx += 1
            visited += 1
            if let sr = axString(el, kAXSubroleAttribute), sr == subrole {
                if let frame = axFrame(el), frame.width > 50, frame.height > 50 {
                    return el
                }
            }
            if depth >= maxDepth { continue }
            let role = axString(el, kAXRoleAttribute) ?? ""
            for child in axChildren(el, role: role) {
                queue.append((child, depth + 1))
            }
        }
        return nil
    }

    private func nextSnapshotID(recordSnapshot: Bool) -> Int {
        recordSnapshot ? (snapshotSeq + 1) : snapshotSeq
    }

    private func commitSnapshot(snapID: Int, snapMap: [String: RefEntry], recordSnapshot: Bool, preserveLatestRefs: Bool) -> Int {
        guard recordSnapshot else {
            return snapshotSeq
        }
        snapshotSeq = snapID
        var fullMap: [String: RefEntry] = [:]
        for (bareKey, entry) in snapMap {
            fullMap[bareKey] = entry
            fullMap[entry.qualifiedRef] = entry
        }
        // Retain the last 5 snapshots so recently issued desktop & mobile refs remain valid.
        snapshotRefs[snapID] = fullMap
        for oldID in snapshotRefs.keys where oldID < snapID - 4 {
            snapshotRefs.removeValue(forKey: oldID)
        }
        if !preserveLatestRefs {
            latestRefs = fullMap
        }
        return snapID
    }

    private func opInspect(params: [String: Any]) throws -> [String: Any] {
        try requireAccessibility()
        let allowedApps = try parseAllowedAppsPolicy(params)
        let scope = ((params["scope"] as? String) ?? "window").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if scope == "dock" {
            return try opInspectDock(params: params, allowedApps: allowedApps)
        }
        if scope == "menubar" {
            return try opInspectMenubar(params: params, allowedApps: allowedApps)
        }
        let win = try resolveTargetWindow(params: params, allowedApps: allowedApps)
        return try inspectWindow(win, params: params)
    }

    private func inspectWindow(_ win: WindowDTO, params: [String: Any]) throws -> [String: Any] {
        guard let axWin = findAXWindow(for: win) else {
            throw HelperError(message: "could not access Accessibility tree for \(win.app) (window_id=\(win.window_id)); window may have closed/rebuilt or app has not exposed Accessibility yet; call ui_list_windows to refresh")
        }

        let maxDepth = min(max(intParam(params["max_depth"]) ?? 14, 1), 30)
        let maxNodes = min(max(intParam(params["max_nodes"]) ?? 200, 1), 1000)
        let maxTextLength = min(max(intParam(params["max_text_length"]) ?? 180, 40), 4000)
        let interactiveOnly = (params["interactive_only"] as? Bool) ?? false
        let includeMenus = (params["include_menus"] as? Bool) ?? false
        let recordSnapshot = (params["record_snapshot"] as? Bool) ?? true
        let preserveLatestRefs = (params["preserve_latest_refs"] as? Bool) ?? false
        let query = ((params["query"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let subroleRoot = ((params["subrole_root"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let roleRootRaw = ((params["role_root"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let webOnly = (params["web_only"] as? Bool) ?? false
        let targetRoleRoot = subroleRoot.isEmpty ? normalizeRoleRoot(roleRoot: roleRootRaw, webOnly: webOnly) : nil
        let isWebRoot = (targetRoleRoot == "AXWebArea")
        let defaultVisited = (isWebRoot || maxNodes > 500) ? 12000 : 6000
        let maxVisited = min(max(intParam(params["max_visited"]) ?? defaultVisited, 100), 20000)
        let maxRawDepth = isWebRoot ? min(max(maxDepth * 4, 36), 96) : min(max(maxDepth * 3, 24), 64)

        let winRect = CGRect(x: win.bounds.x, y: win.bounds.y, width: win.bounds.width, height: win.bounds.height)
        var walkRoot: AXUIElement = axWin
        var originRect = winRect
        var subroleRootFound: Bool?
        var roleRootFound: Bool?
        var roleRootBounds: CGRect?
        var webURL: String?
        var webTitle: String?
        if !subroleRoot.isEmpty {
            if let found = findDescendantBySubrole(axWin, subrole: subroleRoot) {
                walkRoot = found
                if let f = axFrame(found) {
                    originRect = f
                }
                subroleRootFound = true
            } else {
                subroleRootFound = false
            }
        } else if let rr = targetRoleRoot {
            var found = findDescendantByRole(axWin, role: rr)
            if found == nil && rr == "AXWebArea" {
                usleep(120_000)
                found = findDescendantByRole(axWin, role: rr)
            }
            if let el = found {
                walkRoot = el
                roleRootFound = true
                roleRootBounds = axFrame(el)
                if rr == "AXWebArea" {
                    webURL = axURL(el, "AXURL")?.absoluteString
                    webTitle = truncateText(axString(el, kAXTitleAttribute), limit: maxTextLength)
                }
            } else {
                roleRootFound = false
            }
        }

        let snapID = nextSnapshotID(recordSnapshot: recordSnapshot)
        var snapMap: [String: RefEntry] = [:]
        var nodes: [UINodeDTO] = []
        var refCounter = 0
        var visited = 0
        var truncated = false

        func walk(_ el: AXUIElement, semanticDepth: Int, rawDepth: Int, parentLabel: String?) {
            if semanticDepth > maxDepth || rawDepth > maxRawDepth || nodes.count >= maxNodes || visited >= maxVisited {
                if nodes.count >= maxNodes || visited >= maxVisited {
                    truncated = true
                }
                return
            }
            visited += 1

            let role: String
            let subrole: String?
            let title: String?
            let desc: String?
            let placeholder: String?
            let rawVal: String?
            let enabled: Bool

            if let batch = axCopyMultiple(el, CUAHelper.nodeBatchAttrs), batch.count == 7 {
                role = cfToString(batch[0]) ?? ""
                subrole = cfToString(batch[1])
                title = truncateText(cfToString(batch[2]), limit: maxTextLength)
                desc = truncateText(cfToString(batch[3]), limit: maxTextLength)
                placeholder = truncateText(cfToString(batch[4]), limit: maxTextLength)
                rawVal = cfToString(batch[5])
                enabled = cfToBool(batch[6]) ?? true
            } else {
                role = axString(el, kAXRoleAttribute) ?? ""
                subrole = axString(el, kAXSubroleAttribute)
                title = truncateText(axString(el, kAXTitleAttribute), limit: maxTextLength)
                desc = truncateText(axString(el, kAXDescriptionAttribute), limit: maxTextLength)
                placeholder = truncateText(axString(el, kAXPlaceholderValueAttribute), limit: maxTextLength)
                rawVal = axString(el, kAXValueAttribute)
                enabled = axBool(el, kAXEnabledAttribute) ?? true
            }

            // Skip embedded menu bars during window traversal unless explicitly requested.
            if !includeMenus && role == "AXMenuBar" {
                return
            }

            let isSecure = (role == "AXSecureTextField" || subrole == "AXSecureTextField")
            let val: String? = isSecure ? "[REDACTED]" : truncateText(rawVal, limit: maxTextLength)
            let actions = nonEditableRoles.contains(role) ? [] : axActions(el)
            let editable = !isSecure && !nonEditableRoles.contains(role) && axIsSettable(el, kAXValueAttribute)

            let primaryLabel = title ?? desc ?? val
            var keep = shouldKeepNode(
                role: role,
                subrole: subrole,
                title: title,
                desc: desc,
                val: val,
                placeholder: placeholder,
                editable: editable,
                actions: actions,
                interactiveOnly: interactiveOnly,
                parentLabel: parentLabel,
                query: query
            )

            // Defer frame, focused, and selected Mach IPCs strictly to kept nodes.
            let frame = keep ? axFrame(el) : nil
            if keep, let f = frame, (f.width < 1 || f.height < 1) && (primaryLabel == nil && placeholder == nil) {
                keep = false
            }

            if keep {
                let focused = axBool(el, kAXFocusedAttribute) ?? false
                let selected = axBool(el, kAXSelectedAttribute)
                var box: [Double]?
                if let f = frame {
                    let rx = round1(Double(f.origin.x - originRect.origin.x))
                    let ry = round1(Double(f.origin.y - originRect.origin.y))
                    box = [rx, ry, round1(Double(f.width)), round1(Double(f.height))]
                }
                refCounter += 1
                let bareRef = "e\(refCounter)"
                let qualRef = recordSnapshot ? "s\(snapID):\(bareRef)" : bareRef
                let entry = RefEntry(
                    snapshotID: snapID,
                    qualifiedRef: qualRef,
                    element: el,
                    pid: win.pid,
                    appName: win.app,
                    bundleName: win.bundle_name,
                    bundleID: win.bundle_id,
                    windowID: win.window_id,
                    windowBounds: winRect,
                    secure: isSecure
                )
                snapMap[bareRef] = entry

                nodes.append(UINodeDTO(
                    ref: qualRef,
                    role: role,
                    subrole: subrole,
                    title: title,
                    description: desc != title ? desc : nil,
                    value: val != title ? val : nil,
                    placeholder: placeholder,
                    disabled: enabled ? nil : true,
                    focused: focused ? true : nil,
                    selected: selected == true ? true : nil,
                    editable: editable ? true : nil,
                    secure: isSecure ? true : nil,
                    actions: actions.isEmpty ? nil : actions,
                    box: box,
                    depth: semanticDepth
                ))
            }

            if nodes.count >= maxNodes || visited >= maxVisited {
                if nodes.count >= maxNodes || visited >= maxVisited {
                    truncated = true
                }
                return
            }

            let nextSemantic = keep ? semanticDepth + 1 : semanticDepth
            let nextParentLabel = keep ? primaryLabel : parentLabel
            let children = axChildren(el, role: role)
            for child in children {
                if nodes.count >= maxNodes || visited >= maxVisited {
                    truncated = true
                    break
                }
                walk(child, semanticDepth: nextSemantic, rawDepth: rawDepth + 1, parentLabel: nextParentLabel)
            }
        }

        if subroleRootFound != false && roleRootFound != false {
            walk(walkRoot, semanticDepth: 0, rawDepth: 0, parentLabel: nil)
        }

        let committedSnapID = commitSnapshot(snapID: snapID, snapMap: snapMap, recordSnapshot: recordSnapshot, preserveLatestRefs: preserveLatestRefs)

        var result: [String: Any] = [
            "snapshot": committedSnapID,
            "window": win.toDict(),
            "node_count": nodes.count,
            "truncated": truncated,
            "nodes": nodes.map { $0.toDict() }
        ]
        if let found = subroleRootFound {
            result["subrole_root_found"] = found
            if found {
                result["root_bounds"] = RectDTO(
                    x: round1(Double(originRect.origin.x)),
                    y: round1(Double(originRect.origin.y)),
                    width: round1(Double(originRect.width)),
                    height: round1(Double(originRect.height))
                ).toDict()
            }
        }
        if let rr = targetRoleRoot {
            result["role_root"] = rr
            result["role_root_found"] = roleRootFound ?? false
            if let f = roleRootBounds {
                result["root_bounds"] = RectDTO(
                    x: round1(Double(f.origin.x)),
                    y: round1(Double(f.origin.y)),
                    width: round1(Double(f.width)),
                    height: round1(Double(f.height))
                ).toDict()
            }
            if let u = webURL, !u.isEmpty {
                result["web_url"] = u
            }
            if let t = webTitle, !t.isEmpty {
                result["web_title"] = t
            }
        }

        if roleRootFound == false, let rr = targetRoleRoot {
            result["hint"] = "role_root '\(rr)' not found in window; window may not contain a web view or Accessibility tree is still loading -- omit web_only/role_root to inspect the full window"
        } else if nodes.isEmpty && query.isEmpty {
            let webSupported = unlockedApps[appInstanceKey(for: win.pid)] ?? false
            result["hint"] = webSupported
                ? "window exposed 0 Accessibility nodes; content may be custom-drawn -- use ui_screenshot and ui_act (background click for native controls or background=false for custom-drawn canvas; focus and cursor are restored automatically)"
                : "window exposed 0 Accessibility nodes (AXManualAccessibility/AXEnhancedUserInterface unsupported); content appears custom-drawn -- use ui_screenshot and ui_act (background click for native controls or background=false for custom-drawn canvas; focus and cursor are restored automatically)"
        }

        if includeMenus {
            result["menus"] = collectTopMenus(pid: win.pid)
        }
        return result
    }

    private func collectTopMenus(pid: pid_t) -> [[String: Any]] {
        let appEl = makeAppAXElement(pid)
        var rawBar: CFTypeRef?
        guard AXUIElementCopyAttributeValue(appEl, kAXMenuBarAttribute as CFString, &rawBar) == .success,
              let barEl = asAXElement(rawBar)
        else {
            return []
        }
        var out: [[String: Any]] = []
        for item in axChildren(barEl, role: "AXMenuBar") {
            guard let title = truncateText(axString(item, kAXTitleAttribute)), title != "Apple" else {
                continue
            }
            var subTitles: [String] = []
            for subMenu in axChildren(item, role: "AXMenuBarItem") {
                for menuItem in axChildren(subMenu, role: "AXMenu") {
                    if let sub = truncateText(axString(menuItem, kAXTitleAttribute)) {
                        subTitles.append(sub)
                    }
                    if subTitles.count >= 40 { break }
                }
            }
            out.append(["menu": title, "items": subTitles])
        }
        return out
    }

    private func opInspectDock(params: [String: Any], allowedApps: [String]) throws -> [String: Any] {
        guard let dockApp = NSRunningApplication.runningApplications(withBundleIdentifier: "com.apple.dock").first else {
            throw HelperError(message: "macOS Dock process not found")
        }
        let recordSnapshot = (params["record_snapshot"] as? Bool) ?? true
        let preserveLatestRefs = (params["preserve_latest_refs"] as? Bool) ?? false
        let query = ((params["query"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let maxNodes = min(max(intParam(params["max_nodes"]) ?? 100, 10), 250)
        let appEl = makeAppAXElement(dockApp.processIdentifier)

        let snapID = nextSnapshotID(recordSnapshot: recordSnapshot)
        var snapMap: [String: RefEntry] = [:]
        var nodes: [[String: Any]] = []
        var refCounter = 0

        for child in axChildren(appEl, role: "AXApplication") {
            let role = axString(child, kAXRoleAttribute) ?? ""
            guard role == "AXList" else { continue }
            for item in axChildren(child, role: "AXList") {
                if nodes.count >= maxNodes { break }
                let itemRole = axString(item, kAXRoleAttribute) ?? "AXDockItem"
                let subrole = axString(item, kAXSubroleAttribute)
                let title = truncateText(axString(item, kAXTitleAttribute))
                let desc = truncateText(axString(item, kAXDescriptionAttribute))
                let status = truncateText(axString(item, "AXStatusLabel"))

                var itemAppName = title ?? desc ?? ""
                var itemBundleName = ""
                var itemBundleID = ""
                if let itemURL = axURL(item, "AXURL") {
                    itemBundleName = itemURL.deletingPathExtension().lastPathComponent
                    if let bundle = Bundle(url: itemURL) {
                        itemBundleID = bundle.bundleIdentifier ?? ""
                        if itemAppName.isEmpty {
                            itemAppName = (bundle.object(forInfoDictionaryKey: "CFBundleDisplayName") as? String)
                                ?? (bundle.object(forInfoDictionaryKey: "CFBundleName") as? String)
                                ?? itemBundleName
                        }
                    }
                }
                if itemBundleID.isEmpty && !itemAppName.isEmpty {
                    let targetLower = itemAppName.lowercased()
                    if let running = NSWorkspace.shared.runningApplications.first(where: {
                        ($0.localizedName ?? "").lowercased() == targetLower
                            || ($0.bundleURL?.deletingPathExtension().lastPathComponent ?? "").lowercased() == targetLower
                    }) {
                        itemBundleID = running.bundleIdentifier ?? ""
                        if itemBundleName.isEmpty {
                            itemBundleName = running.bundleURL?.deletingPathExtension().lastPathComponent ?? ""
                        }
                    }
                }
                if !isAppPermitted(appName: itemAppName, bundleName: itemBundleName, bundleID: itemBundleID, allowedApps: allowedApps) {
                    continue
                }

                if !query.isEmpty {
                    let hay = [itemRole, subrole ?? "", title ?? "", desc ?? "", status ?? "", itemBundleName, itemBundleID].joined(separator: " ").lowercased()
                    if !hay.contains(query) { continue }
                }
                var box: [Double]?
                if let f = axFrame(item) {
                    box = [round1(Double(f.origin.x)), round1(Double(f.origin.y)), round1(Double(f.width)), round1(Double(f.height))]
                }
                let actions = axActions(item)
                refCounter += 1
                let bareRef = "e\(refCounter)"
                let qualRef = recordSnapshot ? "s\(snapID):\(bareRef)" : bareRef
                let entry = RefEntry(
                    snapshotID: snapID,
                    qualifiedRef: qualRef,
                    element: item,
                    pid: dockApp.processIdentifier,
                    appName: itemAppName.isEmpty ? "Dock" : itemAppName,
                    bundleName: itemBundleName.isEmpty ? "Dock" : itemBundleName,
                    bundleID: itemBundleID.isEmpty ? "com.apple.dock" : itemBundleID,
                    windowID: 0,
                    windowBounds: .zero,
                    secure: false
                )
                snapMap[bareRef] = entry
                var dto = UINodeDTO(
                    ref: qualRef,
                    role: itemRole,
                    subrole: subrole,
                    title: title,
                    description: desc != title ? desc : nil,
                    value: status,
                    placeholder: nil,
                    disabled: nil,
                    focused: nil,
                    selected: nil,
                    editable: nil,
                    secure: nil,
                    actions: actions.isEmpty ? ["AXPress"] : actions,
                    box: box,
                    depth: 0
                ).toDict()
                if !itemAppName.isEmpty { dto["app"] = itemAppName }
                if !itemBundleName.isEmpty { dto["bundle_name"] = itemBundleName }
                if !itemBundleID.isEmpty { dto["bundle_id"] = itemBundleID }
                nodes.append(dto)
            }
        }
        let committedSnapID = commitSnapshot(snapID: snapID, snapMap: snapMap, recordSnapshot: recordSnapshot, preserveLatestRefs: preserveLatestRefs)
        return [
            "snapshot": committedSnapID,
            "scope": "dock",
            "node_count": nodes.count,
            "truncated": false,
            "nodes": nodes
        ]
    }

    private func opInspectMenubar(params: [String: Any], allowedApps: [String]) throws -> [String: Any] {
        let recordSnapshot = (params["record_snapshot"] as? Bool) ?? true
        let preserveLatestRefs = (params["preserve_latest_refs"] as? Bool) ?? false
        let query = ((params["query"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let appFilter = ((params["app"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let maxNodes = min(max(intParam(params["max_nodes"]) ?? 100, 10), 250)

        let snapID = nextSnapshotID(recordSnapshot: recordSnapshot)
        var snapMap: [String: RefEntry] = [:]
        var nodes: [[String: Any]] = []
        var refCounter = 0

        let candidates = NSWorkspace.shared.runningApplications.filter { running in
            if running.activationPolicy == .prohibited { return false }
            let appName = running.localizedName ?? ""
            let bundleName = running.bundleURL?.deletingPathExtension().lastPathComponent ?? appName
            let bid = running.bundleIdentifier ?? ""
            if !isAppPermitted(appName: appName, bundleName: bundleName, bundleID: bid, allowedApps: allowedApps) {
                return false
            }
            if !appFilter.isEmpty {
                let bidLower = bid.lowercased()
                if !appName.lowercased().contains(appFilter) && !bundleName.lowercased().contains(appFilter) && !bidLower.contains(appFilter) {
                    return false
                }
            }
            return true
        }

        // Probe AXExtrasMenuBar concurrently with tight per-app IPC timeouts,
        // preserving candidate order for deterministic ref numbering.
        let foundBarsBox = LockedBox<[(Int, NSRunningApplication, AXUIElement)]>([])
        DispatchQueue.concurrentPerform(iterations: candidates.count) { idx in
            let running = candidates[idx]
            let appEl = makeAppAXElement(running.processIdentifier, timeout: 0.15)
            var extrasRef: CFTypeRef?
            if AXUIElementCopyAttributeValue(appEl, "AXExtrasMenuBar" as CFString, &extrasRef) == .success,
               let barEl = asAXElement(extrasRef)
            {
                foundBarsBox.withLock { $0.append((idx, running, barEl)) }
            }
        }
        let foundBars = foundBarsBox.get().sorted { $0.0 < $1.0 }

        for (_, running, barEl) in foundBars {
            if nodes.count >= maxNodes { break }
            AXUIElementSetMessagingTimeout(barEl, 0.15)
            let appName = running.localizedName ?? ""
            let bundleName = running.bundleURL?.deletingPathExtension().lastPathComponent ?? appName
            let bid = running.bundleIdentifier ?? ""
            let bidLower = bid.lowercased()
            for item in axChildren(barEl, role: "AXMenuBar") {
                if nodes.count >= maxNodes { break }
                AXUIElementSetMessagingTimeout(item, 0.15)
                let role = axString(item, kAXRoleAttribute) ?? "AXMenuBarItem"
                let subrole = axString(item, kAXSubroleAttribute)
                let title = truncateText(axString(item, kAXTitleAttribute))
                let desc = truncateText(axString(item, kAXDescriptionAttribute))
                let val = truncateText(axString(item, kAXValueAttribute))
                let help = truncateText(axString(item, kAXHelpAttribute))
                let label = title ?? desc ?? help ?? val ?? appName
                if !query.isEmpty {
                    let hay = [appName, bundleName, bidLower, role, label, desc ?? "", val ?? ""].joined(separator: " ").lowercased()
                    if !hay.contains(query) { continue }
                }
                var box: [Double]?
                if let f = axFrame(item) {
                    box = [round1(Double(f.origin.x)), round1(Double(f.origin.y)), round1(Double(f.width)), round1(Double(f.height))]
                }
                let actions = axActions(item)
                refCounter += 1
                let bareRef = "e\(refCounter)"
                let qualRef = recordSnapshot ? "s\(snapID):\(bareRef)" : bareRef
                let entry = RefEntry(
                    snapshotID: snapID,
                    qualifiedRef: qualRef,
                    element: item,
                    pid: running.processIdentifier,
                    appName: appName,
                    bundleName: bundleName,
                    bundleID: bid,
                    windowID: 0,
                    windowBounds: .zero,
                    secure: false
                )
                snapMap[bareRef] = entry
                var dto: [String: Any] = [
                    "ref": qualRef,
                    "role": role,
                    "app": appName,
                    "bundle_name": bundleName,
                    "bundle_id": bid,
                    "title": label,
                    "actions": actions.isEmpty ? ["AXPress"] : actions,
                    "depth": 0
                ]
                if let subrole { dto["subrole"] = subrole }
                if let desc, desc != label { dto["description"] = desc }
                if let val, val != label { dto["value"] = val }
                if let box { dto["box"] = box }
                nodes.append(dto)
            }
        }
        let committedSnapID = commitSnapshot(snapID: snapID, snapMap: snapMap, recordSnapshot: recordSnapshot, preserveLatestRefs: preserveLatestRefs)
        return [
            "snapshot": committedSnapID,
            "scope": "menubar",
            "node_count": nodes.count,
            "truncated": false,
            "nodes": nodes
        ]
    }

    // MARK: - Silent Window Screenshot (ScreenCaptureKit + screencapture fallback + Set-of-Marks Annotation)

    #if compiler(>=5.9)
    @available(macOS 14.0, *)
    private func captureWithScreenCaptureKit(windowID: Int?, fullScreen: Bool, displayScale: Double, maxDim: Int, hasRegion: Bool) -> (CGImage?, Bool) {
        let sem = DispatchSemaphore(value: 0)
        let box = LockedBox<CGImage?>(nil)
        let mainDisplayID = CGMainDisplayID()
        let task = Task.detached {
            defer { sem.signal() }
            guard !Task.isCancelled else { return }
            guard let content = try? await SCShareableContent.excludingDesktopWindows(false, onScreenWindowsOnly: false) else {
                return
            }
            guard !Task.isCancelled else { return }
            let filter: SCContentFilter
            let srcW: Double
            let srcH: Double
            if fullScreen {
                guard let display = content.displays.first(where: { $0.displayID == mainDisplayID }) ?? content.displays.first else {
                    return
                }
                filter = SCContentFilter(display: display, excludingWindows: [])
                srcW = Double(display.width) * displayScale
                srcH = Double(display.height) * displayScale
            } else if let wid = windowID,
                      let scWin = content.windows.first(where: { Int($0.windowID) == wid })
            {
                filter = SCContentFilter(desktopIndependentWindow: scWin)
                srcW = Double(scWin.frame.width) * displayScale
                srcH = Double(scWin.frame.height) * displayScale
            } else {
                return
            }
            if srcW < 4 || srcH < 4 { return }
            let cfg = SCStreamConfiguration()
            cfg.showsCursor = false
            if !fullScreen {
                cfg.ignoreShadowsSingleWindow = true
            }
            var targetW = Int(srcW.rounded())
            var targetH = Int(srcH.rounded())
            let limitDim = hasRegion ? max(maxDim, 4096) : maxDim
            let longest = max(targetW, targetH)
            if longest > limitDim {
                let ratio = Double(limitDim) / Double(longest)
                targetW = max(1, Int((Double(targetW) * ratio).rounded()))
                targetH = max(1, Int((Double(targetH) * ratio).rounded()))
            }
            cfg.width = max(1, targetW)
            cfg.height = max(1, targetH)
            guard !Task.isCancelled else { return }
            if let img = try? await SCScreenshotManager.captureImage(contentFilter: filter, configuration: cfg) {
                box.set(img)
            }
        }
        let waited = sem.wait(timeout: .now() + 4.0)
        if waited == .timedOut {
            task.cancel()
            return (nil, true)
        }
        return (box.get(), false)
    }
    #endif

    // Redact pixels belonging to visible sensitive system/auth windows during full_screen captures.
    private func maskBlockedWindows(on img: CGImage, displayBounds: CGRect) -> (CGImage, Int) {
        guard let rawList = CGWindowListCopyWindowInfo([.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID) as? [[String: Any]],
              displayBounds.width > 0, displayBounds.height > 0
        else {
            return (img, 0)
        }
        var blockedRects: [CGRect] = []
        var appCache: [pid_t: NSRunningApplication] = [:]
        for info in rawList {
            let layer = (info[kCGWindowLayer as String] as? Int) ?? 0
            if layer < 0 { continue }
            let alpha = (info[kCGWindowAlpha as String] as? Double) ?? 1.0
            if alpha <= 0.01 { continue }
            guard let pidNum = info[kCGWindowOwnerPID as String] as? Int32,
                  let boundsDict = info[kCGWindowBounds as String] as? [String: Any],
                  let rect = CGRect(dictionaryRepresentation: boundsDict as CFDictionary),
                  rect.width >= 4, rect.height >= 4
            else { continue }
            let running: NSRunningApplication?
            if let cached = appCache[pidNum] {
                running = cached
            } else {
                let r = NSRunningApplication(processIdentifier: pidNum)
                if let r { appCache[pidNum] = r }
                running = r
            }
            let ownerName = (info[kCGWindowOwnerName as String] as? String) ?? running?.localizedName ?? ""
            let bundleName = running?.bundleURL?.deletingPathExtension().lastPathComponent ?? ownerName
            let bundleID = running?.bundleIdentifier ?? ""
            if isBlockedApp(appName: ownerName, bundleName: bundleName, bundleID: bundleID) {
                let inter = rect.intersection(displayBounds)
                if !inter.isNull && inter.width >= 1 && inter.height >= 1 {
                    blockedRects.append(inter)
                }
            }
        }
        if blockedRects.isEmpty {
            return (img, 0)
        }
        let width = img.width
        let height = img.height
        let pxPerPtX = Double(width) / Double(displayBounds.width)
        let pxPerPtY = Double(height) / Double(displayBounds.height)
        guard let ctx = CGContext(
            data: nil,
            width: width,
            height: height,
            bitsPerComponent: 8,
            bytesPerRow: 0,
            space: CGColorSpaceCreateDeviceRGB(),
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ) else {
            return (img, 0)
        }
        ctx.draw(img, in: CGRect(x: 0, y: 0, width: width, height: height))
        ctx.setFillColor(CGColor(red: 0, green: 0, blue: 0, alpha: 1))
        for r in blockedRects {
            let rx = Double(r.origin.x - displayBounds.origin.x) * pxPerPtX
            let ry = Double(r.origin.y - displayBounds.origin.y) * pxPerPtY
            let rw = Double(r.width) * pxPerPtX
            let rh = Double(r.height) * pxPerPtY
            let cgRect = CGRect(x: rx, y: Double(height) - ry - rh, width: rw, height: rh)
            ctx.fill(cgRect)
        }
        return (ctx.makeImage() ?? img, blockedRects.count)
    }

    private func computeCropRect(region: CGRect, imgWidth: Int, imgHeight: Int, logicalBounds: CGRect) -> (cropPixels: CGRect, actualLogical: CGRect, offsetX: Double, offsetY: Double)? {
        guard region.width > 4, region.height > 4, logicalBounds.width > 0, logicalBounds.height > 0, imgWidth > 0, imgHeight > 0 else {
            return nil
        }
        let pxPerPtX = Double(imgWidth) / Double(logicalBounds.width)
        let pxPerPtY = Double(imgHeight) / Double(logicalBounds.height)
        let imgBounds = CGRect(x: 0, y: 0, width: imgWidth, height: imgHeight)
        let rawCrop = CGRect(
            x: Double(region.origin.x) * pxPerPtX,
            y: Double(region.origin.y) * pxPerPtY,
            width: Double(region.width) * pxPerPtX,
            height: Double(region.height) * pxPerPtY
        ).integral
        let clampedCrop = rawCrop.intersection(imgBounds)
        guard !clampedCrop.isNull, clampedCrop.width >= 4, clampedCrop.height >= 4 else {
            return nil
        }
        let actualX = Double(clampedCrop.origin.x) / pxPerPtX
        let actualY = Double(clampedCrop.origin.y) / pxPerPtY
        let actualW = Double(clampedCrop.width) / pxPerPtX
        let actualH = Double(clampedCrop.height) / pxPerPtY
        let actualLogical = CGRect(
            x: logicalBounds.origin.x + CGFloat(actualX),
            y: logicalBounds.origin.y + CGFloat(actualY),
            width: CGFloat(actualW),
            height: CGFloat(actualH)
        )
        return (clampedCrop, actualLogical, actualX, actualY)
    }

    private func badgeColor(forRole role: String, editable: Bool) -> CGColor {
        if editable || role == "AXTextField" || role == "AXTextArea" || role == "AXSearchField" || role == "AXComboBox" || role == "AXSecureTextField" {
            return CGColor(red: 0.0, green: 0.48, blue: 1.0, alpha: 1.0) // Blue
        }
        if role == "AXCheckBox" || role == "AXSwitch" || role == "AXRadioButton" || role == "AXPopUpButton" || role == "AXMenuButton" || role == "AXSlider" {
            return CGColor(red: 0.14, green: 0.68, blue: 0.31, alpha: 1.0) // Green
        }
        if role == "AXTab" || role == "AXLink" || role == "AXRow" || role == "AXOutlineRow" || role == "AXCell" {
            return CGColor(red: 0.60, green: 0.24, blue: 0.86, alpha: 1.0) // Purple
        }
        return CGColor(red: 0.94, green: 0.23, blue: 0.18, alpha: 1.0) // Red-Orange
    }

    private func drawAnnotatedOverlay(base: CGImage, nodes: [[String: Any]], cropOffsetX: Double, cropOffsetY: Double, scaleX: Double, scaleY: Double) -> (CGImage, [[String: Any]]) {
        let width = base.width
        let height = base.height
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        guard let ctx = CGContext(
            data: nil,
            width: width,
            height: height,
            bitsPerComponent: 8,
            bytesPerRow: 0,
            space: colorSpace,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ) else {
            return (base, [])
        }
        ctx.draw(base, in: CGRect(x: 0, y: 0, width: width, height: height))

        let fontSize: CGFloat = width >= 900 ? 13.0 : 11.0
        let font = CTFontCreateWithName("Menlo-Bold" as CFString, fontSize, nil)
        let whiteColor = CGColor(red: 1, green: 1, blue: 1, alpha: 1)

        var placedPills: [CGRect] = []
        var legend: [[String: Any]] = []

        for node in nodes {
            guard let ref = node["ref"] as? String,
                  let box = node["box"] as? [Double], box.count == 4
            else { continue }
            let relX = box[0] - cropOffsetX
            let relY = box[1] - cropOffsetY
            let rw = box[2]
            let rh = box[3]
            let px = relX / scaleX
            let py = relY / scaleY
            let pw = rw / scaleX
            let ph = rh / scaleY
            if pw < 4 || ph < 4 { continue }
            if px + pw < 0 || py + ph < 0 || px > Double(width) || py > Double(height) { continue }

            let role = (node["role"] as? String) ?? ""
            let editable = (node["editable"] as? Bool) ?? false
            let color = badgeColor(forRole: role, editable: editable)

            let cgRect = CGRect(
                x: max(1, px),
                y: max(1, Double(height) - py - ph),
                width: min(Double(width) - max(1, px) - 1, pw),
                height: min(Double(height) - max(1, Double(height) - py - ph) - 1, ph)
            )
            if cgRect.width < 3 || cgRect.height < 3 { continue }

            ctx.saveGState()
            ctx.setFillColor(color.copy(alpha: 0.08) ?? color)
            ctx.fill(cgRect)
            ctx.setStrokeColor(color)
            ctx.setLineWidth(1.8)
            ctx.stroke(cgRect)

            let attrStr = NSAttributedString(string: ref, attributes: [
                NSAttributedString.Key(kCTFontAttributeName as String): font,
                NSAttributedString.Key(kCTForegroundColorAttributeName as String): whiteColor
            ])
            let ctLine = CTLineCreateWithAttributedString(attrStr)
            let textBounds = CTLineGetBoundsWithOptions(ctLine, [])
            let padX: CGFloat = 4.0
            let padY: CGFloat = 2.0
            let pillW = ceil(textBounds.width) + padX * 2
            let pillH = ceil(fontSize) + padY * 2

            var pillX = min(max(1.0, cgRect.minX), max(1.0, CGFloat(width) - pillW - 1.0))
            var pillY = min(max(1.0, cgRect.maxY - pillH), max(1.0, CGFloat(height) - pillH - 1.0))
            var pillRect = CGRect(x: pillX, y: pillY, width: pillW, height: pillH)
            for _ in 0..<4 {
                if !placedPills.contains(where: { $0.intersects(pillRect) }) {
                    break
                }
                if pillX + pillW + 4 < CGFloat(width) {
                    pillX += pillW + 2
                } else if pillY - pillH - 2 > 1 {
                    pillY -= pillH + 2
                } else {
                    break
                }
                pillRect = CGRect(x: pillX, y: pillY, width: pillW, height: pillH)
            }
            placedPills.append(pillRect)

            let pillPath = CGPath(roundedRect: pillRect, cornerWidth: 3.0, cornerHeight: 3.0, transform: nil)
            ctx.setFillColor(color)
            ctx.addPath(pillPath)
            ctx.fillPath()

            ctx.textMatrix = .identity
            ctx.textPosition = CGPoint(x: pillRect.minX + padX, y: pillRect.minY + padY + 1.5)
            CTLineDraw(ctLine, ctx)
            ctx.restoreGState()

            let label = (node["title"] as? String) ?? (node["description"] as? String) ?? (node["value"] as? String) ?? (node["placeholder"] as? String) ?? ""
            var item: [String: Any] = ["ref": ref, "role": role, "box": box]
            if !label.isEmpty { item["label"] = label }
            legend.append(item)
        }

        return (ctx.makeImage() ?? base, legend)
    }

    private func opScreenshot(params: [String: Any], resolvedWindow: WindowDTO? = nil) throws -> [String: Any] {
        if !CGPreflightScreenCaptureAccess() {
            throw HelperError(message: "macOS Screen Recording permission is required; grant access to your terminal/host app in System Settings -> Privacy & Security -> Screen & System Audio Recording")
        }
        let allowedApps = try parseAllowedAppsPolicy(params)
        let fullScreen = (params["full_screen"] as? Bool) ?? false
        if fullScreen && !allowedApps.isEmpty {
            throw HelperError(message: "full_screen screenshot is disabled when --allow-app restrictions are active")
        }
        let maxDim = min(max(intParam(params["max_dim"]) ?? 1280, 320), 2048)
        let format = ((params["format"] as? String) ?? "png").lowercased()
        let quality = min(max(doubleParam(params["quality"]) ?? 0.85, 0.3), 1.0)
        let annotate = (params["annotate"] as? Bool) ?? false

        var targetWin: WindowDTO?
        var originalWinBounds = CGRect.zero
        var logicalBounds = CGRect.zero
        var displayScale = 2.0

        if fullScreen {
            let displays = allDisplays()
            if let main = displays.first {
                logicalBounds = CGRect(x: main.x, y: main.y, width: main.width, height: main.height)
                originalWinBounds = logicalBounds
                displayScale = main.scale
            }
        } else {
            let win = try resolvedWindow ?? resolveTargetWindow(params: params, allowedApps: allowedApps)
            targetWin = win
            logicalBounds = CGRect(x: win.bounds.x, y: win.bounds.y, width: win.bounds.width, height: win.bounds.height)
            originalWinBounds = logicalBounds
            displayScale = win.display_scale > 0 ? win.display_scale : 2.0
        }

        let hasRegion: Bool = {
            if let region = params["region"] as? [String: Any],
               let rw = doubleParam(region["width"]),
               let rh = doubleParam(region["height"]),
               rw > 4, rh > 4
            {
                return true
            }
            return false
        }()

        var capturedImg: CGImage?
        var captureEngine = "screencapture"
        var sckTimedOut = false
        #if compiler(>=5.9)
        if #available(macOS 14.0, *) {
            let (scImg, timedOut) = captureWithScreenCaptureKit(
                windowID: targetWin?.window_id,
                fullScreen: fullScreen,
                displayScale: displayScale,
                maxDim: maxDim,
                hasRegion: hasRegion
            )
            sckTimedOut = timedOut
            if let scImg {
                capturedImg = scImg
                captureEngine = "screencapturekit"
            }
        }
        #endif

        if capturedImg == nil {
            let tmpURL = FileManager.default.temporaryDirectory
                .appendingPathComponent("gbx-cua-\(UUID().uuidString).png")
            defer { try? FileManager.default.removeItem(at: tmpURL) }

            let proc = Process()
            proc.executableURL = URL(fileURLWithPath: "/usr/sbin/screencapture")
            if fullScreen {
                proc.arguments = ["-x", "-m", tmpURL.path]
            } else if let win = targetWin {
                proc.arguments = ["-x", "-o", "-l", String(win.window_id), tmpURL.path]
            }

            let errPipe = Pipe()
            proc.standardOutput = FileHandle.nullDevice
            proc.standardError = errPipe
            let exitSem = DispatchSemaphore(value: 0)
            proc.terminationHandler = { _ in exitSem.signal() }
            try proc.run()
            if exitSem.wait(timeout: .now() + 8.0) == .timedOut {
                proc.terminate()
                _ = exitSem.wait(timeout: .now() + 1.0)
                let note = sckTimedOut ? " (after ScreenCaptureKit timeout)" : ""
                throw HelperError(message: "screencapture timed out after 8s\(note)")
            }
            if proc.terminationStatus != 0 {
                let errText = String(data: errPipe.fileHandleForReading.readDataToEndOfFile(), encoding: .utf8) ?? ""
                let note = sckTimedOut ? " (after ScreenCaptureKit timeout)" : ""
                throw HelperError(message: "screencapture failed (exit \(proc.terminationStatus))\(note): \(errText.trimmingCharacters(in: .whitespacesAndNewlines))")
            }

            guard let src = CGImageSourceCreateWithURL(tmpURL as CFURL, nil),
                  let decoded = CGImageSourceCreateImageAtIndex(src, 0, nil)
            else {
                throw HelperError(message: "failed to decode captured screenshot image")
            }
            capturedImg = decoded
        }

        var cgImg = capturedImg!
        var redactedBlockedCount = 0
        if fullScreen {
            let (masked, count) = maskBlockedWindows(on: cgImg, displayBounds: logicalBounds)
            cgImg = masked
            redactedBlockedCount = count
        }

        var cropOffsetX = 0.0
        var cropOffsetY = 0.0

        if let region = params["region"] as? [String: Any],
           let rx = doubleParam(region["x"]),
           let ry = doubleParam(region["y"]),
           let rw = doubleParam(region["width"]),
           let rh = doubleParam(region["height"]),
           let crop = computeCropRect(
               region: CGRect(x: rx, y: ry, width: rw, height: rh),
               imgWidth: cgImg.width,
               imgHeight: cgImg.height,
               logicalBounds: logicalBounds
           ),
           let cropped = cgImg.cropping(to: crop.cropPixels)
        {
            cgImg = cropped
            cropOffsetX = crop.offsetX
            cropOffsetY = crop.offsetY
            logicalBounds = crop.actualLogical
        }

        let origW = cgImg.width
        let origH = cgImg.height
        let longest = max(origW, origH)
        if longest > maxDim {
            let ratio = Double(maxDim) / Double(longest)
            let newW = max(1, Int((Double(origW) * ratio).rounded()))
            let newH = max(1, Int((Double(origH) * ratio).rounded()))
            if let scaled = resizeImage(cgImg, width: newW, height: newH) {
                cgImg = scaled
            }
        }

        let imgW = cgImg.width
        let imgH = cgImg.height
        let scaleX = imgW > 0 ? Double(logicalBounds.width) / Double(imgW) : 1.0
        let scaleY = imgH > 0 ? Double(logicalBounds.height) / Double(imgH) : 1.0

        var didAnnotate = false
        var annotateError: String?
        var annotatedSnapshot: Int?
        var annotatedLegend: [[String: Any]]?
        if annotate {
            if fullScreen || targetWin == nil {
                annotateError = "annotate is not supported with full_screen=true; specify window_id or app"
            } else if let win = targetWin {
                var inspParams: [String: Any] = [
                    "window_id": win.window_id,
                    "interactive_only": (params["interactive_only"] as? Bool) ?? true,
                    "max_nodes": min(max(intParam(params["max_nodes"]) ?? 100, 10), 200),
                    "max_depth": 14,
                    "allowed_apps": params["allowed_apps"] ?? []
                ]
                if let q = params["query"] as? String, !q.isEmpty {
                    inspParams["query"] = q
                }
                do {
                    try requireAccessibility()
                    let snap = try inspectWindow(win, params: inspParams)
                    if let rawNodes = snap["nodes"] as? [[String: Any]] {
                        let (overlaid, legend) = drawAnnotatedOverlay(
                            base: cgImg,
                            nodes: rawNodes,
                            cropOffsetX: cropOffsetX,
                            cropOffsetY: cropOffsetY,
                            scaleX: scaleX,
                            scaleY: scaleY
                        )
                        cgImg = overlaid
                        annotatedSnapshot = snap["snapshot"] as? Int
                        annotatedLegend = legend
                        didAnnotate = true
                    } else {
                        annotateError = "window inspection returned no nodes"
                    }
                } catch let err as HelperError {
                    annotateError = err.message
                } catch {
                    annotateError = error.localizedDescription
                }
            }
        }

        let (encoded, mime) = try encodeImage(cgImg, format: format, quality: quality)

        lastShot = LastShotMapping(
            windowID: targetWin?.window_id ?? 0,
            pid: targetWin?.pid ?? 0,
            appName: targetWin?.app ?? "",
            bundleName: targetWin?.bundle_name ?? "",
            bundleID: targetWin?.bundle_id ?? "",
            windowBounds: originalWinBounds,
            bounds: logicalBounds,
            imageWidth: imgW,
            imageHeight: imgH,
            scaleX: scaleX,
            scaleY: scaleY
        )

        var out: [String: Any] = [
            "full_screen": fullScreen,
            "capture_engine": captureEngine,
            "bounds": RectDTO(x: Double(logicalBounds.origin.x), y: Double(logicalBounds.origin.y), width: Double(logicalBounds.width), height: Double(logicalBounds.height)).toDict(),
            "image_width": imgW,
            "image_height": imgH,
            "scale_x": round4(scaleX),
            "scale_y": round4(scaleY),
            "mime_type": mime,
            "bytes": encoded.count,
            "image_base64": encoded.base64EncodedString()
        ]
        if redactedBlockedCount > 0 {
            out["redacted_blocked_windows"] = redactedBlockedCount
        }
        if let w = targetWin {
            out["window"] = w.toDict()
        }
        if annotate {
            out["annotated"] = didAnnotate
            if let errMsg = annotateError {
                out["annotate_error"] = errMsg
            }
            if let sid = annotatedSnapshot { out["snapshot"] = sid }
            if let leg = annotatedLegend {
                out["annotated_count"] = leg.count
                out["elements"] = leg
            }
        }
        return out
    }

    private func resizeImage(_ img: CGImage, width: Int, height: Int) -> CGImage? {
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        guard let ctx = CGContext(
            data: nil,
            width: width,
            height: height,
            bitsPerComponent: 8,
            bytesPerRow: 0,
            space: colorSpace,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ) else {
            return nil
        }
        ctx.interpolationQuality = .high
        ctx.draw(img, in: CGRect(x: 0, y: 0, width: width, height: height))
        return ctx.makeImage()
    }

    private func encodeImage(_ img: CGImage, format: String, quality: Double) throws -> (Data, String) {
        let data = NSMutableData()
        let isJPEG = (format == "jpeg" || format == "jpg")
        let uti = (isJPEG ? UTType.jpeg.identifier : UTType.png.identifier) as CFString
        guard let dest = CGImageDestinationCreateWithData(data, uti, 1, nil) else {
            throw HelperError(message: "failed to create image encoder")
        }
        if isJPEG {
            let opts: [CFString: Any] = [kCGImageDestinationLossyCompressionQuality: quality]
            CGImageDestinationAddImage(dest, img, opts as CFDictionary)
        } else {
            CGImageDestinationAddImage(dest, img, nil)
        }
        guard CGImageDestinationFinalize(dest) else {
            throw HelperError(message: "failed to encode image")
        }
        return (data as Data, isJPEG ? "image/jpeg" : "image/png")
    }

    // MARK: - Actions & Guardrails

    private func lookupRef(_ ref: String, allowedApps: [String], expectedWindowID: Int = 0) throws -> (RefEntry, String?) {
        let key = ref.trimmingCharacters(in: .whitespacesAndNewlines)
        let isQualified = key.contains(":")
        var found: RefEntry?
        if let e = latestRefs[key] {
            found = e
        } else {
            for (_, map) in snapshotRefs {
                if let e = map[key] {
                    found = e
                    break
                }
            }
        }
        guard let entry = found else {
            throw HelperError(message: "unknown or expired ui ref \(ref); call ui_inspect again to refresh refs")
        }
        if !(entry.bundleID == "com.apple.dock" && allowedApps.isEmpty) {
            try ensureAppPermitted(appName: entry.appName, bundleName: entry.bundleName, bundleID: entry.bundleID, allowedApps: allowedApps)
        }
        if !isQualified && expectedWindowID > 0 && entry.windowID > 0 && entry.windowID != expectedWindowID {
            throw HelperError(message: "bare ref '\(key)' belongs to window_id \(entry.windowID), not requested window_id \(expectedWindowID); pass generation-qualified ref '\(entry.qualifiedRef)' or re-run ui_inspect")
        }
        var warning: String?
        if !isQualified && snapshotSeq > 1 && snapshotRefs.count > 1 {
            warning = "bare ref '\(key)' resolved against latest snapshot s\(entry.snapshotID); pass qualified '\(entry.qualifiedRef)' to avoid stale handle mismatches"
        }
        return (entry, warning)
    }

    private func topWindowAt(_ pt: CGPoint) -> TopWindowHit? {
        guard let rawList = CGWindowListCopyWindowInfo([.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID) as? [[String: Any]] else {
            return nil
        }
        for info in rawList {
            let layer = (info[kCGWindowLayer as String] as? Int) ?? 0
            if layer < 0 { continue }
            let alpha = (info[kCGWindowAlpha as String] as? Double) ?? 1.0
            if alpha <= 0.01 { continue }
            if let onScreen = info[kCGWindowIsOnscreen as String] as? Bool, !onScreen {
                continue
            }
            guard let wid = info[kCGWindowNumber as String] as? Int,
                  let pidNum = info[kCGWindowOwnerPID as String] as? Int32,
                  let boundsDict = info[kCGWindowBounds as String] as? [String: Any],
                  let rect = CGRect(dictionaryRepresentation: boundsDict as CFDictionary)
            else {
                continue
            }
            if rect.width < 4 || rect.height < 4 || !rect.contains(pt) {
                continue
            }
            let running = NSRunningApplication(processIdentifier: pidNum)
            let ownerName = (info[kCGWindowOwnerName as String] as? String) ?? running?.localizedName ?? ""
            let bundleID = running?.bundleIdentifier ?? ""
            if ownerName == "Window Server" || bundleID.lowercased() == "com.apple.windowserver" {
                continue
            }
            let bundleName = running?.bundleURL?.deletingPathExtension().lastPathComponent ?? ownerName
            return TopWindowHit(windowID: wid, pid: pidNum, appName: ownerName, bundleName: bundleName, bundleID: bundleID)
        }
        return nil
    }

    private func checkOcclusion(at pt: CGPoint, targetPID: pid_t?, targetWindowID: Int, background: Bool, allowedApps: [String]) throws -> TopWindowHit? {
        guard let top = topWindowAt(pt) else {
            return nil
        }
        // Always guard against blocked sensitive system apps covering a target coordinate.
        if isBlockedApp(appName: top.appName, bundleName: top.bundleName, bundleID: top.bundleID) {
            throw HelperError(message: "target point (\(round1(Double(pt.x))), \(round1(Double(pt.y)))) is covered by blocked sensitive system application \(top.appName) (\(top.bundleID))")
        }
        let sameTarget: Bool
        if targetWindowID > 0 {
            sameTarget = (top.windowID == targetWindowID)
        } else if let pid = targetPID, pid > 0 {
            sameTarget = (top.pid == pid)
        } else {
            sameTarget = true
        }
        if !sameTarget {
            if !background {
                try ensureAppPermitted(appName: top.appName, bundleName: top.bundleName, bundleID: top.bundleID, allowedApps: allowedApps)
            }
            return top
        }
        return nil
    }

    private func currentFrontmostPID() -> pid_t? {
        NSWorkspace.shared.frontmostApplication?.processIdentifier
    }

    private func restoreFrontmostApp(previousPID: pid_t?, activatedPID: pid_t?) -> Bool {
        guard let prev = previousPID, prev > 0 else { return false }
        if let act = activatedPID, act == prev { return false }
        if let app = NSRunningApplication(processIdentifier: prev), !app.isTerminated {
            usleep(40_000)
            return app.activate(options: [])
        }
        return false
    }

    private func activateApp(pid: pid_t, axWin: AXUIElement? = nil) {
        if let app = NSRunningApplication(processIdentifier: pid) {
            app.activate(options: [])
            usleep(120_000)
        }
        if let axWin {
            _ = AXUIElementPerformAction(axWin, kAXRaiseAction as CFString)
            usleep(60_000)
        }
    }

    private func restoreCursorIfNeeded(_ prevLoc: CGPoint?, enabled: Bool) {
        guard enabled, let prev = prevLoc else { return }
        usleep(35_000)
        CGEvent(mouseEventSource: nil, mouseType: .mouseMoved, mouseCursorPosition: prev, mouseButton: .left)?.post(tap: .cghidEventTap)
    }

    private func performPrimaryAXAction(_ el: AXUIElement) -> (Bool, String, AXError) {
        let primaryErr = AXUIElementPerformAction(el, kAXPressAction as CFString)
        if primaryErr == .success {
            return (true, "ax_press", primaryErr)
        }
        let supported = axActions(el)
        for alt in ["AXConfirm", "AXPick"] where supported.contains(alt) {
            let altErr = AXUIElementPerformAction(el, alt as CFString)
            if altErr == .success {
                return (true, alt == "AXConfirm" ? "ax_confirm" : "ax_pick", altErr)
            }
        }
        return (false, "", primaryErr)
    }

    private func isSecureElementAtPoint(pid: pid_t, pt: CGPoint) -> Bool {
        let appEl = makeAppAXElement(pid, timeout: 0.8)
        var hit: AXUIElement?
        guard AXUIElementCopyElementAtPosition(appEl, Float(pt.x), Float(pt.y), &hit) == .success,
              var current = hit
        else {
            return false
        }
        for _ in 0..<4 {
            if isSecureAXElement(current) {
                return true
            }
            var rawParent: CFTypeRef?
            guard AXUIElementCopyAttributeValue(current, kAXParentAttribute as CFString, &rawParent) == .success,
                  let parent = asAXElement(rawParent)
            else {
                break
            }
            current = parent
        }
        return false
    }

    private func isFocusedElementSecure(pid: pid_t?) -> Bool {
        let el: AXUIElement
        if let pid, pid > 0 {
            el = makeAppAXElement(pid, timeout: 0.8)
        } else {
            el = AXUIElementCreateSystemWide()
            AXUIElementSetMessagingTimeout(el, 0.8)
        }
        var rawFocused: CFTypeRef?
        guard AXUIElementCopyAttributeValue(el, kAXFocusedUIElementAttribute as CFString, &rawFocused) == .success,
              let focusedEl = asAXElement(rawFocused)
        else {
            return false
        }
        return isSecureAXElement(focusedEl)
    }

    private func shouldSkipAXHitRole(_ role: String, at pt: CGPoint) -> Bool {
        if role == "AXWindow" || role == "AXApplication" || role == "AXScrollArea" || role == "AXWebArea" {
            return true
        }
        // Guard against apps (e.g. WeChat mini-programs) whose AXUIElementCopyElementAtPosition
        // erroneously returns AXMenuBar for arbitrary in-window coordinates below the menu bar.
        if (role == "AXMenuBar" || role == "AXMenuBarItem") && pt.y > 40 {
            return true
        }
        return false
    }

    private func windowBoundsOverlap(_ a: CGRect, _ b: CGRect) -> Bool {
        let inter = a.intersection(b)
        if inter.isNull || inter.width < 10 || inter.height < 10 {
            return false
        }
        let minArea = min(a.width * a.height, b.width * b.height)
        guard minArea > 0 else { return false }
        return (inter.width * inter.height) / minArea >= 0.5
    }

    private func collectAXCandidatePIDs(primaryPID: pid_t?, explicitPID: pid_t?, windowBounds: CGRect?, at pt: CGPoint, allowedApps: [String]) throws -> [pid_t] {
        var pids: [pid_t] = []
        func appendUnique(_ pid: pid_t) {
            if pid > 0 && !pids.contains(pid) {
                pids.append(pid)
            }
        }
        if let ep = explicitPID, ep > 0 {
            if let running = NSRunningApplication(processIdentifier: ep) {
                let aName = running.localizedName ?? ""
                let bName = running.bundleURL?.deletingPathExtension().lastPathComponent ?? aName
                let bID = running.bundleIdentifier ?? ""
                try ensureAppPermitted(appName: aName, bundleName: bName, bundleID: bID, allowedApps: allowedApps)
            }
            appendUnique(ep)
        }
        if let pp = primaryPID, pp > 0 {
            appendUnique(pp)
        }
        // Also discover co-located / child renderer PIDs sharing this window's bounds
        // (e.g. WeChatAppEx mini-program renderer owning an attached layer-0 window).
        if let targetBounds = windowBounds, targetBounds.width >= 30, targetBounds.height >= 30,
           let rawList = CGWindowListCopyWindowInfo([.excludeDesktopElements], kCGNullWindowID) as? [[String: Any]]
        {
            var appCache: [pid_t: NSRunningApplication] = [:]
            for info in rawList {
                let layer = (info[kCGWindowLayer as String] as? Int) ?? 0
                if layer != 0 { continue }
                guard let pidNum = info[kCGWindowOwnerPID as String] as? Int32,
                      pidNum > 0, !pids.contains(pidNum),
                      let boundsDict = info[kCGWindowBounds as String] as? [String: Any],
                      let rect = CGRect(dictionaryRepresentation: boundsDict as CFDictionary),
                      rect.width >= 30, rect.height >= 30,
                      rect.contains(pt),
                      windowBoundsOverlap(targetBounds, rect)
                else {
                    continue
                }
                let running: NSRunningApplication?
                if let cached = appCache[pidNum] {
                    running = cached
                } else {
                    let r = NSRunningApplication(processIdentifier: pidNum)
                    if let r { appCache[pidNum] = r }
                    running = r
                }
                let ownerName = (info[kCGWindowOwnerName as String] as? String) ?? running?.localizedName ?? ""
                let bundleName = running?.bundleURL?.deletingPathExtension().lastPathComponent ?? ownerName
                let bundleID = running?.bundleIdentifier ?? ""
                if isAppPermitted(appName: ownerName, bundleName: bundleName, bundleID: bundleID, allowedApps: allowedApps) {
                    appendUnique(pidNum)
                }
            }
        }
        return pids
    }

    private func tryBackgroundAXActionAtPoint(pid: pid_t, pt: CGPoint, candidateActions: [String]) -> String? {
        let appEl = makeAppAXElement(pid)
        unlockWebAccessibility(appElement: appEl, pid: pid)
        var hit: AXUIElement?
        guard AXUIElementCopyElementAtPosition(appEl, Float(pt.x), Float(pt.y), &hit) == .success,
              var current = hit
        else {
            return nil
        }
        for _ in 0..<5 {
            let role = axString(current, kAXRoleAttribute) ?? ""
            if !shouldSkipAXHitRole(role, at: pt) && (axBool(current, kAXEnabledAttribute) ?? true) {
                let actions = axActions(current)
                for candidateAction in candidateActions where actions.contains(candidateAction) {
                    if AXUIElementPerformAction(current, candidateAction as CFString) == .success {
                        return candidateAction
                    }
                }
            }
            var rawParent: CFTypeRef?
            guard AXUIElementCopyAttributeValue(current, kAXParentAttribute as CFString, &rawParent) == .success,
                  let parent = asAXElement(rawParent)
            else {
                break
            }
            current = parent
        }
        return nil
    }

    private func tryBackgroundAXActionAcrossPIDs(pids: [pid_t], pt: CGPoint, candidateActions: [String]) -> (action: String, pid: pid_t, retried: Bool)? {
        guard !pids.isEmpty else { return nil }
        for attempt in 0..<2 {
            if attempt == 1 {
                // Retry once after a short settle for AX trees still rebuilding right after navigation.
                usleep(120_000)
            }
            for pid in pids {
                if let hitAction = tryBackgroundAXActionAtPoint(pid: pid, pt: pt, candidateActions: candidateActions) {
                    return (hitAction, pid, attempt > 0)
                }
            }
        }
        return nil
    }

    private func tryTriggerMenuShortcut(pid: pid_t, key: String, keyCode: CGKeyCode, flags: CGEventFlags) -> String? {
        let hasShortcutMod = flags.contains(.maskCommand) || flags.contains(.maskControl) || flags.contains(.maskAlternate)
        guard hasShortcutMod else { return nil }

        // Apple AXMenuItemCmdModifiers bitmask: Shift=1, Option=2, Control=4, NoCommand=8 (0 means Command only).
        var expectedMod = 0
        if flags.contains(.maskShift) { expectedMod |= 1 }
        if flags.contains(.maskAlternate) { expectedMod |= 2 }
        if flags.contains(.maskControl) { expectedMod |= 4 }
        if !flags.contains(.maskCommand) { expectedMod |= 8 }

        let targetKey = key.lowercased()
        let appEl = makeAppAXElement(pid)
        var rawBar: CFTypeRef?
        guard AXUIElementCopyAttributeValue(appEl, kAXMenuBarAttribute as CFString, &rawBar) == .success,
              let barEl = asAXElement(rawBar)
        else {
            return nil
        }

        var queue: [(AXUIElement, Int)] = []
        for topItem in axChildren(barEl, role: "AXMenuBar") {
            if axString(topItem, kAXTitleAttribute) == "Apple" {
                continue
            }
            queue.append((topItem, 0))
        }
        var idx = 0
        var visited = 0
        while idx < queue.count && visited < 400 {
            let (el, depth) = queue[idx]
            idx += 1
            visited += 1
            let role = axString(el, kAXRoleAttribute) ?? ""
            if role == "AXMenuItem" && (axBool(el, kAXEnabledAttribute) ?? true) {
                let cmdChar = axString(el, "AXMenuItemCmdChar")?.trimmingCharacters(in: .whitespacesAndNewlines)
                let cmdVK = axInt(el, "AXMenuItemCmdVirtualKey")
                if cmdChar != nil || cmdVK != nil {
                    let modMask = axInt(el, "AXMenuItemCmdModifiers") ?? 0
                    let hasCmdChar = (cmdChar != nil && !cmdChar!.isEmpty)
                    let charMatch = hasCmdChar && cmdChar!.lowercased() == targetKey
                    let vkMatch = !hasCmdChar && (cmdVK != nil && cmdVK! > 0 && cmdVK! == Int(keyCode))
                    if modMask == expectedMod && (charMatch || vkMatch) {
                        if AXUIElementPerformAction(el, kAXPressAction as CFString) == .success {
                            return truncateText(axString(el, kAXTitleAttribute)) ?? targetKey
                        }
                    }
                }
            }
            if depth >= 4 { continue }
            for child in axChildren(el, role: role) {
                queue.append((child, depth + 1))
            }
        }
        return nil
    }

    private func validateLastShotFreshness(_ shot: LastShotMapping) throws {
        guard shot.windowID > 0 else { return }
        guard let cur = queryWindowByID(shot.windowID) else {
            throw HelperError(message: "last ui_screenshot for window_id \(shot.windowID) is stale (window no longer exists); call ui_screenshot again")
        }
        let dx = abs(cur.bounds.x - Double(shot.windowBounds.origin.x))
        let dy = abs(cur.bounds.y - Double(shot.windowBounds.origin.y))
        let dw = abs(cur.bounds.width - Double(shot.windowBounds.width))
        let dh = abs(cur.bounds.height - Double(shot.windowBounds.height))
        if dx > 2.0 || dy > 2.0 || dw > 2.0 || dh > 2.0 {
            throw HelperError(message: "last ui_screenshot for window_id \(shot.windowID) is stale (window moved or resized since capture); call ui_screenshot again")
        }
    }

    private struct ResolvedPoint {
        let point: CGPoint
        let targetPID: pid_t?
        let targetWindowID: Int
        let targetWindowBounds: CGRect?
        let occludedBy: TopWindowHit?
        let refWarning: String?
    }

    private func resolveScreenPoint(params: [String: Any], allowedApps: [String], background: Bool = false, cachedWin: WindowDTO? = nil) throws -> ResolvedPoint {
        if let ref = (params["ref"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !ref.isEmpty {
            let expectedWID = intParam(params["window_id"]) ?? 0
            let (entry, refWarning) = try lookupRef(ref, allowedApps: allowedApps, expectedWindowID: expectedWID)
            if let frame = axFrame(entry.element) {
                let pt = CGPoint(x: frame.midX, y: frame.midY)
                let occ = try checkOcclusion(at: pt, targetPID: entry.pid, targetWindowID: entry.windowID, background: background, allowedApps: allowedApps)
                let bounds: CGRect? = entry.windowBounds.width > 0 ? entry.windowBounds : nil
                return ResolvedPoint(point: pt, targetPID: entry.pid, targetWindowID: entry.windowID, targetWindowBounds: bounds, occludedBy: occ, refWarning: refWarning)
            }
            throw HelperError(message: "element \(ref) has no screen bounds; call ui_inspect to refresh")
        }

        guard let x = doubleParam(params["x"]), let y = doubleParam(params["y"]) else {
            throw HelperError(message: "either 'ref' or numeric 'x' and 'y' coordinates are required")
        }
        let coordSpace = ((params["coord_space"] as? String) ?? "").lowercased()
        let hasWindowTarget = hasExplicitWindowSelector(params) || cachedWin != nil

        if coordSpace == "image" {
            guard let shot = lastShot else {
                throw HelperError(message: "coord_space='image' requires a prior ui_screenshot call")
            }
            try validateLastShotFreshness(shot)
            if shot.pid > 0 {
                try ensureAppPermitted(appName: shot.appName, bundleName: shot.bundleName, bundleID: shot.bundleID, allowedApps: allowedApps)
            }
            let sx = Double(shot.bounds.origin.x) + x * shot.scaleX
            let sy = Double(shot.bounds.origin.y) + y * shot.scaleY
            let pt = CGPoint(x: sx, y: sy)
            let occ = try checkOcclusion(at: pt, targetPID: shot.pid > 0 ? shot.pid : nil, targetWindowID: shot.windowID, background: background && shot.pid > 0, allowedApps: allowedApps)
            if shot.pid == 0 && !allowedApps.isEmpty {
                guard let top = topWindowAt(pt) else {
                    throw HelperError(message: "image point does not hit any permitted application window")
                }
                try ensureAppPermitted(appName: top.appName, bundleName: top.bundleName, bundleID: top.bundleID, allowedApps: allowedApps)
            }
            let winBounds: CGRect? = shot.windowBounds.width > 0 ? shot.windowBounds : nil
            return ResolvedPoint(point: pt, targetPID: shot.pid > 0 ? shot.pid : nil, targetWindowID: shot.windowID, targetWindowBounds: winBounds, occludedBy: occ, refWarning: nil)
        }
        if coordSpace == "window" || (coordSpace.isEmpty && hasWindowTarget) {
            let win = try cachedWin ?? resolveTargetWindow(params: params, allowedApps: allowedApps)
            let pt = CGPoint(x: win.bounds.x + x, y: win.bounds.y + y)
            let occ = try checkOcclusion(at: pt, targetPID: win.pid, targetWindowID: win.window_id, background: background, allowedApps: allowedApps)
            let winRect = CGRect(x: win.bounds.x, y: win.bounds.y, width: win.bounds.width, height: win.bounds.height)
            return ResolvedPoint(point: pt, targetPID: win.pid, targetWindowID: win.window_id, targetWindowBounds: winRect, occludedBy: occ, refWarning: nil)
        }
        let pt = CGPoint(x: x, y: y)
        // Even in coord_space='screen', honor an explicit window_id/pid/app selector so an
        // occluding window on top of pt never hijacks the target or suppresses occlusion detection.
        if hasWindowTarget {
            let win = try cachedWin ?? resolveTargetWindow(params: params, allowedApps: allowedApps)
            let occ = try checkOcclusion(at: pt, targetPID: win.pid, targetWindowID: win.window_id, background: background, allowedApps: allowedApps)
            let winRect = CGRect(x: win.bounds.x, y: win.bounds.y, width: win.bounds.width, height: win.bounds.height)
            return ResolvedPoint(point: pt, targetPID: win.pid, targetWindowID: win.window_id, targetWindowBounds: winRect, occludedBy: occ, refWarning: nil)
        }
        if let top = topWindowAt(pt) {
            try ensureAppPermitted(appName: top.appName, bundleName: top.bundleName, bundleID: top.bundleID, allowedApps: allowedApps)
            return ResolvedPoint(point: pt, targetPID: top.pid, targetWindowID: top.windowID, targetWindowBounds: nil, occludedBy: nil, refWarning: nil)
        }
        if !allowedApps.isEmpty {
            throw HelperError(message: "screen point (\(round1(x)), \(round1(y))) does not hit any permitted application window")
        }
        return ResolvedPoint(point: pt, targetPID: nil, targetWindowID: 0, targetWindowBounds: nil, occludedBy: nil, refWarning: nil)
    }

    private func parseModifierFlag(_ raw: String) -> CGEventFlags? {
        switch raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() {
        case "cmd", "command", "meta", "super": return .maskCommand
        case "shift": return .maskShift
        case "alt", "option", "opt": return .maskAlternate
        case "ctrl", "control": return .maskControl
        default: return nil
        }
    }

    private func parseModifiers(_ raw: Any?) -> CGEventFlags {
        var flags: CGEventFlags = []
        guard let arr = raw as? [String] else { return flags }
        for m in arr {
            if let f = parseModifierFlag(m) {
                flags.insert(f)
            }
        }
        return flags
    }

    private func normalizeDragEndpoints(_ params: [String: Any]) -> (fx: Double, fy: Double, tx: Double, ty: Double)? {
        if let fx = doubleParam(params["from_x"]),
           let fy = doubleParam(params["from_y"]),
           let tx = doubleParam(params["to_x"]),
           let ty = doubleParam(params["to_y"])
        {
            return (fx, fy, tx, ty)
        }
        if let x = doubleParam(params["x"]),
           let y = doubleParam(params["y"]),
           (params["dx"] != nil || params["dy"] != nil)
        {
            let dx = doubleParam(params["dx"]) ?? 0
            let dy = doubleParam(params["dy"]) ?? 0
            return (x, y, x + dx, y + dy)
        }
        return nil
    }

    private func postMouseClick(at pt: CGPoint, button: CGMouseButton, clickCount: Int64, flags: CGEventFlags, pid: pid_t?, background: Bool, restoreCursor: Bool, holdMs: Int = 30) {
        let prevLoc = background ? nil : CGEvent(source: nil)?.location
        let downType: CGEventType
        let upType: CGEventType
        switch button {
        case .right:
            downType = .rightMouseDown
            upType = .rightMouseUp
        case .center:
            downType = .otherMouseDown
            upType = .otherMouseUp
        default:
            downType = .leftMouseDown
            upType = .leftMouseUp
        }

        func emit(_ ev: CGEvent?) {
            guard let ev else { return }
            if !flags.isEmpty { ev.flags = flags }
            if background, let pid, pid > 0 {
                ev.postToPid(pid)
            } else {
                ev.post(tap: .cghidEventTap)
            }
        }

        if !background {
            emit(CGEvent(mouseEventSource: nil, mouseType: .mouseMoved, mouseCursorPosition: pt, mouseButton: button))
            usleep(25_000)
        }
        let clampedHold = min(max(holdMs, 20), 5000)
        for c in 1...max(1, clickCount) {
            let down = CGEvent(mouseEventSource: nil, mouseType: downType, mouseCursorPosition: pt, mouseButton: button)
            down?.setIntegerValueField(.mouseEventClickState, value: c)
            let up = CGEvent(mouseEventSource: nil, mouseType: upType, mouseCursorPosition: pt, mouseButton: button)
            up?.setIntegerValueField(.mouseEventClickState, value: c)
            emit(down)
            usleep(useconds_t(clampedHold * 1000))
            emit(up)
            if c < clickCount { usleep(50_000) }
        }
        if !background {
            restoreCursorIfNeeded(prevLoc, enabled: restoreCursor)
        }
    }

    private func postUnicodeText(_ text: String, pid: pid_t?, background: Bool) {
        let normalized = text.replacingOccurrences(of: "\r\n", with: "\n")
        let lines = normalized.components(separatedBy: "\n")
        let returnCode = resolveKeyCode(for: "return") ?? 36
        for (lineIdx, line) in lines.enumerated() {
            let utf16 = Array(line.utf16)
            var i = 0
            while i < utf16.count {
                var end = min(i + 16, utf16.count)
                if end < utf16.count && utf16[end - 1] >= 0xD800 && utf16[end - 1] <= 0xDBFF {
                    end -= 1
                }
                if end <= i { end = min(i + 2, utf16.count) }
                var chunk = Array(utf16[i..<end])
                let down = CGEvent(keyboardEventSource: nil, virtualKey: 0, keyDown: true)
                let up = CGEvent(keyboardEventSource: nil, virtualKey: 0, keyDown: false)
                down?.keyboardSetUnicodeString(stringLength: chunk.count, unicodeString: &chunk)
                up?.keyboardSetUnicodeString(stringLength: chunk.count, unicodeString: &chunk)
                if background, let pid, pid > 0 {
                    down?.postToPid(pid)
                    up?.postToPid(pid)
                } else {
                    down?.post(tap: .cghidEventTap)
                    up?.post(tap: .cghidEventTap)
                }
                usleep(12_000)
                i = end
            }
            if lineIdx < lines.count - 1 {
                postKey(code: returnCode, flags: [], pid: pid, background: background)
                usleep(12_000)
            }
        }
    }

    private func pasteTextPreservingClipboard(_ text: String, pid: pid_t?, background: Bool) {
        let pb = NSPasteboard.general
        var saved: [[NSPasteboard.PasteboardType: Data]] = []
        if let items = pb.pasteboardItems {
            for item in items {
                var map: [NSPasteboard.PasteboardType: Data] = [:]
                for t in item.types {
                    if let d = item.data(forType: t) {
                        map[t] = d
                    }
                }
                if !map.isEmpty { saved.append(map) }
            }
        }
        pb.clearContents()
        pb.setString(text, forType: .string)
        usleep(30_000)
        let vCode = resolveKeyCode(for: "v") ?? 9
        postKey(code: vCode, flags: .maskCommand, pid: pid, background: background)
        usleep(120_000)

        pb.clearContents()
        if !saved.isEmpty {
            var restored: [NSPasteboardItem] = []
            for map in saved {
                let item = NSPasteboardItem()
                for (t, d) in map {
                    item.setData(d, forType: t)
                }
                restored.append(item)
            }
            pb.writeObjects(restored)
        }
    }

    private func postKey(code: CGKeyCode, flags: CGEventFlags, pid: pid_t?, background: Bool) {
        let down = CGEvent(keyboardEventSource: nil, virtualKey: code, keyDown: true)
        let up = CGEvent(keyboardEventSource: nil, virtualKey: code, keyDown: false)
        if !flags.isEmpty {
            down?.flags = flags
            up?.flags = flags
        }
        if background, let pid, pid > 0 {
            down?.postToPid(pid)
            usleep(20_000)
            up?.postToPid(pid)
        } else {
            down?.post(tap: .cghidEventTap)
            usleep(20_000)
            up?.post(tap: .cghidEventTap)
        }
    }

    private func triggerMenuPath(pid: pid_t, path: [String]) throws {
        guard !path.isEmpty else { throw HelperError(message: "menu_path must not be empty") }
        let appEl = makeAppAXElement(pid)
        var rawBar: CFTypeRef?
        guard AXUIElementCopyAttributeValue(appEl, kAXMenuBarAttribute as CFString, &rawBar) == .success,
              var current = asAXElement(rawBar)
        else {
            throw HelperError(message: "unable to access application menu bar")
        }
        for (idx, segment) in path.enumerated() {
            let want = segment.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            let candidates = findMenuCandidates(in: current)
            guard let match = candidates.first(where: { (axString($0, kAXTitleAttribute) ?? "").lowercased() == want })
                ?? candidates.first(where: { (axString($0, kAXTitleAttribute) ?? "").lowercased().contains(want) })
            else {
                throw HelperError(message: "menu item \(segment) not found at depth \(idx)")
            }
            if idx == path.count - 1 {
                let err = AXUIElementPerformAction(match, kAXPressAction as CFString)
                if err != .success {
                    throw HelperError(message: "AXPress on menu item \(segment) failed (code \(err.rawValue))")
                }
                return
            }
            current = match
        }
    }

    private func findMenuCandidates(in el: AXUIElement) -> [AXUIElement] {
        let direct = axChildren(el, role: "")
        var out: [AXUIElement] = []
        for child in direct {
            let role = axString(child, kAXRoleAttribute) ?? ""
            if role == "AXMenu" {
                out.append(contentsOf: axChildren(child, role: "AXMenu"))
            } else {
                out.append(child)
            }
        }
        return out
    }

    private func ensureFrontmostPermitted(allowedApps: [String]) throws {
        if let front = NSWorkspace.shared.frontmostApplication {
            let fName = front.localizedName ?? ""
            let fBundleName = front.bundleURL?.deletingPathExtension().lastPathComponent ?? fName
            let fBundleID = front.bundleIdentifier ?? ""
            try ensureAppPermitted(appName: fName, bundleName: fBundleName, bundleID: fBundleID, allowedApps: allowedApps)
        } else if !allowedApps.isEmpty {
            throw HelperError(message: "cannot send keystrokes without a permitted frontmost application")
        }
    }

    private func hasExplicitWindowSelector(_ params: [String: Any]) -> Bool {
        (intParam(params["window_id"]) ?? 0) > 0
            || (intParam(params["pid"]) ?? 0) > 0
            || !(((params["app"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
    }

    private struct ActContext {
        let params: [String: Any]
        let action: String
        let allowedApps: [String]
        let backgroundOnly: Bool
        let background: Bool
        let shouldActivate: Bool
        let explicitActivate: Bool?
        let restoreCursor: Bool
        let fallbackClick: Bool
        let activateIfNeeded: (pid_t, AXUIElement?, Bool) -> Void
    }

    private func actWindow(_ ctx: ActContext, detail: inout [String: Any], resolvedWindow: inout WindowDTO?) throws {
        let win = try resolveTargetWindow(params: ctx.params, allowedApps: ctx.allowedApps)
        resolvedWindow = win
        switch ctx.action {
        case "activate", "raise":
            let axWin = findAXWindow(for: win)
            activateApp(pid: win.pid, axWin: axWin)
            detail["background"] = false
            detail["foreground_required"] = true
            detail["window_id"] = win.window_id
            detail["app"] = win.app
            detail["method"] = "activate"

        case "move_window":
            guard let x = doubleParam(ctx.params["x"]), let y = doubleParam(ctx.params["y"]) else {
                throw HelperError(message: "move_window requires numeric 'x' and 'y'")
            }
            guard let axWin = findAXWindow(for: win) else {
                throw HelperError(message: "could not access window \(win.window_id) for move_window; call ui_list_windows to refresh")
            }
            var pt = CGPoint(x: x, y: y)
            guard let val = AXValueCreate(.cgPoint, &pt) else {
                throw HelperError(message: "failed to encode AXPoint")
            }
            let err = AXUIElementSetAttributeValue(axWin, kAXPositionAttribute as CFString, val)
            if err != .success {
                throw HelperError(message: "move_window failed (AX code \(err.rawValue))")
            }
            detail["background"] = true
            detail["method"] = "ax_set_position"
            detail["window_id"] = win.window_id
            detail["x"] = round1(x)
            detail["y"] = round1(y)

        case "resize_window":
            guard let w = doubleParam(ctx.params["width"]), let h = doubleParam(ctx.params["height"]), w > 20, h > 20 else {
                throw HelperError(message: "resize_window requires numeric 'width' and 'height' (> 20)")
            }
            let optX = doubleParam(ctx.params["x"])
            let optY = doubleParam(ctx.params["y"])
            if (optX != nil) != (optY != nil) {
                throw HelperError(message: "resize_window requires both 'x' and 'y' when repositioning the window origin")
            }
            guard let axWin = findAXWindow(for: win) else {
                throw HelperError(message: "could not access window \(win.window_id) for resize_window; call ui_list_windows to refresh")
            }
            var sz = CGSize(width: w, height: h)
            guard let szVal = AXValueCreate(.cgSize, &sz) else {
                throw HelperError(message: "failed to encode AXSize")
            }
            let sizeErr = AXUIElementSetAttributeValue(axWin, kAXSizeAttribute as CFString, szVal)
            if sizeErr != .success {
                throw HelperError(message: "resize_window failed (AX code \(sizeErr.rawValue))")
            }
            var movedOrigin = false
            if let x = optX, let y = optY {
                var pt = CGPoint(x: x, y: y)
                guard let ptVal = AXValueCreate(.cgPoint, &pt) else {
                    throw HelperError(message: "failed to encode AXPoint")
                }
                let posErr = AXUIElementSetAttributeValue(axWin, kAXPositionAttribute as CFString, ptVal)
                if posErr != .success {
                    throw HelperError(message: "resize_window failed to set position (\(round1(x)), \(round1(y))) (AX code \(posErr.rawValue))")
                }
                movedOrigin = true
                // Re-apply size after moving origin so macOS constrainFrameRect finishes with the requested size.
                _ = AXUIElementSetAttributeValue(axWin, kAXSizeAttribute as CFString, szVal)
            }
            detail["background"] = true
            detail["method"] = movedOrigin ? "ax_set_frame" : "ax_set_size"
            detail["window_id"] = win.window_id
            if let actual = axFrame(axWin) {
                detail["x"] = round1(Double(actual.origin.x))
                detail["y"] = round1(Double(actual.origin.y))
                detail["width"] = round1(Double(actual.size.width))
                detail["height"] = round1(Double(actual.size.height))
            } else {
                if let x = optX, let y = optY {
                    detail["x"] = round1(x)
                    detail["y"] = round1(y)
                }
                detail["width"] = round1(w)
                detail["height"] = round1(h)
            }

        case "minimize_window", "unminimize_window":
            guard let axWin = findAXWindow(for: win) else {
                throw HelperError(message: "could not access window \(win.window_id) for \(ctx.action); call ui_list_windows to refresh")
            }
            let minimize = (ctx.action == "minimize_window")
            let err = AXUIElementSetAttributeValue(axWin, kAXMinimizedAttribute as CFString, minimize ? kCFBooleanTrue : kCFBooleanFalse)
            if err != .success {
                throw HelperError(message: "\(ctx.action) failed (AX code \(err.rawValue))")
            }
            if !minimize && !ctx.background {
                _ = AXUIElementPerformAction(axWin, kAXRaiseAction as CFString)
            }
            detail["background"] = minimize || ctx.background
            detail["method"] = "ax_minimized"
            detail["window_id"] = win.window_id
            detail["minimized"] = minimize

        case "close_window":
            guard let axWin = findAXWindow(for: win) else {
                throw HelperError(message: "could not access window \(win.window_id) for close_window; call ui_list_windows to refresh")
            }
            var btnRef: CFTypeRef?
            guard AXUIElementCopyAttributeValue(axWin, kAXCloseButtonAttribute as CFString, &btnRef) == .success,
                  let btnEl = asAXElement(btnRef)
            else {
                throw HelperError(message: "window \(win.window_id) does not expose a close button")
            }
            let err = AXUIElementPerformAction(btnEl, kAXPressAction as CFString)
            if err != .success {
                throw HelperError(message: "close_window failed (AX code \(err.rawValue))")
            }
            resolvedWindow = nil
            detail["background"] = true
            detail["method"] = "ax_close_button"
            detail["window_id"] = win.window_id

        default:
            break
        }
    }

    private func actAppLifecycle(_ ctx: ActContext, detail: inout [String: Any]) throws {
        let appName = ((ctx.params["app"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !appName.isEmpty else {
            throw HelperError(message: "\(ctx.action) requires 'app' (name or bundle_id)")
        }
        if appName.contains("/") || appName.contains("\\") || appName.contains("..") {
            throw HelperError(message: "invalid application identifier \(appName): paths are not allowed")
        }

        if ctx.action == "open_app" {
            var appURL = NSWorkspace.shared.urlForApplication(withBundleIdentifier: appName)
            if appURL == nil {
                let candidates = [
                    "/Applications/\(appName).app",
                    "/System/Applications/\(appName).app",
                    "/System/Applications/Utilities/\(appName).app",
                    "\(NSHomeDirectory())/Applications/\(appName).app"
                ]
                for p in candidates where FileManager.default.fileExists(atPath: p) {
                    appURL = URL(fileURLWithPath: p)
                    break
                }
            }
            guard let targetURL = appURL else {
                throw HelperError(message: "application \(appName) not found")
            }
            let bundle = Bundle(url: targetURL)
            let resolvedBundleID = bundle?.bundleIdentifier ?? ""
            let resolvedBundleName = targetURL.deletingPathExtension().lastPathComponent
            let resolvedDisplayName = (bundle?.object(forInfoDictionaryKey: "CFBundleDisplayName") as? String)
                ?? (bundle?.object(forInfoDictionaryKey: "CFBundleName") as? String)
                ?? appName
            try ensureAppPermitted(appName: resolvedDisplayName, bundleName: resolvedBundleName, bundleID: resolvedBundleID, allowedApps: ctx.allowedApps)

            let openCfg = NSWorkspace.OpenConfiguration()
            openCfg.activates = ctx.shouldActivate && !ctx.background
            let sem = DispatchSemaphore(value: 0)
            let openResult = LockedBox<(NSRunningApplication?, Error?)>((nil, nil))
            NSWorkspace.shared.openApplication(at: targetURL, configuration: openCfg) { app, err in
                openResult.set((app, err))
                sem.signal()
            }
            _ = sem.wait(timeout: .now() + 6.0)
            let (openedApp, openErr) = openResult.get()
            if let openErr {
                throw HelperError(message: "open_app failed: \(openErr.localizedDescription)")
            }
            detail["background"] = !openCfg.activates
            detail["method"] = "nsworkspace_open"
            detail["app"] = openedApp?.localizedName ?? resolvedDisplayName
            detail["bundle_id"] = openedApp?.bundleIdentifier ?? resolvedBundleID
            detail["pid"] = Int(openedApp?.processIdentifier ?? 0)
            return
        }

        let lower = appName.lowercased()
        guard let running = NSWorkspace.shared.runningApplications.first(where: {
            ($0.localizedName ?? "").lowercased() == lower
                || ($0.bundleIdentifier ?? "").lowercased() == lower
                || ($0.bundleURL?.deletingPathExtension().lastPathComponent ?? "").lowercased() == lower
        }) else {
            throw HelperError(message: "running application \(appName) not found")
        }
        let rAppName = running.localizedName ?? appName
        let rBundleName = running.bundleURL?.deletingPathExtension().lastPathComponent ?? rAppName
        let rBundleID = running.bundleIdentifier ?? ""
        try ensureAppPermitted(appName: rAppName, bundleName: rBundleName, bundleID: rBundleID, allowedApps: ctx.allowedApps)
        let ok = running.terminate()
        detail["background"] = true
        detail["method"] = "nsrunningapp_terminate"
        detail["app"] = rAppName
        detail["bundle_id"] = rBundleID
        detail["terminated"] = ok
    }

    private func actPointer(_ ctx: ActContext, detail: inout [String: Any], actedWindowID: inout Int) throws {
        let explicitWID = intParam(ctx.params["window_id"]) ?? 0
        let explicitPID: pid_t? = intParam(ctx.params["pid"]).flatMap { $0 > 0 ? pid_t($0) : nil }

        switch ctx.action {
        case "click", "double_click", "right_click", "move":
            let res = try resolveScreenPoint(params: ctx.params, allowedApps: ctx.allowedApps, background: ctx.background)
            let pt = res.point
            let targetPID = res.targetPID
            let targetWID = explicitWID > 0 ? explicitWID : res.targetWindowID
            if let refWarn = res.refWarning { detail["ref_warning"] = refWarn }
            if targetWID > 0 { actedWindowID = targetWID }
            let flags = parseModifiers(ctx.params["modifiers"])
            if ctx.action == "move" {
                CGEvent(mouseEventSource: nil, mouseType: .mouseMoved, mouseCursorPosition: pt, mouseButton: .left)?.post(tap: .cghidEventTap)
                detail["background"] = false
                detail["foreground_required"] = true
                detail["method"] = "cg_hid"
                detail["screen_point"] = ["x": round1(Double(pt.x)), "y": round1(Double(pt.y))]
                return
            }
            if ctx.background {
                let bgOcc: TopWindowHit?
                if explicitWID > 0 && res.targetWindowID != explicitWID {
                    bgOcc = try checkOcclusion(at: pt, targetPID: targetPID, targetWindowID: explicitWID, background: true, allowedApps: ctx.allowedApps)
                } else {
                    bgOcc = res.occludedBy
                }
                let candPIDs = try collectAXCandidatePIDs(
                    primaryPID: targetPID,
                    explicitPID: explicitPID,
                    windowBounds: res.targetWindowBounds,
                    at: pt,
                    allowedApps: ctx.allowedApps
                )
                if candPIDs.isEmpty {
                    let prefix = ctx.backgroundOnly ? "background_only" : "background"
                    throw HelperError(message: "\(prefix) \(ctx.action) requires a target window, app, pid, or ref")
                }
                if ctx.action == "click", flags.isEmpty,
                   let hit = tryBackgroundAXActionAcrossPIDs(pids: candPIDs, pt: pt, candidateActions: ["AXPress", "AXConfirm", "AXPick"])
                {
                    if let occ = bgOcc {
                        detail["occluded"] = true
                        detail["occluded_by"] = occ.toDict()
                    }
                    detail["background"] = true
                    detail["method"] = "ax_hit_press"
                    detail["ax_action"] = hit.action
                    detail["ax_pid"] = Int(hit.pid)
                    if hit.retried { detail["ax_retried"] = true }
                    detail["screen_point"] = ["x": round1(Double(pt.x)), "y": round1(Double(pt.y))]
                    return
                }
                if ctx.action == "right_click", flags.isEmpty,
                   let hit = tryBackgroundAXActionAcrossPIDs(pids: candPIDs, pt: pt, candidateActions: ["AXShowMenu"])
                {
                    if let occ = bgOcc {
                        detail["occluded"] = true
                        detail["occluded_by"] = occ.toDict()
                    }
                    detail["background"] = true
                    detail["method"] = "ax_show_menu"
                    detail["ax_action"] = hit.action
                    detail["ax_pid"] = Int(hit.pid)
                    if hit.retried { detail["ax_retried"] = true }
                    detail["screen_point"] = ["x": round1(Double(pt.x)), "y": round1(Double(pt.y))]
                    return
                }
                let pidDesc = candPIDs.map { String($0) }.joined(separator: ", ")
                let occNote = bgOcc.map { "; point is occluded by \($0.appName) (pid \($0.pid), window_id \($0.windowID))" } ?? ""
                let reason: String
                if ctx.action == "double_click" {
                    reason = "background double_click has no macOS Accessibility equivalent and macOS drops background CGEvent.postToPid mouse clicks"
                } else if !flags.isEmpty {
                    reason = "background \(ctx.action) with modifier keys has no macOS Accessibility equivalent and macOS drops background CGEvent.postToPid mouse clicks"
                } else {
                    reason = "background \(ctx.action) found no actionable Accessibility element at (\(round1(Double(pt.x))), \(round1(Double(pt.y)))) (checked pids [\(pidDesc)]); macOS drops background CGEvent.postToPid mouse clicks on AppKit and custom-drawn windows"
                }
                let guidance = ctx.backgroundOnly
                    ? "background_only blocks foreground HID input; use ui_inspect refs for native controls or disable background_only to allow foreground click with automatic focus/cursor restore"
                    : "retry with background=false (focus and cursor are restored automatically by default) or use ui_inspect refs for native controls"
                throw HelperError(message: "\(reason)\(occNote); \(guidance)")
            }

            if let pid = targetPID {
                let axWin: AXUIElement? = targetWID > 0 ? queryWindowByID(targetWID).flatMap { findAXWindow(for: $0) } : nil
                ctx.activateIfNeeded(pid, axWin, false)
            }
            // Fresh occlusion hit-test right before posting the foreground pointer event.
            let postOcc = try checkOcclusion(at: pt, targetPID: targetPID, targetWindowID: targetWID, background: false, allowedApps: ctx.allowedApps)
            if let occ = postOcc {
                detail["occluded"] = true
                detail["occluded_by"] = occ.toDict()
            }
            let button: CGMouseButton = (ctx.action == "right_click") ? .right : .left
            let count: Int64 = (ctx.action == "double_click") ? 2 : 1
            let holdMs = intParam(ctx.params["hold_ms"]) ?? 30
            postMouseClick(at: pt, button: button, clickCount: count, flags: flags, pid: targetPID, background: false, restoreCursor: ctx.restoreCursor, holdMs: holdMs)
            detail["background"] = false
            detail["foreground_required"] = true
            detail["method"] = "cg_hid"
            detail["screen_point"] = ["x": round1(Double(pt.x)), "y": round1(Double(pt.y))]

        case "drag":
            guard let (fx, fy, tx, ty) = normalizeDragEndpoints(ctx.params) else {
                throw HelperError(message: "drag requires either (from_x, from_y, to_x, to_y) or (x, y, dx, dy)")
            }
            let coordSpace = ((ctx.params["coord_space"] as? String) ?? "").lowercased()
            var cachedWin: WindowDTO?
            if hasExplicitWindowSelector(ctx.params) && coordSpace != "image" {
                cachedWin = try resolveTargetWindow(params: ctx.params, allowedApps: ctx.allowedApps)
            }
            var p1Params = ctx.params
            p1Params["x"] = fx; p1Params["y"] = fy
            var p2Params = ctx.params
            p2Params["x"] = tx; p2Params["y"] = ty
            let res1 = try resolveScreenPoint(params: p1Params, allowedApps: ctx.allowedApps, background: false, cachedWin: cachedWin)
            let res2 = try resolveScreenPoint(params: p2Params, allowedApps: ctx.allowedApps, background: false, cachedWin: cachedWin)
            let startPt = res1.point
            let endPt = res2.point
            let targetPID = res1.targetPID
            let targetWID = explicitWID > 0 ? explicitWID : res1.targetWindowID
            if targetWID > 0 { actedWindowID = targetWID }
            if let pid = targetPID {
                let axWin: AXUIElement? = targetWID > 0 ? queryWindowByID(targetWID).flatMap { findAXWindow(for: $0) } : nil
                ctx.activateIfNeeded(pid, axWin, ctx.explicitActivate ?? true)
            }
            if let occ = try checkOcclusion(at: startPt, targetPID: targetPID, targetWindowID: targetWID, background: false, allowedApps: ctx.allowedApps) {
                detail["occluded"] = true
                detail["occluded_by"] = occ.toDict()
            }
            let durationMs = min(max(intParam(ctx.params["duration_ms"]) ?? 250, 50), 3000)
            let prevLoc = CGEvent(source: nil)?.location
            CGEvent(mouseEventSource: nil, mouseType: .mouseMoved, mouseCursorPosition: startPt, mouseButton: .left)?.post(tap: .cghidEventTap)
            usleep(30_000)
            CGEvent(mouseEventSource: nil, mouseType: .leftMouseDown, mouseCursorPosition: startPt, mouseButton: .left)?.post(tap: .cghidEventTap)
            let steps = 12
            let stepSleep = UInt32((durationMs * 1000) / steps)
            for s in 1...steps {
                let t = CGFloat(s) / CGFloat(steps)
                let cur = CGPoint(x: startPt.x + (endPt.x - startPt.x) * t, y: startPt.y + (endPt.y - startPt.y) * t)
                CGEvent(mouseEventSource: nil, mouseType: .leftMouseDragged, mouseCursorPosition: cur, mouseButton: .left)?.post(tap: .cghidEventTap)
                usleep(stepSleep)
            }
            CGEvent(mouseEventSource: nil, mouseType: .leftMouseUp, mouseCursorPosition: endPt, mouseButton: .left)?.post(tap: .cghidEventTap)
            restoreCursorIfNeeded(prevLoc, enabled: ctx.restoreCursor)
            detail["background"] = false
            detail["foreground_required"] = true
            detail["method"] = "cg_hid_drag"
            detail["from"] = ["x": round1(Double(startPt.x)), "y": round1(Double(startPt.y))]
            detail["to"] = ["x": round1(Double(endPt.x)), "y": round1(Double(endPt.y))]

        case "scroll":
            let res = try resolveScreenPoint(params: ctx.params, allowedApps: ctx.allowedApps, background: ctx.background)
            let pt = res.point
            let targetPID = res.targetPID
            let targetWID = explicitWID > 0 ? explicitWID : res.targetWindowID
            if let refWarn = res.refWarning { detail["ref_warning"] = refWarn }
            if targetWID > 0 { actedWindowID = targetWID }
            let dx = Int32(intParam(ctx.params["dx"]) ?? 0)
            let dy = Int32(intParam(ctx.params["dy"]) ?? -5)

            var scrollPID = targetPID
            if let ep = explicitPID, ep > 0 {
                if let running = NSRunningApplication(processIdentifier: ep) {
                    let aName = running.localizedName ?? ""
                    let bName = running.bundleURL?.deletingPathExtension().lastPathComponent ?? aName
                    let bID = running.bundleIdentifier ?? ""
                    try ensureAppPermitted(appName: aName, bundleName: bName, bundleID: bID, allowedApps: ctx.allowedApps)
                }
                scrollPID = ep
            }

            if ctx.backgroundOnly && (scrollPID ?? 0) <= 0 {
                throw HelperError(message: "background_only scroll requires a target window, app, or ref")
            }
            let useBG = ctx.background && (scrollPID ?? 0) > 0
            if useBG, let pid = scrollPID {
                let bgOcc: TopWindowHit?
                if explicitWID > 0 && res.targetWindowID != explicitWID {
                    bgOcc = try checkOcclusion(at: pt, targetPID: targetPID, targetWindowID: explicitWID, background: true, allowedApps: ctx.allowedApps)
                } else {
                    bgOcc = res.occludedBy
                }
                if let occ = bgOcc {
                    detail["occluded"] = true
                    detail["occluded_by"] = occ.toDict()
                }
                if let ev = CGEvent(scrollWheelEvent2Source: nil, units: .line, wheelCount: 2, wheel1: dy, wheel2: dx, wheel3: 0) {
                    ev.location = pt
                    ev.postToPid(pid)
                }
                detail["background"] = true
                detail["method"] = "cg_pid_scroll"
                detail["scroll_pid"] = Int(pid)
                detail["delivery_note"] = "cg_pid_scroll delivery varies by app on macOS; verify with screenshot_after or retry with background=false if content did not scroll"
            } else {
                let prevLoc = CGEvent(source: nil)?.location
                if let pid = targetPID {
                    let axWin: AXUIElement? = targetWID > 0 ? queryWindowByID(targetWID).flatMap { findAXWindow(for: $0) } : nil
                    ctx.activateIfNeeded(pid, axWin, false)
                }
                if let occ = try checkOcclusion(at: pt, targetPID: targetPID, targetWindowID: targetWID, background: false, allowedApps: ctx.allowedApps) {
                    detail["occluded"] = true
                    detail["occluded_by"] = occ.toDict()
                }
                CGEvent(mouseEventSource: nil, mouseType: .mouseMoved, mouseCursorPosition: pt, mouseButton: .left)?.post(tap: .cghidEventTap)
                usleep(25_000)
                if let ev = CGEvent(scrollWheelEvent2Source: nil, units: .line, wheelCount: 2, wheel1: dy, wheel2: dx, wheel3: 0) {
                    ev.location = pt
                    ev.post(tap: .cghidEventTap)
                }
                restoreCursorIfNeeded(prevLoc, enabled: ctx.restoreCursor)
                detail["background"] = false
                detail["foreground_required"] = true
                detail["method"] = "cg_hid_scroll"
            }
            detail["dx"] = Int(dx)
            detail["dy"] = Int(dy)
            detail["screen_point"] = ["x": round1(Double(pt.x)), "y": round1(Double(pt.y))]

        default:
            break
        }
    }

    private func actText(_ ctx: ActContext, detail: inout [String: Any], actedWindowID: inout Int) throws {
        if ctx.action == "set_value" {
            guard let ref = (ctx.params["ref"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !ref.isEmpty else {
                throw HelperError(message: "set_value requires 'ref'")
            }
            let text = (ctx.params["text"] as? String) ?? ""
            let expectedWID = intParam(ctx.params["window_id"]) ?? 0
            let (entry, refWarn) = try lookupRef(ref, allowedApps: ctx.allowedApps, expectedWindowID: expectedWID)
            if let refWarn { detail["ref_warning"] = refWarn }
            if entry.windowID > 0 { actedWindowID = entry.windowID }
            if entry.secure || isSecureAXElement(entry.element) {
                throw HelperError(message: "refusing to modify secure password field \(ref)")
            }
            if axIsSettable(entry.element, kAXValueAttribute) {
                let err = AXUIElementSetAttributeValue(entry.element, kAXValueAttribute as CFString, text as CFTypeRef)
                if err != .success {
                    throw HelperError(message: "AXSetValue on \(ref) failed (code \(err.rawValue))")
                }
                detail["background"] = true
                detail["method"] = "ax_set_value"
                detail["ref"] = ref
                if (ctx.params["press_enter"] as? Bool) == true {
                    let confirmErr = AXUIElementPerformAction(entry.element, kAXConfirmAction as CFString)
                    if confirmErr != .success {
                        postKey(code: resolveKeyCode(for: "return") ?? 36, flags: [], pid: entry.pid, background: ctx.background)
                    }
                }
            } else {
                throw HelperError(message: "element \(ref) does not allow AXValue setting; use action='type' instead")
            }
            return
        }

        // action == "type"
        let text = (ctx.params["text"] as? String) ?? ""
        if text.isEmpty { throw HelperError(message: "type requires non-empty 'text'") }
        let method = ((ctx.params["method"] as? String) ?? "auto").lowercased()
        let clearFirst = (ctx.params["clear"] as? Bool) ?? false
        let pressEnter = (ctx.params["press_enter"] as? Bool) ?? false

        if ctx.backgroundOnly && method == "paste" {
            throw HelperError(message: "method='paste' modifies the global clipboard and is blocked in background_only mode; use method='auto' or action='set_value'")
        }

        var targetPID: pid_t?
        if let ref = (ctx.params["ref"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !ref.isEmpty {
            let expectedWID = intParam(ctx.params["window_id"]) ?? 0
            let (entry, refWarn) = try lookupRef(ref, allowedApps: ctx.allowedApps, expectedWindowID: expectedWID)
            if let refWarn { detail["ref_warning"] = refWarn }
            if entry.windowID > 0 { actedWindowID = entry.windowID }
            if entry.secure || isSecureAXElement(entry.element) {
                throw HelperError(message: "refusing to type into secure password field \(ref)")
            }
            targetPID = entry.pid
            let elRole = axString(entry.element, kAXRoleAttribute) ?? ""
            let allowAXSet = method == "auto" && axIsSettable(entry.element, kAXValueAttribute) && (!text.contains("\n") || elRole == "AXTextArea")
            if allowAXSet {
                let finalText: String
                if clearFirst {
                    finalText = text
                } else if let cur = axString(entry.element, kAXValueAttribute), !cur.isEmpty {
                    finalText = cur + text
                } else {
                    finalText = text
                }
                if AXUIElementSetAttributeValue(entry.element, kAXValueAttribute as CFString, finalText as CFTypeRef) == .success {
                    if pressEnter {
                        if AXUIElementPerformAction(entry.element, kAXConfirmAction as CFString) != .success {
                            postKey(code: resolveKeyCode(for: "return") ?? 36, flags: [], pid: entry.pid, background: ctx.background)
                        }
                    }
                    detail["background"] = true
                    detail["method"] = "ax_set_value"
                    detail["ref"] = ref
                    return
                }
            }
            if !clearFirst && method == "auto" && axIsSettable(entry.element, kAXSelectedTextAttribute) {
                if AXUIElementSetAttributeValue(entry.element, kAXSelectedTextAttribute as CFString, text as CFTypeRef) == .success {
                    if pressEnter {
                        if AXUIElementPerformAction(entry.element, kAXConfirmAction as CFString) != .success {
                            postKey(code: resolveKeyCode(for: "return") ?? 36, flags: [], pid: entry.pid, background: ctx.background)
                        }
                    }
                    detail["background"] = true
                    detail["method"] = "ax_selected_text"
                    detail["ref"] = ref
                    return
                }
            }
            ctx.activateIfNeeded(entry.pid, nil, false)
            let focusErr = AXUIElementSetAttributeValue(entry.element, kAXFocusedAttribute as CFString, kCFBooleanTrue)
            if !ctx.background, let frame = axFrame(entry.element) {
                let pt = CGPoint(x: frame.midX, y: frame.midY)
                if let occ = try checkOcclusion(at: pt, targetPID: entry.pid, targetWindowID: entry.windowID, background: false, allowedApps: ctx.allowedApps) {
                    detail["occluded"] = true
                    detail["occluded_by"] = occ.toDict()
                }
                postMouseClick(at: pt, button: .left, clickCount: 1, flags: [], pid: entry.pid, background: false, restoreCursor: ctx.restoreCursor)
            } else if ctx.background && focusErr != .success {
                _ = performPrimaryAXAction(entry.element)
            }
        } else if ctx.params["x"] != nil && ctx.params["y"] != nil {
            let explicitWID = intParam(ctx.params["window_id"]) ?? 0
            let explicitPID: pid_t? = intParam(ctx.params["pid"]).flatMap { $0 > 0 ? pid_t($0) : nil }
            let res = try resolveScreenPoint(params: ctx.params, allowedApps: ctx.allowedApps, background: ctx.background)
            let pt = res.point
            let pid = res.targetPID
            let targetWID = explicitWID > 0 ? explicitWID : res.targetWindowID
            if let refWarn = res.refWarning { detail["ref_warning"] = refWarn }
            if targetWID > 0 { actedWindowID = targetWID }
            targetPID = pid
            if ctx.backgroundOnly && (pid ?? 0) <= 0 && (explicitPID ?? 0) <= 0 {
                throw HelperError(message: "background_only type requires a target window, app, or ref")
            }
            if let pid, pid > 0, isSecureElementAtPoint(pid: pid, pt: pt) {
                throw HelperError(message: "refusing to type into secure password field at (\(round1(Double(pt.x))), \(round1(Double(pt.y))))")
            }
            if ctx.background {
                let candPIDs = try collectAXCandidatePIDs(
                    primaryPID: pid,
                    explicitPID: explicitPID,
                    windowBounds: res.targetWindowBounds,
                    at: pt,
                    allowedApps: ctx.allowedApps
                )
                if let hit = tryBackgroundAXActionAcrossPIDs(pids: candPIDs, pt: pt, candidateActions: ["AXPress", "AXConfirm", "AXPick"]) {
                    targetPID = hit.pid
                    detail["focus_method"] = "ax_hit_press"
                    detail["ax_pid"] = Int(hit.pid)
                    if hit.retried { detail["ax_retried"] = true }
                } else {
                    let occNote = res.occludedBy.map { "; point is occluded by \($0.appName) (pid \($0.pid), window_id \($0.windowID))" } ?? ""
                    let guidance = ctx.backgroundOnly
                        ? "background_only blocks foreground click; omit x/y to type at the current caret or use ref/set_value"
                        : "retry with background=false to move the caret via click, or omit x/y to type at the current caret in the background"
                    throw HelperError(message: "background type at (\(round1(Double(pt.x))), \(round1(Double(pt.y)))) could not focus an Accessibility element (macOS drops background CGEvent.postToPid clicks)\(occNote); \(guidance)")
                }
            } else {
                if let pid {
                    let axWin: AXUIElement? = targetWID > 0 ? queryWindowByID(targetWID).flatMap { findAXWindow(for: $0) } : nil
                    ctx.activateIfNeeded(pid, axWin, false)
                }
                if let occ = try checkOcclusion(at: pt, targetPID: pid, targetWindowID: targetWID, background: false, allowedApps: ctx.allowedApps) {
                    detail["occluded"] = true
                    detail["occluded_by"] = occ.toDict()
                }
                postMouseClick(at: pt, button: .left, clickCount: 1, flags: [], pid: pid, background: false, restoreCursor: ctx.restoreCursor)
            }
        } else if hasExplicitWindowSelector(ctx.params) {
            let win = try resolveTargetWindow(params: ctx.params, allowedApps: ctx.allowedApps)
            targetPID = win.pid
            actedWindowID = win.window_id
            ctx.activateIfNeeded(win.pid, nil, false)
        } else if ctx.backgroundOnly {
            throw HelperError(message: "background_only type requires ref, window_id, app, or pid so text is never sent to the user's active window")
        } else if let win = try? resolveTargetWindow(params: ctx.params, allowedApps: ctx.allowedApps) {
            targetPID = win.pid
            actedWindowID = win.window_id
            ctx.activateIfNeeded(win.pid, nil, false)
        }

        if targetPID == nil {
            if ctx.backgroundOnly {
                throw HelperError(message: "background_only type requires a target window, app, or ref")
            }
            try ensureFrontmostPermitted(allowedApps: ctx.allowedApps)
        }

        // Live act-time check against typing into a currently focused password field.
        if isFocusedElementSecure(pid: targetPID) {
            throw HelperError(message: "refusing to type into focused secure password field")
        }

        let useBG = ctx.background && (targetPID ?? 0) > 0
        if clearFirst {
            let aCode = resolveKeyCode(for: "a") ?? 0
            let bsCode = resolveKeyCode(for: "backspace") ?? 51
            postKey(code: aCode, flags: .maskCommand, pid: targetPID, background: useBG)
            usleep(30_000)
            postKey(code: bsCode, flags: [], pid: targetPID, background: useBG)
            usleep(30_000)
        }

        let usePaste = method == "paste" || (!useBG && method == "auto" && (text.contains("\n") || text.count > 40))
        if usePaste {
            pasteTextPreservingClipboard(text, pid: targetPID, background: useBG)
            detail["method"] = "paste"
        } else {
            postUnicodeText(text, pid: targetPID, background: useBG)
            detail["method"] = "unicode_keystrokes"
        }
        detail["background"] = useBG
        if !useBG { detail["foreground_required"] = true }
        if pressEnter {
            usleep(40_000)
            postKey(code: resolveKeyCode(for: "return") ?? 36, flags: [], pid: targetPID, background: useBG)
        }
    }

    private func actKeyboard(_ ctx: ActContext, detail: inout [String: Any], actedWindowID: inout Int) throws {
        let keys = (ctx.params["keys"] as? [String]) ?? []
        guard !keys.isEmpty else { throw HelperError(message: "hotkey requires non-empty 'keys' array") }
        var targetPID: pid_t?
        if hasExplicitWindowSelector(ctx.params) {
            let win = try resolveTargetWindow(params: ctx.params, allowedApps: ctx.allowedApps)
            targetPID = win.pid
            actedWindowID = win.window_id
        } else if ctx.backgroundOnly {
            throw HelperError(message: "background_only hotkey requires window_id, app, or pid so keystrokes are never sent to the user's active window")
        } else {
            try ensureFrontmostPermitted(allowedApps: ctx.allowedApps)
        }
        var flags: CGEventFlags = []
        var keyCode: CGKeyCode?
        var primaryKeyName = ""
        for rawKey in keys {
            let k = rawKey.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            if let f = parseModifierFlag(k) {
                flags.insert(f)
            } else if let c = resolveKeyCode(for: k) {
                keyCode = c
                primaryKeyName = k
            } else {
                throw HelperError(message: "unsupported key \(rawKey)")
            }
        }
        guard let code = keyCode else {
            throw HelperError(message: "hotkey requires a non-modifier key")
        }
        detail["keys"] = keys
        if ctx.background, let pid = targetPID, pid > 0,
           let menuTitle = tryTriggerMenuShortcut(pid: pid, key: primaryKeyName, keyCode: code, flags: flags)
        {
            detail["background"] = true
            detail["method"] = "ax_menu_shortcut"
            detail["menu_item"] = menuTitle
            return
        }
        if let pid = targetPID {
            ctx.activateIfNeeded(pid, nil, false)
        }
        let useBG = ctx.background && (targetPID ?? 0) > 0
        postKey(code: code, flags: flags, pid: targetPID, background: useBG)
        detail["background"] = useBG
        if !useBG { detail["foreground_required"] = true }
        detail["method"] = useBG ? "cg_pid_key" : "cg_hid_key"
    }

    private func actWait(_ ctx: ActContext, detail: inout [String: Any], resolvedWindow: inout WindowDTO?) throws {
        var pollWin: WindowDTO?
        if hasExplicitWindowSelector(ctx.params) {
            pollWin = try resolveTargetWindow(params: ctx.params, allowedApps: ctx.allowedApps)
            resolvedWindow = pollWin
        }
        let query = ((ctx.params["wait_for_query"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if !query.isEmpty {
            let until = ((ctx.params["wait_until"] as? String) ?? "present").lowercased()
            let timeoutMs = min(max(intParam(ctx.params["timeout_ms"]) ?? 5000, 200), 15000)
            let deadline = Date().addingTimeInterval(Double(timeoutMs) / 1000.0)
            let win = try pollWin ?? resolveTargetWindow(params: ctx.params, allowedApps: ctx.allowedApps)
            resolvedWindow = win
            var matched = false
            var lastCount = 0
            while Date() < deadline {
                var qParams = ctx.params
                qParams["query"] = query
                qParams["max_nodes"] = 1
                qParams["max_visited"] = 1500
                qParams["record_snapshot"] = false
                if let res = try? inspectWindow(win, params: qParams), let cnt = res["node_count"] as? Int {
                    lastCount = cnt
                    if (until == "gone" && cnt == 0) || (until != "gone" && cnt > 0) {
                        matched = true
                        break
                    }
                }
                usleep(150_000)
            }
            detail["matched"] = matched
            detail["node_count"] = lastCount
            if !matched {
                throw HelperError(message: "timed out waiting for query \(query) to become \(until)")
            }
        } else {
            let ms = min(max(intParam(ctx.params["wait_ms"]) ?? 500, 10), 10000)
            usleep(UInt32(ms * 1000))
            detail["waited_ms"] = ms
        }
    }

    private func opAct(params: [String: Any]) throws -> [String: Any] {
        try requireAccessibility()
        let action = ((params["action"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if action.isEmpty {
            throw HelperError(message: "action is required; valid actions: \(CUAHelper.validActions.joined(separator: ", "))")
        }

        let allowedApps = try parseAllowedAppsPolicy(params)
        let backgroundOnly = (params["background_only"] as? Bool) ?? false
        let explicitActivate = params["activate"] as? Bool
        let explicitBackground = params["background"] as? Bool
        let restoreCursor = (params["restore_cursor"] as? Bool) ?? true
        let fallbackClick = (params["fallback_click"] as? Bool) ?? true

        if backgroundOnly {
            if action == "activate" || action == "raise" {
                throw HelperError(message: "action '\(action)' requires foreground activation, which is blocked in background_only mode")
            }
            if action == "drag" || action == "move" {
                throw HelperError(message: "action '\(action)' requires physical mouse/foreground input, which is blocked in background_only mode")
            }
            if explicitActivate == true || explicitBackground == false {
                throw HelperError(message: "foreground activation (activate=true / background=false) is blocked in background_only mode")
            }
        }

        let background: Bool
        if backgroundOnly {
            background = true
        } else if let b = explicitBackground {
            background = b
        } else if let act = explicitActivate {
            background = !act
        } else {
            background = true
        }

        let shouldActivate: Bool
        if backgroundOnly {
            shouldActivate = false
        } else if let act = explicitActivate {
            shouldActivate = act
        } else {
            shouldActivate = !background
        }

        let restoreFocusDefault = (action != "activate" && action != "raise" && action != "open_app")
        let restoreFocus = (params["restore_focus"] as? Bool) ?? restoreFocusDefault
        let previousFrontPID = currentFrontmostPID()
        var activatedTargetPID: pid_t?
        var didRestoreFocus = false

        func activateIfNeeded(pid: pid_t, axWin: AXUIElement? = nil, force: Bool = false) {
            guard !backgroundOnly, (force || shouldActivate) else { return }
            if previousFrontPID != pid {
                activateApp(pid: pid, axWin: axWin)
                activatedTargetPID = pid
            } else if let axWin {
                _ = AXUIElementPerformAction(axWin, kAXRaiseAction as CFString)
                usleep(60_000)
            }
        }

        @discardableResult
        func maybeRestoreFocus() -> Bool {
            guard !didRestoreFocus, restoreFocus, let actPID = activatedTargetPID else { return false }
            didRestoreFocus = true
            return restoreFrontmostApp(previousPID: previousFrontPID, activatedPID: actPID)
        }
        defer { _ = maybeRestoreFocus() }

        let actCtx = ActContext(
            params: params,
            action: action,
            allowedApps: allowedApps,
            backgroundOnly: backgroundOnly,
            background: background,
            shouldActivate: shouldActivate,
            explicitActivate: explicitActivate,
            restoreCursor: restoreCursor,
            fallbackClick: fallbackClick,
            activateIfNeeded: activateIfNeeded
        )

        var detail: [String: Any] = ["action": action, "background": background]
        var resolvedWindow: WindowDTO?
        var actedWindowID: Int = intParam(params["window_id"]) ?? 0
        if actedWindowID == 0, ((params["coord_space"] as? String) ?? "").lowercased() == "image", let shot = lastShot, shot.windowID > 0 {
            actedWindowID = shot.windowID
        }

        switch action {
        case "activate", "raise", "move_window", "resize_window", "minimize_window", "unminimize_window", "close_window":
            try actWindow(actCtx, detail: &detail, resolvedWindow: &resolvedWindow)
            if let w = resolvedWindow { actedWindowID = w.window_id }

        case "open_app", "quit_app":
            try actAppLifecycle(actCtx, detail: &detail)

        case "press":
            guard let ref = (params["ref"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !ref.isEmpty else {
                throw HelperError(message: "press requires 'ref'")
            }
            let expectedWID = intParam(params["window_id"]) ?? 0
            let (entry, refWarn) = try lookupRef(ref, allowedApps: allowedApps, expectedWindowID: expectedWID)
            if let refWarn { detail["ref_warning"] = refWarn }
            if entry.windowID > 0 { actedWindowID = entry.windowID }
            let (ok, axMethod, err) = performPrimaryAXAction(entry.element)
            if ok {
                detail["background"] = true
                detail["method"] = axMethod
                detail["ref"] = ref
            } else if fallbackClick, let frame = axFrame(entry.element) {
                let pt = CGPoint(x: frame.midX, y: frame.midY)
                if background {
                    let candPIDs = try collectAXCandidatePIDs(
                        primaryPID: entry.pid,
                        explicitPID: nil,
                        windowBounds: entry.windowBounds.width > 0 ? entry.windowBounds : nil,
                        at: pt,
                        allowedApps: allowedApps
                    )
                    if let hit = tryBackgroundAXActionAcrossPIDs(pids: candPIDs, pt: pt, candidateActions: ["AXPress", "AXConfirm", "AXPick"]) {
                        detail["background"] = true
                        detail["method"] = "ax_hit_press"
                        detail["ax_action"] = hit.action
                        detail["ax_pid"] = Int(hit.pid)
                        if hit.retried { detail["ax_retried"] = true }
                        detail["ref"] = ref
                        detail["screen_point"] = ["x": round1(Double(pt.x)), "y": round1(Double(pt.y))]
                    } else {
                        let guidance = backgroundOnly
                            ? "background_only blocks foreground fallback click; disable background_only to allow foreground click"
                            : "retry with background=false to allow foreground fallback click (focus and cursor are restored automatically)"
                        throw HelperError(message: "AXPress on \(ref) failed (code \(err.rawValue)) and macOS drops background CGEvent.postToPid fallback clicks; \(guidance)")
                    }
                } else {
                    let axWin: AXUIElement? = entry.windowID > 0 ? queryWindowByID(entry.windowID).flatMap { findAXWindow(for: $0) } : nil
                    activateIfNeeded(pid: entry.pid, axWin: axWin, force: false)
                    if let occ = try checkOcclusion(at: pt, targetPID: entry.pid, targetWindowID: entry.windowID, background: false, allowedApps: allowedApps) {
                        detail["occluded"] = true
                        detail["occluded_by"] = occ.toDict()
                    }
                    postMouseClick(at: pt, button: .left, clickCount: 1, flags: [], pid: entry.pid, background: false, restoreCursor: restoreCursor)
                    detail["background"] = false
                    detail["foreground_required"] = true
                    detail["method"] = "fallback_click"
                    detail["ref"] = ref
                    detail["screen_point"] = ["x": round1(Double(pt.x)), "y": round1(Double(pt.y))]
                }
            } else {
                throw HelperError(message: "AXPress on \(ref) failed (code \(err.rawValue))")
            }

        case "focus":
            guard let ref = (params["ref"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !ref.isEmpty else {
                throw HelperError(message: "focus requires 'ref'")
            }
            let expectedWID = intParam(params["window_id"]) ?? 0
            let (entry, refWarn) = try lookupRef(ref, allowedApps: allowedApps, expectedWindowID: expectedWID)
            if let refWarn { detail["ref_warning"] = refWarn }
            if entry.windowID > 0 { actedWindowID = entry.windowID }
            activateIfNeeded(pid: entry.pid)
            _ = AXUIElementSetAttributeValue(entry.element, kAXFocusedAttribute as CFString, kCFBooleanTrue)
            detail["method"] = "ax_focus"
            detail["ref"] = ref

        case "menu":
            let win = try resolveTargetWindow(params: params, allowedApps: allowedApps)
            resolvedWindow = win
            actedWindowID = win.window_id
            let menuPath = (params["menu_path"] as? [String]) ?? []
            try triggerMenuPath(pid: win.pid, path: menuPath)
            detail["background"] = true
            detail["method"] = "ax_menu"
            detail["menu_path"] = menuPath

        case "click", "double_click", "right_click", "move", "drag", "scroll":
            try actPointer(actCtx, detail: &detail, actedWindowID: &actedWindowID)

        case "set_value", "type":
            try actText(actCtx, detail: &detail, actedWindowID: &actedWindowID)

        case "hotkey":
            try actKeyboard(actCtx, detail: &detail, actedWindowID: &actedWindowID)

        case "wait":
            try actWait(actCtx, detail: &detail, resolvedWindow: &resolvedWindow)
            if let w = resolvedWindow { actedWindowID = w.window_id }

        default:
            let hint = action == "key" ? " (did you mean 'hotkey'?)" : ""
            throw HelperError(message: "unsupported action '\(action)'\(hint); valid actions: \(CUAHelper.validActions.joined(separator: ", "))")
        }

        if action != "wait" {
            let settleMs = min(max(intParam(params["wait_ms"]) ?? 120, 0), 5000)
            if settleMs > 0 {
                usleep(UInt32(settleMs * 1000))
            }
        }

        if restoreFocus && activatedTargetPID != nil {
            if maybeRestoreFocus() {
                detail["focus_restored"] = true
            }
        }

        var postParams = params
        if actedWindowID > 0 {
            postParams["window_id"] = actedWindowID
            postParams.removeValue(forKey: "pid")
            postParams.removeValue(forKey: "app")
            if let rw = resolvedWindow, rw.window_id != actedWindowID {
                resolvedWindow = nil
            }
        }
        // Re-fetch window frame once after move/resize so post-action inspect/screenshot sees fresh bounds.
        if action == "move_window" || action == "resize_window" || action == "unminimize_window" {
            resolvedWindow = actedWindowID > 0 ? queryWindowByID(actedWindowID) : nil
        }
        if (params["inspect_after"] as? Bool) == true {
            let snap: [String: Any]
            if let win = resolvedWindow {
                snap = try inspectWindow(win, params: postParams)
            } else {
                snap = try opInspect(params: postParams)
            }
            detail["inspect"] = snap
        }
        if (params["screenshot_after"] as? Bool) == true {
            let shot = try opScreenshot(params: postParams, resolvedWindow: resolvedWindow)
            detail["screenshot"] = shot
        }
        return detail
    }

    // MARK: - Keyboard Layout & Keycode Resolution

    private func loadLayoutMapFromTIS() -> (String, [String: CGKeyCode]) {
        func extractData(from source: TISInputSource) -> (String, Data)? {
            let id: String = {
                if let rawID = TISGetInputSourceProperty(source, kTISPropertyInputSourceID) {
                    return Unmanaged<CFString>.fromOpaque(rawID).takeUnretainedValue() as String
                }
                return ""
            }()
            guard let rawLayout = TISGetInputSourceProperty(source, kTISPropertyUnicodeKeyLayoutData) else {
                return nil
            }
            let data = Unmanaged<CFData>.fromOpaque(rawLayout).takeUnretainedValue() as Data
            return (id, data)
        }

        var chosen: (String, Data)?
        if let cur = TISCopyCurrentKeyboardLayoutInputSource()?.takeRetainedValue() {
            chosen = extractData(from: cur)
        }
        if chosen == nil, let ascii = TISCopyCurrentASCIICapableKeyboardLayoutInputSource()?.takeRetainedValue() {
            chosen = extractData(from: ascii)
        }
        guard let (layoutID, layoutData) = chosen else {
            return ("", [:])
        }
        if !layoutID.isEmpty && layoutID == cachedLayoutID && !cachedLayoutMap.isEmpty {
            return (cachedLayoutID, cachedLayoutMap)
        }

        var map: [String: CGKeyCode] = [:]
        layoutData.withUnsafeBytes { rawBuf in
            guard let ptr = rawBuf.bindMemory(to: UCKeyboardLayout.self).baseAddress else { return }
            let kbType = UInt32(LMGetKbdType())
            for code in 0..<128 {
                var deadKeyState: UInt32 = 0
                var chars: [UniChar] = [0, 0, 0, 0]
                var actualLen: Int = 0
                let status = UCKeyTranslate(
                    ptr,
                    UInt16(code),
                    UInt16(kUCKeyActionDisplay),
                    0,
                    kbType,
                    OptionBits(kUCKeyTranslateNoDeadKeysMask),
                    &deadKeyState,
                    chars.count,
                    &actualLen,
                    &chars
                )
                if status == noErr && actualLen == 1 {
                    let scalar = chars[0]
                    if scalar >= 0x21 && scalar <= 0x7E {
                        let s = String(utf16CodeUnits: chars, count: 1).lowercased()
                        if map[s] == nil {
                            map[s] = CGKeyCode(code)
                        }
                    }
                }
            }
        }
        cachedLayoutID = layoutID
        cachedLayoutMap = map
        return (layoutID, map)
    }

    private func virtualKeyCode(for key: String) -> CGKeyCode? {
        CUAHelper.ansiKeyCodeMap[key.lowercased()]
    }

    private func resolveKeyCode(for key: String) -> CGKeyCode? {
        let lower = key.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if lower.count == 1 {
            let (_, layoutMap) = loadLayoutMapFromTIS()
            if let mapped = layoutMap[lower] {
                return mapped
            }
        }
        return CUAHelper.ansiKeyCodeMap[lower]
    }

    // MARK: - Self-Test (executed by cua_darwin_test.go on macOS CI)

    private func opSelfTest() throws -> [String: Any] {
        var checks: [String] = []
        func assertCheck(_ cond: Bool, _ name: String) throws {
            if !cond {
                throw HelperError(message: "selftest failed: \(name)")
            }
            checks.append(name)
        }

        // 1. Keycode map (including delete/backspace, f13-f20, capslock, kp_enter).
        try assertCheck(virtualKeyCode(for: "backspace") == 51, "vk_backspace")
        try assertCheck(virtualKeyCode(for: "delete") == 51, "vk_delete_macos")
        try assertCheck(virtualKeyCode(for: "forwarddelete") == 117, "vk_forwarddelete")
        try assertCheck(virtualKeyCode(for: "f13") == 105 && virtualKeyCode(for: "f20") == 90, "vk_f13_f20")
        try assertCheck(virtualKeyCode(for: "capslock") == 57 && virtualKeyCode(for: "kp_enter") == 76, "vk_capslock_kp_enter")
        try assertCheck(resolveKeyCode(for: "a") != nil && resolveKeyCode(for: "v") != nil, "tis_resolve_av")

        // 2. Truncation, role_root normalization & blocklist / allowlist checks (including CoreServicesUIAgent).
        try assertCheck(truncateText("   ") == nil, "truncate_blank")
        try assertCheck(truncateText("abcdef", limit: 4) == "abcd...", "truncate_ellipsis")
        let longText = String(repeating: "x", count: 500)
        try assertCheck(truncateText(longText, limit: 600) == longText, "truncate_custom_limit_untruncated")
        try assertCheck(normalizeRoleRoot(roleRoot: "web", webOnly: false) == "AXWebArea", "role_root_web_alias")
        try assertCheck(normalizeRoleRoot(roleRoot: "Document", webOnly: false) == "AXWebArea", "role_root_document_alias")
        try assertCheck(normalizeRoleRoot(roleRoot: "", webOnly: true) == "AXWebArea", "role_root_web_only")
        try assertCheck(normalizeRoleRoot(roleRoot: "AXScrollArea", webOnly: false) == "AXScrollArea", "role_root_custom")
        try assertCheck(normalizeRoleRoot(roleRoot: "", webOnly: false) == nil, "role_root_none")
        try assertCheck(isBlockedApp(appName: "CoreServicesUIAgent", bundleName: "", bundleID: ""), "block_coreservices_name")
        try assertCheck(isBlockedApp(appName: "", bundleName: "", bundleID: "com.apple.coreservices.uiagent"), "block_coreservices_bundle")
        try assertCheck(!isAppPermitted(appName: "Safari", bundleName: "Safari", bundleID: "com.apple.Safari", allowedApps: ["calculator"]), "allowlist_blocks_safari")
        try assertCheck(isAppPermitted(appName: "Calculator", bundleName: "Calculator", bundleID: "com.apple.calculator", allowedApps: ["calculator"]), "allowlist_permits_calculator")

        // 3. Policy absent vs empty distinction.
        var missingThrew = false
        do { _ = try parseAllowedAppsPolicy([:], required: true) } catch { missingThrew = true }
        try assertCheck(missingThrew, "policy_absent_fails_closed")
        let emptyAllowed = try parseAllowedAppsPolicy(["allowed_apps": []], required: true)
        try assertCheck(emptyAllowed.isEmpty, "policy_empty_array_unrestricted")

        // 4. Display scale & region-to-pixel crop mapping.
        let fakeDisplays = [
            DisplayDTO(id: 1, x: 0, y: 0, width: 1440, height: 900, scale: 2.0, main: true),
            DisplayDTO(id: 2, x: 1440, y: 0, width: 1920, height: 1080, scale: 1.0, main: false)
        ]
        try assertCheck(displayScale(for: CGRect(x: 100, y: 100, width: 400, height: 300), displays: fakeDisplays) == 2.0, "display_scale_main")
        try assertCheck(displayScale(for: CGRect(x: 1600, y: 100, width: 400, height: 300), displays: fakeDisplays) == 1.0, "display_scale_secondary")
        let crop = computeCropRect(
            region: CGRect(x: 50, y: 100, width: 200, height: 150),
            imgWidth: 1000,
            imgHeight: 800,
            logicalBounds: CGRect(x: 10, y: 20, width: 500, height: 400)
        )
        try assertCheck(crop != nil && crop!.cropPixels == CGRect(x: 100, y: 200, width: 400, height: 300), "crop_rect_mapping")

        // 5. Node-keep heuristic, drag aliases, modifiers, and direct DTO serialization.
        try assertCheck(shouldKeepNode(role: "AXButton", subrole: nil, title: "Save", desc: nil, val: nil, placeholder: nil, editable: false, actions: ["AXPress"], interactiveOnly: true, parentLabel: nil, query: "save"), "keep_button_query")
        try assertCheck(!shouldKeepNode(role: "AXStaticText", subrole: nil, title: "Save", desc: nil, val: nil, placeholder: nil, editable: false, actions: [], interactiveOnly: false, parentLabel: "Save", query: ""), "drop_duplicate_static_text")
        try assertCheck(!shouldKeepNode(role: "AXGroup", subrole: nil, title: nil, desc: nil, val: nil, placeholder: nil, editable: false, actions: ["AXShowMenu"], interactiveOnly: false, parentLabel: nil, query: ""), "drop_unlabeled_container")

        let dragFromDelta = normalizeDragEndpoints(["x": 100.0, "y": 200.0, "dx": 50.0, "dy": -30.0])
        try assertCheck(dragFromDelta != nil && dragFromDelta!.tx == 150.0 && dragFromDelta!.ty == 170.0, "drag_xy_delta")
        let mods = parseModifiers(["cmd", "shift"])
        try assertCheck(mods.contains(.maskCommand) && mods.contains(.maskShift), "parse_modifiers")

        let nodeDict = UINodeDTO(ref: "s1:e1", role: "AXButton", title: "OK", depth: 1).toDict()
        try assertCheck((nodeDict["ref"] as? String) == "s1:e1" && (nodeDict["role"] as? String) == "AXButton", "dto_direct_todict")

        // 6. Bogus in-window AXMenuBar hit filtering and co-located renderer overlap detection.
        try assertCheck(shouldSkipAXHitRole("AXMenuBar", at: CGPoint(x: 200, y: 120)), "skip_menubar_below_top")
        try assertCheck(shouldSkipAXHitRole("AXMenuBarItem", at: CGPoint(x: 200, y: 80)), "skip_menubar_item_below_top")
        try assertCheck(!shouldSkipAXHitRole("AXMenuBar", at: CGPoint(x: 200, y: 12)), "allow_real_menubar_top")
        try assertCheck(!shouldSkipAXHitRole("AXButton", at: CGPoint(x: 200, y: 120)), "allow_button_in_window")
        try assertCheck(windowBoundsOverlap(CGRect(x: 100, y: 100, width: 414, height: 736), CGRect(x: 100, y: 100, width: 414, height: 736)), "overlap_same_bounds")
        try assertCheck(!windowBoundsOverlap(CGRect(x: 100, y: 100, width: 414, height: 736), CGRect(x: 600, y: 100, width: 414, height: 736)), "overlap_disjoint_bounds")

        return ["ok": true, "checks": checks]
    }

    // MARK: - Utilities

    private func intParam(_ v: Any?) -> Int? {
        if let i = v as? Int { return i }
        if let d = v as? Double { return Int(d) }
        if let n = v as? NSNumber { return n.intValue }
        return nil
    }

    private func doubleParam(_ v: Any?) -> Double? {
        if let d = v as? Double { return d }
        if let i = v as? Int { return Double(i) }
        if let n = v as? NSNumber { return n.doubleValue }
        return nil
    }

    private func round1(_ v: Double) -> Double {
        (v * 10.0).rounded() / 10.0
    }

    private func round4(_ v: Double) -> Double {
        (v * 10000.0).rounded() / 10000.0
    }
}

CUAHelper().run()
