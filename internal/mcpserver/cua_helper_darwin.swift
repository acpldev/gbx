import AppKit
import ApplicationServices
import Carbon.HIToolbox
import CoreGraphics
import CoreText
import Darwin
import Foundation
import ImageIO
import ScreenCaptureKit
import UniformTypeIdentifiers
import Vision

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
    var z_order: Int?
    var occluded_by: TopWindowHit?
    var bounds: RectDTO
    var display_scale: Double

    func toDict() -> [String: Any] {
        var d: [String: Any] = [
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
        if let z_order { d["z_order"] = z_order }
        if let occluded_by { d["occluded_by"] = occluded_by.toDict() }
        return d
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
    let scope: String
    let element: AXUIElement
    let pid: pid_t
    let appName: String
    let bundleName: String
    let bundleID: String
    let windowID: Int
    let windowBounds: CGRect
    let role: String
    let subrole: String?
    let label: String?
    let frame: CGRect?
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
    let bounds: CGRect
    let layer: Int

    func toDict() -> [String: Any] {
        [
            "window_id": windowID,
            "pid": Int(pid),
            "app": appName,
            "bundle_id": bundleID
        ]
    }
}

private typealias AXUIElementGetWindowFn = @convention(c) (AXUIElement, UnsafeMutablePointer<CGWindowID>) -> AXError

private let axUIElementGetWindowSym: AXUIElementGetWindowFn? = {
    guard let sym = dlsym(UnsafeMutableRawPointer(bitPattern: -2), "_AXUIElementGetWindow") else {
        return nil
    }
    return unsafeBitCast(sym, to: AXUIElementGetWindowFn.self)
}()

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
    private var latestSnapshotByWindow: [Int: Int] = [:]
    private var latestSnapshotByScope: [String: Int] = [:]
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
        "type", "hotkey", "key", "wait"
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
        kAXEnabledAttribute as CFString,
        kAXHelpAttribute as CFString,
        kAXRoleDescriptionAttribute as CFString,
        "AXIdentifier" as CFString
    ] as CFArray

    private static let frameBatchAttrs: CFArray = [
        kAXPositionAttribute as CFString,
        kAXSizeAttribute as CFString
    ] as CFArray

    private static let secureBatchAttrs: CFArray = [
        kAXRoleAttribute as CFString,
        kAXSubroleAttribute as CFString
    ] as CFArray

    private static let liveRefBatchAttrs: CFArray = [
        kAXRoleAttribute as CFString,
        kAXSubroleAttribute as CFString,
        kAXTitleAttribute as CFString,
        kAXDescriptionAttribute as CFString,
        kAXWindowAttribute as CFString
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

    private func handleRequestLine(_ line: String) {
        let trimmed = line.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty {
            return
        }
        pumpMainRunLoop()
        guard let data = trimmed.data(using: .utf8),
              let req = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let op = req["op"] as? String
        else {
            emitError("invalid JSON request")
            return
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

    func run() {
        // Keep the main thread pumping CFRunLoop while a dedicated background thread
        // blocks on stdin readLine(). Blocking the main thread directly in readLine()
        // prevents DispatchQueue.main and CFRunLoop sources (AppKit, NSWorkspace,
        // CoreGraphics, XPC callbacks) from draining while idle, causing unbounded
        // memory growth in long-lived helpers.
        guard let mainRL = CFRunLoopGetMain() else {
            while let line = readLine(strippingNewline: true) {
                autoreleasepool {
                    self.handleRequestLine(line)
                }
            }
            return
        }
        var sourceCtx = CFRunLoopSourceContext()
        let keepAliveSource = CFRunLoopSourceCreate(kCFAllocatorDefault, 0, &sourceCtx)
        if let keepAliveSource {
            CFRunLoopAddSource(mainRL, keepAliveSource, .defaultMode)
        }

        let shouldExit = LockedBox<Bool>(false)
        let reader = Thread { [self] in
            while let line = readLine(strippingNewline: true) {
                autoreleasepool {
                    DispatchQueue.main.sync {
                        autoreleasepool {
                            self.handleRequestLine(line)
                        }
                    }
                }
            }
            // Deliver exit transition through the main queue so it cannot race
            // ahead of main entering CFRunLoopRunInMode.
            DispatchQueue.main.async {
                shouldExit.set(true)
                CFRunLoopStop(mainRL)
            }
        }
        reader.name = "gbx.cua.stdin-reader"
        reader.start()

        while !shouldExit.get() {
            autoreleasepool {
                _ = CFRunLoopRunInMode(CFRunLoopMode.defaultMode, 5.0, true)
            }
        }

        if let keepAliveSource {
            CFRunLoopRemoveSource(mainRL, keepAliveSource, .defaultMode)
            CFRunLoopSourceInvalidate(keepAliveSource)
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
        case "ocr_image":
            return try opOCRImage(params: params)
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

    private func isScreenLocked() -> Bool {
        guard let dict = CGSessionCopyCurrentDictionary() as? [String: Any] else {
            return false
        }
        if let b = dict["CGSSessionScreenIsLocked"] as? Bool {
            return b
        }
        if let n = dict["CGSSessionScreenIsLocked"] as? NSNumber {
            return n.boolValue
        }
        return false
    }

    private func frontmostAppInfoDict() -> [String: Any] {
        pumpMainRunLoop()
        guard let f = NSWorkspace.shared.frontmostApplication else {
            return [:]
        }
        return [
            "app": f.localizedName ?? "",
            "bundle_id": f.bundleIdentifier ?? "",
            "pid": Int(f.processIdentifier)
        ]
    }

    private func opStatus() -> [String: Any] {
        let displays = allDisplays()
        return [
            "accessibility": AXIsProcessTrusted(),
            "screen_recording": CGPreflightScreenCaptureAccess(),
            "screen_locked": isScreenLocked(),
            "helper_pid": Int(getpid()),
            "frontmost_app": frontmostAppInfoDict(),
            "displays": displays.map { $0.toDict() }
        ]
    }

    // MARK: - Window Discovery

    private func visibleSamplePoint(for rect: CGRect, displays: [DisplayDTO]) -> CGPoint {
        var bestInter: CGRect?
        var bestArea: Double = 0
        for d in displays {
            let dRect = CGRect(x: d.x, y: d.y, width: d.width, height: d.height)
            let inter = rect.intersection(dRect)
            if !inter.isNull && inter.width >= 2 && inter.height >= 2 {
                let area = Double(inter.width * inter.height)
                if area > bestArea {
                    bestArea = area
                    bestInter = inter
                }
            }
        }
        if let inter = bestInter {
            return CGPoint(x: inter.midX, y: inter.midY)
        }
        return CGPoint(x: rect.midX, y: rect.midY)
    }

    private func topWindowHitFromCGInfo(_ info: [String: Any], appCache: inout [pid_t: NSRunningApplication]) -> TopWindowHit? {
        let layer = (info[kCGWindowLayer as String] as? Int) ?? 0
        if layer < 0 { return nil }
        let alpha = (info[kCGWindowAlpha as String] as? Double) ?? 1.0
        if alpha <= 0.01 { return nil }
        guard let wid = info[kCGWindowNumber as String] as? Int,
              let pidNum = info[kCGWindowOwnerPID as String] as? Int32,
              let boundsDict = info[kCGWindowBounds as String] as? [String: Any],
              let rect = CGRect(dictionaryRepresentation: boundsDict as CFDictionary),
              rect.width >= 4, rect.height >= 4
        else {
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
        let bundleID = running?.bundleIdentifier ?? ""
        if ownerName == "Window Server" || bundleID.lowercased() == "com.apple.windowserver" {
            return nil
        }
        let bundleName = running?.bundleURL?.deletingPathExtension().lastPathComponent ?? ownerName
        return TopWindowHit(
            windowID: wid,
            pid: pidNum,
            appName: ownerName,
            bundleName: bundleName,
            bundleID: bundleID,
            bounds: rect,
            layer: layer
        )
    }

    private func findOccludingWindowInStack(
        targetWindowID: Int,
        targetPID: pid_t,
        targetBounds: CGRect,
        targetStackIndex: Int,
        at samplePt: CGPoint,
        visibleStack: [TopWindowHit],
        isRelatedProcess: (pid_t, pid_t) -> Bool
    ) -> TopWindowHit? {
        guard targetStackIndex > 0 else { return nil }
        for i in 0..<targetStackIndex {
            let upper = visibleStack[i]
            if !upper.bounds.contains(samplePt) {
                continue
            }
            if isSameLogicalWindowTarget(
                targetPID: targetPID,
                targetWindowID: targetWindowID,
                targetBounds: targetBounds,
                topWindowID: upper.windowID,
                topPID: upper.pid,
                topBounds: upper.bounds,
                explicitPID: nil,
                candidatePIDs: [],
                isRelatedProcess: isRelatedProcess
            ) {
                continue
            }
            return upper
        }
        return nil
    }

    private func windowDTOFromCGInfo(
        _ info: [String: Any],
        displays: [DisplayDTO],
        frontPID: pid_t,
        appCache: inout [pid_t: NSRunningApplication],
        includeSmall: Bool,
        includeFloating: Bool = false,
        fromOnScreenQuery: Bool = false
    ) -> WindowDTO? {
        let layer = (info[kCGWindowLayer as String] as? Int) ?? 0
        if includeFloating {
            if layer < 0 { return nil }
            let alpha = (info[kCGWindowAlpha as String] as? Double) ?? 1.0
            if layer > 0 && alpha <= 0.01 { return nil }
        } else if layer != 0 {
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
        if ownerName == "Window Server" || bundleID.lowercased() == "com.apple.windowserver" {
            return nil
        }
        let title = (info[kCGWindowName as String] as? String) ?? ""
        let onScreen = (info[kCGWindowIsOnscreen as String] as? Bool) ?? fromOnScreenQuery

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
            z_order: nil,
            occluded_by: nil,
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
        return windowDTOFromCGInfo(info, displays: displays, frontPID: frontPID, appCache: &appCache, includeSmall: true, includeFloating: true)
    }

    private func queryWindows(includeOffscreen: Bool, includeSmall: Bool, includeFloating: Bool = false, appFilter: String) -> [WindowDTO] {
        let onScreenRaw = (CGWindowListCopyWindowInfo([.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID) as? [[String: Any]]) ?? []
        let rawList: [[String: Any]]
        if includeOffscreen {
            rawList = (CGWindowListCopyWindowInfo([.excludeDesktopElements], kCGNullWindowID) as? [[String: Any]]) ?? []
        } else {
            rawList = onScreenRaw
        }
        if rawList.isEmpty {
            return []
        }
        let displays = allDisplays()
        let frontPID = NSWorkspace.shared.frontmostApplication?.processIdentifier ?? -1
        let filterLower = appFilter.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()

        var appCache: [pid_t: NSRunningApplication] = [:]
        var visibleStack: [TopWindowHit] = []
        var stackIndexByWID: [Int: Int] = [:]
        var zOrderByWID: [Int: Int] = [:]
        var nextZ = 0

        for info in onScreenRaw {
            guard let hit = topWindowHitFromCGInfo(info, appCache: &appCache) else {
                continue
            }
            if stackIndexByWID[hit.windowID] == nil {
                stackIndexByWID[hit.windowID] = visibleStack.count
                visibleStack.append(hit)
                if includeSmall || (hit.bounds.width >= 30 && hit.bounds.height >= 30) {
                    zOrderByWID[hit.windowID] = nextZ
                    nextZ += 1
                }
            }
        }

        var out: [WindowDTO] = []

        for info in rawList {
            guard var dto = windowDTOFromCGInfo(
                info,
                displays: displays,
                frontPID: frontPID,
                appCache: &appCache,
                includeSmall: includeSmall,
                includeFloating: includeFloating,
                fromOnScreenQuery: !includeOffscreen
            ) else {
                continue
            }
            if let z = zOrderByWID[dto.window_id] {
                dto.z_order = z
            } else {
                dto.z_order = nextZ
                nextZ += 1
            }
            if let stackIdx = stackIndexByWID[dto.window_id] {
                let rect = CGRect(x: dto.bounds.x, y: dto.bounds.y, width: dto.bounds.width, height: dto.bounds.height)
                let samplePt = visibleSamplePoint(for: rect, displays: displays)
                dto.occluded_by = findOccludingWindowInStack(
                    targetWindowID: dto.window_id,
                    targetPID: dto.pid,
                    targetBounds: rect,
                    targetStackIndex: stackIdx,
                    at: samplePt,
                    visibleStack: visibleStack,
                    isRelatedProcess: areProcessesRelated
                )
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
        let includeFloating = (params["include_floating"] as? Bool) ?? false
        let appFilter = (params["app"] as? String) ?? ""
        let allowedApps = (try? parseAllowedAppsPolicy(params, required: false)) ?? []
        let windows = queryWindows(includeOffscreen: includeOffscreen, includeSmall: includeSmall, includeFloating: includeFloating, appFilter: appFilter)
            .filter { isAppPermitted(appName: $0.app, bundleName: $0.bundle_name, bundleID: $0.bundle_id, allowedApps: allowedApps) }
        return [
            "accessibility": AXIsProcessTrusted(),
            "screen_recording": CGPreflightScreenCaptureAccess(),
            "screen_locked": isScreenLocked(),
            "helper_pid": Int(getpid()),
            "frontmost_app": frontmostAppInfoDict(),
            "windows": windows.map { $0.toDict() }
        ]
    }

    private func windowMatchesTitleFilter(_ w: WindowDTO, titleExact: String, titleSub: String) -> Bool {
        if !titleExact.isEmpty && w.title.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() != titleExact.lowercased() {
            return false
        }
        if !titleSub.isEmpty && !w.title.lowercased().contains(titleSub.lowercased()) {
            return false
        }
        return true
    }

    private func resolveTargetWindow(params: [String: Any], allowedApps: [String]) throws -> WindowDTO {
        let titleExact = ((params["title"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let titleSub = ((params["title_contains"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let hasTitleFilter = !titleExact.isEmpty || !titleSub.isEmpty

        if let wid = intParam(params["window_id"]), wid > 0 {
            if let found = queryWindowByID(wid) {
                try ensureAppPermitted(appName: found.app, bundleName: found.bundle_name, bundleID: found.bundle_id, allowedApps: allowedApps)
                return found
            }
            let all = queryWindows(includeOffscreen: true, includeSmall: true, includeFloating: true, appFilter: "")
            if let found = all.first(where: { $0.window_id == wid }) {
                try ensureAppPermitted(appName: found.app, bundleName: found.bundle_name, bundleID: found.bundle_id, allowedApps: allowedApps)
                return found
            }
            throw HelperError(message: "window_id \(wid) not found (window may have closed or rebuilt; call ui_list_windows to refresh)")
        }

        let all = queryWindows(includeOffscreen: true, includeSmall: false, appFilter: "")
        if let pid = intParam(params["pid"]), pid > 0 {
            let pidWins = all.filter { $0.pid == Int32(pid) && (!hasTitleFilter || windowMatchesTitleFilter($0, titleExact: titleExact, titleSub: titleSub)) }
            if let found = pidWins.first(where: { $0.is_on_screen }) ?? pidWins.first {
                try ensureAppPermitted(appName: found.app, bundleName: found.bundle_name, bundleID: found.bundle_id, allowedApps: allowedApps)
                return found
            }
            throw HelperError(message: "no visible window found for pid \(pid)")
        }
        if let app = (params["app"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !app.isEmpty {
            let lower = app.lowercased()
            let exact = all.filter {
                ($0.app.lowercased() == lower || $0.bundle_name.lowercased() == lower || $0.bundle_id.lowercased() == lower)
                    && (!hasTitleFilter || windowMatchesTitleFilter($0, titleExact: titleExact, titleSub: titleSub))
            }
            if let w = exact.first(where: { $0.is_on_screen }) ?? exact.first {
                try ensureAppPermitted(appName: w.app, bundleName: w.bundle_name, bundleID: w.bundle_id, allowedApps: allowedApps)
                return w
            }
            let partial = all.filter {
                ($0.app.lowercased().contains(lower) || $0.bundle_name.lowercased().contains(lower) || $0.bundle_id.lowercased().contains(lower))
                    && (!hasTitleFilter || windowMatchesTitleFilter($0, titleExact: titleExact, titleSub: titleSub))
            }
            if let w = partial.first(where: { $0.is_on_screen }) ?? partial.first {
                try ensureAppPermitted(appName: w.app, bundleName: w.bundle_name, bundleID: w.bundle_id, allowedApps: allowedApps)
                return w
            }
            throw HelperError(message: "no window found matching app \(app)")
        }
        if hasTitleFilter {
            let matched = all.filter { windowMatchesTitleFilter($0, titleExact: titleExact, titleSub: titleSub) }
            let permittedMatched = matched.filter {
                isAppPermitted(appName: $0.app, bundleName: $0.bundle_name, bundleID: $0.bundle_id, allowedApps: allowedApps)
            }
            if let w = permittedMatched.first(where: { $0.is_on_screen }) ?? permittedMatched.first {
                return w
            }
            if let blocked = matched.first {
                try ensureAppPermitted(appName: blocked.app, bundleName: blocked.bundle_name, bundleID: blocked.bundle_id, allowedApps: allowedApps)
            }
            let sel = !titleExact.isEmpty ? titleExact : titleSub
            throw HelperError(message: "no window found matching title '\(sel)'")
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

    private func axWindowID(_ el: AXUIElement) -> Int? {
        guard let fn = axUIElementGetWindowSym else { return nil }
        var wid: CGWindowID = 0
        guard fn(el, &wid) == .success, wid != 0 else {
            return nil
        }
        return Int(wid)
    }

    private struct AXWindowCandidateInfo {
        let index: Int
        let windowID: Int?
        let frame: CGRect?
        let title: String?
    }

    private struct AXWindowLookupResult {
        let element: AXUIElement?
        let availableWindowIDs: [Int]
        let candidateCount: Int
    }

    private func selectMatchingAXWindowIndex(
        targetWindowID: Int,
        targetRect: CGRect,
        targetTitle: String,
        candidates: [AXWindowCandidateInfo]
    ) -> Int? {
        if targetWindowID > 0 {
            if let exact = candidates.first(where: { $0.windowID == targetWindowID }) {
                return exact.index
            }
        }
        // Only fall back to tight geometry/title matching for candidates whose CGWindowID
        // could not be queried (windowID == nil). Never match a candidate known to have
        // a different CGWindowID, and never silently fall back to candidates.first.
        let unknownIDCandidates = candidates.filter { c in
            targetWindowID <= 0 || c.windowID == nil
        }
        var bestIdx: Int?
        var bestScore = Double.greatestFiniteMagnitude
        for c in unknownIDCandidates {
            guard let frame = c.frame else { continue }
            let dist = abs(frame.origin.x - targetRect.origin.x)
                + abs(frame.origin.y - targetRect.origin.y)
                + abs(frame.width - targetRect.width)
                + abs(frame.height - targetRect.height)
            var score = Double(dist)
            if !targetTitle.isEmpty, c.title == targetTitle {
                score -= 10.0
            }
            if score < bestScore {
                bestScore = score
                bestIdx = c.index
            }
        }
        if let bestIdx, bestScore < 40.0 {
            return bestIdx
        }
        if !targetTitle.isEmpty {
            let titleMatches = unknownIDCandidates.filter { $0.title == targetTitle }
            if titleMatches.count == 1 {
                return titleMatches[0].index
            }
        }
        return nil
    }

    private func findAXWindowWithDiag(for win: WindowDTO) -> AXWindowLookupResult {
        let appEl = makeAppAXElement(win.pid)
        unlockWebAccessibility(appElement: appEl, pid: win.pid)

        var elements: [AXUIElement] = []
        func appendUniqueElement(_ el: AXUIElement) {
            AXUIElementSetMessagingTimeout(el, 1.5)
            for existing in elements {
                if CFEqual(existing, el) {
                    return
                }
            }
            elements.append(el)
        }

        var rawWins: CFTypeRef?
        if AXUIElementCopyAttributeValue(appEl, kAXWindowsAttribute as CFString, &rawWins) == .success,
           let axWins = rawWins as? [AXUIElement]
        {
            for candidate in axWins {
                appendUniqueElement(candidate)
            }
        }
        var focused: CFTypeRef?
        if AXUIElementCopyAttributeValue(appEl, kAXFocusedWindowAttribute as CFString, &focused) == .success,
           let fEl = asAXElement(focused)
        {
            appendUniqueElement(fEl)
        }
        var mainWin: CFTypeRef?
        if AXUIElementCopyAttributeValue(appEl, kAXMainWindowAttribute as CFString, &mainWin) == .success,
           let mEl = asAXElement(mainWin)
        {
            appendUniqueElement(mEl)
        }

        if elements.isEmpty {
            return AXWindowLookupResult(element: nil, availableWindowIDs: [], candidateCount: 0)
        }

        let targetRect = CGRect(x: win.bounds.x, y: win.bounds.y, width: win.bounds.width, height: win.bounds.height)
        var infos: [AXWindowCandidateInfo] = []
        var availableIDs: [Int] = []
        infos.reserveCapacity(elements.count)

        for (idx, el) in elements.enumerated() {
            let cid = axWindowID(el)
            if let cid, !availableIDs.contains(cid) {
                availableIDs.append(cid)
            }
            // Fast path: return immediately on exact CGWindowID match without extra AX IPC.
            if win.window_id > 0, cid == win.window_id {
                return AXWindowLookupResult(element: el, availableWindowIDs: availableIDs, candidateCount: elements.count)
            }
            infos.append(AXWindowCandidateInfo(
                index: idx,
                windowID: cid,
                frame: cid == nil ? axFrame(el) : nil,
                title: cid == nil ? axString(el, kAXTitleAttribute) : nil
            ))
        }

        if let matchedIdx = selectMatchingAXWindowIndex(
            targetWindowID: win.window_id,
            targetRect: targetRect,
            targetTitle: win.title,
            candidates: infos
        ) {
            return AXWindowLookupResult(element: elements[matchedIdx], availableWindowIDs: availableIDs, candidateCount: elements.count)
        }
        return AXWindowLookupResult(element: nil, availableWindowIDs: availableIDs, candidateCount: elements.count)
    }

    private func findAXWindow(for win: WindowDTO) -> AXUIElement? {
        findAXWindowWithDiag(for: win).element
    }

    private func requireAXWindow(for win: WindowDTO, action: String) throws -> AXUIElement {
        let res = findAXWindowWithDiag(for: win)
        if let el = res.element {
            return el
        }
        let availDesc: String
        if !res.availableWindowIDs.isEmpty {
            let idList = res.availableWindowIDs.map { String($0) }.joined(separator: ", ")
            availDesc = "; app exposed AX window_ids [\(idList)], none matching window_id \(win.window_id)"
        } else if res.candidateCount > 0 {
            availDesc = "; app exposed \(res.candidateCount) AX window(s), none matching window_id \(win.window_id)"
        } else {
            availDesc = "; app exposed 0 Accessibility windows"
        }
        throw HelperError(message: "could not find Accessibility window matching window_id \(win.window_id) in \(win.app) (pid \(win.pid)) for \(action)\(availDesc); window may have closed or rebuilt -- call ui_list_windows to refresh")
    }

    private func truncateText(_ s: String?, limit: Int = 180) -> String? {
        guard let s else { return nil }
        let clean = s.trimmingCharacters(in: .whitespacesAndNewlines)
        if clean.isEmpty { return nil }
        if clean.count <= limit { return clean }
        return String(clean.prefix(limit)) + "..."
    }

    private func roleSearchAliases(role: String, subrole: String?, roleDesc: String?, editable: Bool) -> String {
        var aliases: [String] = []
        switch role {
        case "AXTextArea":
            aliases.append(contentsOf: ["textarea", "input", "textbox", "multiline", "edit"])
        case "AXTextField", "AXSearchField":
            aliases.append(contentsOf: ["textfield", "input", "textbox", "edit"])
        case "AXSecureTextField":
            aliases.append(contentsOf: ["password", "textfield", "input"])
        case "AXComboBox", "AXPopUpButton", "AXMenuButton":
            aliases.append(contentsOf: ["select", "dropdown", "combobox", "input"])
        case "AXCheckBox", "AXSwitch":
            aliases.append(contentsOf: ["checkbox", "input", "toggle"])
        case "AXRadioButton":
            aliases.append(contentsOf: ["radio", "input"])
        case "AXButton":
            aliases.append(contentsOf: ["button", "btn"])
        case "AXLink":
            aliases.append(contentsOf: ["link", "anchor"])
        case "AXSlider":
            aliases.append(contentsOf: ["slider", "range", "input"])
        case "AXDialog", "AXSheet", "AXPopover":
            aliases.append(contentsOf: ["dialog", "modal", "alertdialog", "portal"])
        case "AXHeading":
            aliases.append("heading")
        case "AXStaticText":
            aliases.append("text")
        case "AXImage":
            aliases.append("image")
        case "AXTab":
            aliases.append("tab")
        case "AXMenuItem":
            aliases.append("menuitem")
        default:
            break
        }
        if let sr = subrole {
            if sr == "AXApplicationDialog" || sr == "AXApplicationAlertDialog" || sr == "AXDialog" || sr == "AXSystemDialog" || sr == "AXSheet" || sr == "AXPopover" {
                aliases.append(contentsOf: ["dialog", "modal", "alertdialog", "portal"])
            } else if sr == "AXSearchField" {
                aliases.append(contentsOf: ["search", "textfield", "input"])
            }
        }
        if let rd = roleDesc?.lowercased(), rd.contains("dialog") || rd.contains("modal") {
            aliases.append(contentsOf: ["dialog", "modal", "portal"])
        }
        if editable {
            aliases.append(contentsOf: ["editable", "input"])
        }
        return aliases.joined(separator: " ")
    }

    private func matchesRoleFilter(
        _ roles: [String],
        role: String,
        subrole: String?,
        roleDesc: String?,
        editable: Bool
    ) -> Bool {
        if roles.isEmpty { return true }
        let rLower = role.lowercased()
        let srLower = (subrole ?? "").lowercased()
        let rdLower = (roleDesc ?? "").lowercased()
        for raw in roles {
            let want = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            if want.isEmpty { continue }
            if rLower == want || srLower == want { return true }
            switch want {
            case "textarea":
                if role == "AXTextArea" { return true }
            case "textfield", "textbox":
                if role == "AXTextField" || role == "AXSearchField" || role == "AXComboBox" || role == "AXSecureTextField" { return true }
            case "input", "field", "form":
                if editable || role == "AXTextField" || role == "AXTextArea" || role == "AXSearchField" ||
                    role == "AXComboBox" || role == "AXCheckBox" || role == "AXRadioButton" ||
                    role == "AXPopUpButton" || role == "AXSlider" || role == "AXSwitch" || role == "AXSecureTextField"
                {
                    return true
                }
            case "button", "btn":
                if role == "AXButton" || role == "AXPopUpButton" || role == "AXMenuButton" { return true }
            case "select", "dropdown", "combobox":
                if role == "AXPopUpButton" || role == "AXComboBox" || role == "AXMenuButton" { return true }
            case "checkbox", "switch":
                if role == "AXCheckBox" || role == "AXSwitch" { return true }
            case "radio":
                if role == "AXRadioButton" { return true }
            case "link":
                if role == "AXLink" { return true }
            case "dialog", "modal", "alertdialog", "portal", "sheet":
                if role == "AXDialog" || role == "AXSheet" || role == "AXPopover" ||
                    srLower == "axapplicationdialog" || srLower == "axapplicationalertdialog" ||
                    srLower == "axdialog" || srLower == "axsystemdialog" || srLower == "axsheet" || srLower == "axpopover" ||
                    rdLower.contains("dialog") || rdLower.contains("modal")
                {
                    return true
                }
            case "heading":
                if role == "AXHeading" { return true }
            case "text":
                if role == "AXStaticText" { return true }
            case "image", "img":
                if role == "AXImage" { return true }
            case "tab":
                if role == "AXTab" { return true }
            case "menuitem":
                if role == "AXMenuItem" { return true }
            case "slider":
                if role == "AXSlider" { return true }
            default:
                if rLower.contains(want) || srLower.contains(want) { return true }
            }
        }
        return false
    }

    private func shouldKeepNode(
        role: String,
        subrole: String?,
        title: String?,
        desc: String?,
        val: String?,
        placeholder: String?,
        help: String? = nil,
        roleDesc: String? = nil,
        identifier: String? = nil,
        editable: Bool,
        actions: [String],
        interactiveOnly: Bool,
        parentLabel: String?,
        query: String,
        roles: [String] = []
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
        let explicitRoleMatch = !roles.isEmpty && matchesRoleFilter(roles, role: role, subrole: subrole, roleDesc: roleDesc, editable: editable)

        var keep = explicitRoleMatch || isInteractive || (!interactiveOnly && isInformative)
        if !roles.isEmpty && !explicitRoleMatch {
            keep = false
        }
        if keep && role == "AXStaticText" && !editable && parentLabel != nil && primaryLabel == parentLabel {
            keep = false
        }
        if keep && !hasLabel && !editable && (role == "AXButton" || role == "AXCell" || role == "AXRow" || role == "AXOutlineRow") && actions.isEmpty {
            keep = false
        }
        if keep && !query.isEmpty {
            let aliases = roleSearchAliases(role: role, subrole: subrole, roleDesc: roleDesc, editable: editable)
            let hay = [role, subrole ?? "", title ?? "", desc ?? "", val ?? "", placeholder ?? "", help ?? "", roleDesc ?? "", identifier ?? "", aliases]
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
            case "dialog", "modal", "alertdialog", "portal":
                return "dialog"
            default:
                return trimmed
            }
        }
        return webOnly ? "AXWebArea" : nil
    }

    private func isDialogAXElement(_ el: AXUIElement, role: String, subrole: String?, roleDesc: String?) -> Bool {
        if role == "AXSheet" || role == "AXDialog" || role == "AXPopover" {
            return true
        }
        if let sr = subrole {
            if sr == "AXApplicationDialog" || sr == "AXApplicationAlertDialog" || sr == "AXDialog" || sr == "AXSystemDialog" || sr == "AXSheet" || sr == "AXPopover" {
                return true
            }
        }
        if let rd = roleDesc?.lowercased(),
           rd == "dialog" || rd == "web dialog" || rd == "alert dialog" || rd == "modal" || rd == "modal dialog" || rd == "sheet" || rd == "popover"
        {
            return true
        }
        if axBool(el, "AXModal") == true {
            return true
        }
        return false
    }

    private func findDialogDescendant(_ root: AXUIElement, maxDepth: Int = 28, maxVisited: Int = 12000) -> AXUIElement? {
        // Walk children in reverse document order first: React portals / Vue Teleports /
        // MUI / AntD / Radix modals append active dialogs at the end of <body>.
        var stack: [(AXUIElement, Int)] = [(root, 0)]
        var visited = 0
        var fallbackEl: AXUIElement?
        while let (el, depth) = stack.popLast(), visited < maxVisited {
            visited += 1
            let role: String
            let subrole: String?
            let roleDesc: String?
            if let batch = axCopyMultiple(el, CUAHelper.nodeBatchAttrs), batch.count >= 9 {
                role = cfToString(batch[0]) ?? ""
                subrole = cfToString(batch[1])
                roleDesc = cfToString(batch[8])
            } else {
                role = axString(el, kAXRoleAttribute) ?? ""
                subrole = axString(el, kAXSubroleAttribute)
                roleDesc = axString(el, kAXRoleDescriptionAttribute)
            }

            if depth > 0 && isDialogAXElement(el, role: role, subrole: subrole, roleDesc: roleDesc) {
                if let f = axFrame(el), f.width > 40, f.height > 40 {
                    return el
                }
                if fallbackEl == nil {
                    fallbackEl = el
                }
                continue
            }
            if depth >= maxDepth { continue }
            // Pushing in document order means stack.popLast() visits the LAST child first.
            for child in axChildren(el, role: role) {
                stack.append((child, depth + 1))
            }
        }
        return fallbackEl
    }

    private func axLinkedLabel(_ el: AXUIElement, limit: Int) -> String? {
        var raw: CFTypeRef?
        guard AXUIElementCopyAttributeValue(el, kAXTitleUIElementAttribute as CFString, &raw) == .success,
              let lblEl = asAXElement(raw)
        else {
            return nil
        }
        return truncateText(axString(lblEl, kAXTitleAttribute) ?? axString(lblEl, kAXValueAttribute) ?? axString(lblEl, kAXDescriptionAttribute), limit: limit)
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

    private func normalizeRefLabel(_ title: String?, _ desc: String?) -> String? {
        truncateText(title ?? desc, limit: 180)
    }

    private func commitSnapshot(
        snapID: Int,
        snapMap: [String: RefEntry],
        scope: String,
        windowID: Int,
        recordSnapshot: Bool,
        preserveLatestRefs: Bool
    ) -> Int {
        guard recordSnapshot else {
            return snapshotSeq
        }
        snapshotSeq = snapID
        var fullMap: [String: RefEntry] = [:]
        for (bareKey, entry) in snapMap {
            fullMap[bareKey] = entry
            fullMap[entry.qualifiedRef] = entry
        }
        // Retain the last 5 snapshots so recently issued desktop & mobile refs remain valid
        // across distinct windows while per-window generation tracking rejects superseded handles.
        snapshotRefs[snapID] = fullMap
        for oldID in snapshotRefs.keys where oldID < snapID - 4 {
            snapshotRefs.removeValue(forKey: oldID)
        }
        if !preserveLatestRefs {
            latestRefs = fullMap
            if scope == "window" && windowID > 0 {
                latestSnapshotByWindow[windowID] = snapID
            } else if scope == "dock" || scope == "menubar" {
                latestSnapshotByScope[scope] = snapID
            }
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
        let rootRef = ((params["root_ref"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if !rootRef.isEmpty && !hasExplicitWindowSelector(params) {
            let (entry, _) = try lookupRef(rootRef, allowedApps: allowedApps, expectedWindowID: 0, validateLive: true)
            if entry.windowID > 0, let refWin = queryWindowByID(entry.windowID) {
                return try inspectWindow(refWin, params: params)
            }
        }
        let win = try resolveTargetWindow(params: params, allowedApps: allowedApps)
        return try inspectWindow(win, params: params)
    }

    private func inspectWindow(_ win: WindowDTO, params: [String: Any]) throws -> [String: Any] {
        let axWin = try requireAXWindow(for: win, action: "inspect")
        let allowedApps = try parseAllowedAppsPolicy(params)

        let maxDepth = min(max(intParam(params["max_depth"]) ?? 14, 1), 30)
        let maxTextLength = min(max(intParam(params["max_text_length"]) ?? 180, 40), 4000)
        let interactiveOnly = (params["interactive_only"] as? Bool) ?? false
        let includeMenus = (params["include_menus"] as? Bool) ?? false
        let recordSnapshot = (params["record_snapshot"] as? Bool) ?? true
        let preserveLatestRefs = (params["preserve_latest_refs"] as? Bool) ?? false
        let query = ((params["query"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let roleFilters: [String] = ((params["roles"] as? [Any]) ?? []).compactMap {
            ($0 as? String)?.trimmingCharacters(in: .whitespacesAndNewlines)
        }.filter { !$0.isEmpty }
        let rootRef = ((params["root_ref"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let subroleRoot = ((params["subrole_root"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let roleRootRaw = ((params["role_root"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let webOnly = (params["web_only"] as? Bool) ?? false
        let targetRoleRoot = (rootRef.isEmpty && subroleRoot.isEmpty) ? normalizeRoleRoot(roleRoot: roleRootRaw, webOnly: webOnly) : nil
        let isWebRoot = (targetRoleRoot == "AXWebArea")
        let isDialogRoot = (targetRoleRoot == "dialog")
        let defaultMaxNodes = (isWebRoot || isDialogRoot || webOnly) ? 500 : 200
        let maxNodes = min(max(intParam(params["max_nodes"]) ?? defaultMaxNodes, 1), 1000)
        let defaultVisited = (isWebRoot || isDialogRoot || webOnly || maxNodes > 500) ? 16000 : 6000
        let maxVisited = min(max(intParam(params["max_visited"]) ?? defaultVisited, 100), 25000)
        let maxRawDepth = (isWebRoot || isDialogRoot || webOnly) ? min(max(maxDepth * 4, 36), 96) : min(max(maxDepth * 3, 24), 64)

        let winRect = CGRect(x: win.bounds.x, y: win.bounds.y, width: win.bounds.width, height: win.bounds.height)
        var walkRoot: AXUIElement = axWin
        var originRect = winRect
        var rootRefBounds: CGRect?
        var subroleRootFound: Bool?
        var roleRootFound: Bool?
        var roleRootBounds: CGRect?
        var webURL: String?
        var webTitle: String?
        if !rootRef.isEmpty {
            let (entry, _) = try lookupRef(rootRef, allowedApps: allowedApps, expectedWindowID: win.window_id, validateLive: true)
            walkRoot = entry.element
            rootRefBounds = axFrame(entry.element)
        } else if !subroleRoot.isEmpty {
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
            if rr == "dialog" {
                let webArea = findDescendantByRole(axWin, role: "AXWebArea")
                if let wa = webArea {
                    webURL = axURL(wa, "AXURL")?.absoluteString
                    webTitle = truncateText(axString(wa, kAXTitleAttribute), limit: maxTextLength)
                }
                var found: AXUIElement?
                if let wa = webArea {
                    found = findDialogDescendant(wa)
                }
                if found == nil && !webOnly {
                    found = findDialogDescendant(axWin)
                }
                if found == nil {
                    usleep(120_000)
                    if let wa = webArea ?? findDescendantByRole(axWin, role: "AXWebArea") {
                        found = findDialogDescendant(wa)
                    }
                    if found == nil && !webOnly {
                        found = findDialogDescendant(axWin)
                    }
                }
                if let el = found {
                    walkRoot = el
                    roleRootFound = true
                    roleRootBounds = axFrame(el)
                } else {
                    roleRootFound = false
                }
            } else {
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
            var title: String?
            let desc: String?
            let placeholder: String?
            let rawVal: String?
            let enabled: Bool
            let help: String?
            let roleDesc: String?
            let identifier: String?

            if let batch = axCopyMultiple(el, CUAHelper.nodeBatchAttrs), batch.count >= 10 {
                role = cfToString(batch[0]) ?? ""
                subrole = cfToString(batch[1])
                title = truncateText(cfToString(batch[2]), limit: maxTextLength)
                desc = truncateText(cfToString(batch[3]), limit: maxTextLength)
                placeholder = truncateText(cfToString(batch[4]), limit: maxTextLength)
                rawVal = cfToString(batch[5])
                enabled = cfToBool(batch[6]) ?? true
                help = truncateText(cfToString(batch[7]), limit: maxTextLength)
                roleDesc = truncateText(cfToString(batch[8]), limit: 80)
                identifier = truncateText(cfToString(batch[9]), limit: 120)
            } else {
                role = axString(el, kAXRoleAttribute) ?? ""
                subrole = axString(el, kAXSubroleAttribute)
                title = truncateText(axString(el, kAXTitleAttribute), limit: maxTextLength)
                desc = truncateText(axString(el, kAXDescriptionAttribute), limit: maxTextLength)
                placeholder = truncateText(axString(el, kAXPlaceholderValueAttribute), limit: maxTextLength)
                rawVal = axString(el, kAXValueAttribute)
                enabled = axBool(el, kAXEnabledAttribute) ?? true
                help = truncateText(axString(el, kAXHelpAttribute), limit: maxTextLength)
                roleDesc = truncateText(axString(el, kAXRoleDescriptionAttribute), limit: 80)
                identifier = truncateText(axString(el, "AXIdentifier"), limit: 120)
            }

            // Skip embedded menu bars during window traversal unless explicitly requested.
            if !includeMenus && role == "AXMenuBar" {
                return
            }

            let isSecure = (role == "AXSecureTextField" || subrole == "AXSecureTextField")
            if title == nil && desc == nil && (role == "AXTextField" || role == "AXTextArea" || role == "AXComboBox" || role == "AXSearchField") {
                title = axLinkedLabel(el, limit: maxTextLength)
            }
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
                help: help,
                roleDesc: roleDesc,
                identifier: identifier,
                editable: editable,
                actions: actions,
                interactiveOnly: interactiveOnly,
                parentLabel: parentLabel,
                query: query,
                roles: roleFilters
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
                    scope: "window",
                    element: el,
                    pid: win.pid,
                    appName: win.app,
                    bundleName: win.bundle_name,
                    bundleID: win.bundle_id,
                    windowID: win.window_id,
                    windowBounds: winRect,
                    role: role,
                    subrole: subrole,
                    label: normalizeRefLabel(title, desc),
                    frame: frame,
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

        let committedSnapID = commitSnapshot(
            snapID: snapID,
            snapMap: snapMap,
            scope: "window",
            windowID: win.window_id,
            recordSnapshot: recordSnapshot,
            preserveLatestRefs: preserveLatestRefs
        )

        var result: [String: Any] = [
            "snapshot": committedSnapID,
            "window": win.toDict(),
            "node_count": nodes.count,
            "truncated": truncated,
            "nodes": nodes.map { $0.toDict() }
        ]
        if !rootRef.isEmpty {
            result["root_ref"] = rootRef
            if let f = rootRefBounds {
                result["root_bounds"] = RectDTO(
                    x: round1(Double(f.origin.x)),
                    y: round1(Double(f.origin.y)),
                    width: round1(Double(f.width)),
                    height: round1(Double(f.height))
                ).toDict()
            }
        }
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
            if rr == "dialog" {
                result["hint"] = "no open dialog/modal/portal found in window; try web_only=true with roles=['textarea','textfield','button'] or higher max_nodes"
            } else {
                result["hint"] = "role_root '\(rr)' not found in window; window may not contain a web view or Accessibility tree is still loading -- omit web_only/role_root to inspect the full window"
            }
        } else if truncated && (isWebRoot || webOnly) {
            result["hint"] = "tree truncated at max_nodes=\(maxNodes)/max_visited=\(maxVisited); for open modals/portals pass role_root='dialog', for unlabeled form fields pass roles=['textarea','textfield','button'], pass root_ref='<ref>' for a subtree, or raise max_nodes up to 1000"
        } else if nodes.isEmpty && query.isEmpty && roleFilters.isEmpty {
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
                let itemFrame = axFrame(item)
                if let f = itemFrame {
                    box = [round1(Double(f.origin.x)), round1(Double(f.origin.y)), round1(Double(f.width)), round1(Double(f.height))]
                }
                let actions = axActions(item)
                refCounter += 1
                let bareRef = "e\(refCounter)"
                let qualRef = recordSnapshot ? "s\(snapID):\(bareRef)" : bareRef
                let entry = RefEntry(
                    snapshotID: snapID,
                    qualifiedRef: qualRef,
                    scope: "dock",
                    element: item,
                    pid: dockApp.processIdentifier,
                    appName: itemAppName.isEmpty ? "Dock" : itemAppName,
                    bundleName: itemBundleName.isEmpty ? "Dock" : itemBundleName,
                    bundleID: itemBundleID.isEmpty ? "com.apple.dock" : itemBundleID,
                    windowID: 0,
                    windowBounds: .zero,
                    role: itemRole,
                    subrole: subrole,
                    label: normalizeRefLabel(title, desc),
                    frame: itemFrame,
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
        let committedSnapID = commitSnapshot(
            snapID: snapID,
            snapMap: snapMap,
            scope: "dock",
            windowID: 0,
            recordSnapshot: recordSnapshot,
            preserveLatestRefs: preserveLatestRefs
        )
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
                let itemFrame = axFrame(item)
                if let f = itemFrame {
                    box = [round1(Double(f.origin.x)), round1(Double(f.origin.y)), round1(Double(f.width)), round1(Double(f.height))]
                }
                let actions = axActions(item)
                refCounter += 1
                let bareRef = "e\(refCounter)"
                let qualRef = recordSnapshot ? "s\(snapID):\(bareRef)" : bareRef
                let entry = RefEntry(
                    snapshotID: snapID,
                    qualifiedRef: qualRef,
                    scope: "menubar",
                    element: item,
                    pid: running.processIdentifier,
                    appName: appName,
                    bundleName: bundleName,
                    bundleID: bid,
                    windowID: 0,
                    windowBounds: .zero,
                    role: role,
                    subrole: subrole,
                    label: normalizeRefLabel(label, desc),
                    frame: itemFrame,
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
        let committedSnapID = commitSnapshot(
            snapID: snapID,
            snapMap: snapMap,
            scope: "menubar",
            windowID: 0,
            recordSnapshot: recordSnapshot,
            preserveLatestRefs: preserveLatestRefs
        )
        return [
            "snapshot": committedSnapID,
            "scope": "menubar",
            "node_count": nodes.count,
            "truncated": false,
            "nodes": nodes
        ]
    }

    // MARK: - Silent Window Screenshot (ScreenCaptureKit + screencapture fallback + Blank Detection + OCR + Set-of-Marks)

    private struct BlankFrameAnalysis {
        let isBlank: Bool
        let allTransparent: Bool
        let rgbVariance: Double
        let meanAlpha: Double
    }

    private func analyzeImageBlankness(_ img: CGImage) -> BlankFrameAnalysis {
        let grid = 16
        let w = img.width
        let h = img.height
        guard w > 0, h > 0 else {
            return BlankFrameAnalysis(isBlank: true, allTransparent: true, rgbVariance: 0, meanAlpha: 0)
        }
        let bytesPerRow = grid * 4
        var pixels = [UInt8](repeating: 0, count: grid * grid * 4)
        let cs = CGColorSpaceCreateDeviceRGB()
        guard let ctx = CGContext(
            data: &pixels,
            width: grid,
            height: grid,
            bitsPerComponent: 8,
            bytesPerRow: bytesPerRow,
            space: cs,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue
        ) else {
            return BlankFrameAnalysis(isBlank: false, allTransparent: false, rgbVariance: 1.0, meanAlpha: 255.0)
        }
        ctx.interpolationQuality = .none
        ctx.draw(img, in: CGRect(x: 0, y: 0, width: grid, height: grid))

        let count = Double(grid * grid)
        var sumR = 0.0, sumG = 0.0, sumB = 0.0, sumA = 0.0
        var sumR2 = 0.0, sumG2 = 0.0, sumB2 = 0.0
        var maxA: UInt8 = 0
        for i in 0..<(grid * grid) {
            let base = i * 4
            let r = Double(pixels[base])
            let g = Double(pixels[base + 1])
            let b = Double(pixels[base + 2])
            let a = pixels[base + 3]
            if a > maxA { maxA = a }
            sumR += r; sumG += g; sumB += b; sumA += Double(a)
            sumR2 += r * r; sumG2 += g * g; sumB2 += b * b
        }
        let meanR = sumR / count
        let meanG = sumG / count
        let meanB = sumB / count
        let meanA = sumA / count
        let varR = max(0.0, (sumR2 / count) - meanR * meanR)
        let varG = max(0.0, (sumG2 / count) - meanG * meanG)
        let varB = max(0.0, (sumB2 / count) - meanB * meanB)
        let rgbVar = (varR + varG + varB) / 3.0
        let allTransparent = (maxA <= 2)
        let isBlank = allTransparent || rgbVar < 1.0
        return BlankFrameAnalysis(isBlank: isBlank, allTransparent: allTransparent, rgbVariance: rgbVar, meanAlpha: meanA)
    }

    private func computeLumaFingerprint(_ img: CGImage, side: Int = 32) -> [UInt8]? {
        guard img.width > 0, img.height > 0, side > 0 else { return nil }
        let bytesPerRow = side * 4
        var rgba = [UInt8](repeating: 0, count: side * side * 4)
        let cs = CGColorSpaceCreateDeviceRGB()
        guard let ctx = CGContext(
            data: &rgba,
            width: side,
            height: side,
            bitsPerComponent: 8,
            bytesPerRow: bytesPerRow,
            space: cs,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue
        ) else {
            return nil
        }
        ctx.interpolationQuality = .low
        ctx.draw(img, in: CGRect(x: 0, y: 0, width: side, height: side))
        var luma = [UInt8](repeating: 0, count: side * side)
        for i in 0..<(side * side) {
            let base = i * 4
            let y = (Int(rgba[base]) * 30 + Int(rgba[base + 1]) * 59 + Int(rgba[base + 2]) * 11) / 100
            luma[i] = UInt8(min(max(y, 0), 255))
        }
        return luma
    }

    private func compareLumaFingerprints(_ before: [UInt8], _ after: [UInt8]) -> (changed: Bool, mad: Double, changedRatio: Double) {
        let n = min(before.count, after.count)
        guard n > 0 else { return (false, 0, 0) }
        var sumDiff = 0.0
        var changedCells = 0
        for i in 0..<n {
            let d = abs(Int(before[i]) - Int(after[i]))
            sumDiff += Double(d)
            if d > 6 {
                changedCells += 1
            }
        }
        let mad = sumDiff / Double(n)
        let ratio = Double(changedCells) / Double(n)
        return (mad >= 1.5 || ratio >= 0.015, round4(mad), round4(ratio))
    }

    private func findCoLocatedChildWindowIDs(for win: WindowDTO) -> [Int] {
        let targetBounds = CGRect(x: win.bounds.x, y: win.bounds.y, width: win.bounds.width, height: win.bounds.height)
        guard targetBounds.width >= 30, targetBounds.height >= 30,
              let rawList = CGWindowListCopyWindowInfo([.excludeDesktopElements], kCGNullWindowID) as? [[String: Any]]
        else {
            return []
        }
        var out: [Int] = []
        for info in rawList {
            let layer = (info[kCGWindowLayer as String] as? Int) ?? 0
            if layer != 0 { continue }
            guard let wid = info[kCGWindowNumber as String] as? Int,
                  wid > 0, wid != win.window_id, !out.contains(wid),
                  let pidNum = info[kCGWindowOwnerPID as String] as? Int32,
                  pidNum > 0, pidNum != win.pid,
                  let boundsDict = info[kCGWindowBounds as String] as? [String: Any],
                  let rect = CGRect(dictionaryRepresentation: boundsDict as CFDictionary),
                  rect.width >= 30, rect.height >= 30,
                  isCoLocatedAttachedBounds(target: targetBounds, candidate: rect),
                  areProcessesRelated(win.pid, pidNum)
            else {
                continue
            }
            out.append(wid)
        }
        return out
    }

    private func validateSafeOutputPath(_ raw: String) throws -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            throw HelperError(message: "output_path must not be empty")
        }
        if trimmed.contains("\0") {
            throw HelperError(message: "invalid output_path: NUL byte is not allowed")
        }
        for seg in trimmed.replacingOccurrences(of: "\\", with: "/").split(separator: "/") {
            if seg == ".." {
                throw HelperError(message: "invalid output_path '\(trimmed)': path traversal ('..') is not allowed")
            }
        }
        guard trimmed.hasPrefix("/") else {
            throw HelperError(message: "invalid output_path '\(trimmed)': must be an absolute path")
        }
        let cleaned = URL(fileURLWithPath: trimmed).standardized.path
        if cleaned == "/" || cleaned.isEmpty {
            throw HelperError(message: "invalid output_path '\(trimmed)': must point to a regular file")
        }
        var st = stat()
        if lstat(cleaned, &st) == 0 {
            let mode = st.st_mode & S_IFMT
            if mode == S_IFLNK {
                throw HelperError(message: "invalid output_path '\(cleaned)': symlinks are not allowed")
            }
            if mode == S_IFDIR {
                throw HelperError(message: "invalid output_path '\(cleaned)': path is a directory")
            }
            if mode != S_IFREG {
                throw HelperError(message: "invalid output_path '\(cleaned)': path is not a regular file")
            }
        }
        return cleaned
    }

    private func captureWithScreencaptureCLI(windowID: Int?, fullScreen: Bool, sckTimedOut: Bool) throws -> CGImage {
        let tmpURL = FileManager.default.temporaryDirectory
            .appendingPathComponent("gbx-cua-\(UUID().uuidString).png")
        defer { try? FileManager.default.removeItem(at: tmpURL) }

        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: "/usr/sbin/screencapture")
        if fullScreen {
            proc.arguments = ["-x", "-m", tmpURL.path]
        } else if let wid = windowID {
            proc.arguments = ["-x", "-o", "-l", String(wid), tmpURL.path]
        } else {
            throw HelperError(message: "screencapture requires window_id or full_screen=true")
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
        return decoded
    }

    #if compiler(>=5.9)
    @available(macOS 14.0, *)
    private func captureWithScreenCaptureKit(
        windowID: Int?,
        childWindowIDs: [Int] = [],
        fullScreen: Bool,
        displayScale: Double,
        maxDim: Int,
        hasRegion: Bool
    ) -> (CGImage?, Bool) {
        // Isolate ScreenCaptureKit into a one-shot child invocation of this binary.
        // Calling SCShareableContent/SCScreenshotManager inside a long-lived
        // non-bundled CLI initializes ReplayKit's RPDaemonProxy XPC connection to
        // replayd keyed by executablePath; two concurrent helpers sharing the same
        // cached binary path otherwise enter a high-frequency XPC cancellation/reconnect
        // livelock and accumulate memory. Running SCK in a short-lived serialized child
        // ensures the resident helper never opens a replayd connection and any wedged
        // SCK call is cleanly killed on timeout.
        let exeURL = Bundle.main.executableURL ?? URL(fileURLWithPath: CommandLine.arguments[0])
        let tmpURL = FileManager.default.temporaryDirectory
            .appendingPathComponent("gbx-sck-\(UUID().uuidString).rgba")
        defer { try? FileManager.default.removeItem(at: tmpURL) }

        var reqObj: [String: Any] = [
            "child_window_ids": childWindowIDs,
            "full_screen": fullScreen,
            "display_scale": displayScale,
            "max_dim": maxDim,
            "has_region": hasRegion
        ]
        if let wid = windowID {
            reqObj["window_id"] = wid
        }
        guard let reqData = try? JSONSerialization.data(withJSONObject: reqObj, options: []),
              let reqJSON = String(data: reqData, encoding: .utf8)
        else {
            return (nil, false)
        }

        let proc = Process()
        proc.executableURL = exeURL
        proc.arguments = ["--sck-capture", tmpURL.path, reqJSON]
        proc.standardInput = FileHandle.nullDevice
        proc.standardOutput = FileHandle.nullDevice
        proc.standardError = FileHandle.nullDevice

        let exitSem = DispatchSemaphore(value: 0)
        proc.terminationHandler = { _ in exitSem.signal() }
        do {
            try proc.run()
        } catch {
            return (nil, false)
        }

        if exitSem.wait(timeout: .now() + 4.0) == .timedOut {
            let pid = proc.processIdentifier
            proc.terminate()
            if exitSem.wait(timeout: .now() + 0.25) == .timedOut && pid > 0 {
                _ = kill(pid, SIGKILL)
                _ = exitSem.wait(timeout: .now() + 0.5)
            }
            return (nil, true)
        }
        guard proc.terminationStatus == 0 else {
            return (nil, false)
        }
        return (readRawRGBAImage(fromPath: tmpURL.path), false)
    }
    #endif

    // Lightweight capture helper used by scroll verify_change.
    private func captureWindowLumaFingerprint(windowID: Int, winDTO: WindowDTO?) -> [UInt8]? {
        guard windowID > 0, CGPreflightScreenCaptureAccess() else { return nil }
        let win = winDTO ?? queryWindowByID(windowID)
        let scale = (win?.display_scale ?? 2.0) > 0 ? (win?.display_scale ?? 2.0) : 2.0
        let childWIDs = win.map { findCoLocatedChildWindowIDs(for: $0) } ?? []
        var img: CGImage?
        #if compiler(>=5.9)
        if #available(macOS 14.0, *) {
            let (scImg, _) = captureWithScreenCaptureKit(
                windowID: windowID,
                childWindowIDs: childWIDs,
                fullScreen: false,
                displayScale: scale,
                maxDim: 320,
                hasRegion: false
            )
            if let scImg, !analyzeImageBlankness(scImg).isBlank {
                img = scImg
            }
        }
        #endif
        if img == nil, let cliImg = try? captureWithScreencaptureCLI(windowID: windowID, fullScreen: false, sckTimedOut: false) {
            if !analyzeImageBlankness(cliImg).isBlank {
                img = cliImg
            } else if let firstChild = childWIDs.first,
                      let childImg = try? captureWithScreencaptureCLI(windowID: firstChild, fullScreen: false, sckTimedOut: false),
                      !analyzeImageBlankness(childImg).isBlank
            {
                img = childImg
            }
        }
        guard let validImg = img else { return nil }
        return computeLumaFingerprint(validImg, side: 32)
    }

    // MARK: - Native Host OCR (Apple Vision VNRecognizeTextRequest)

    private func visionBoxToTopLeftPixels(normBox: CGRect, imageWidth: Int, imageHeight: Int) -> [Double] {
        let w = Double(imageWidth)
        let h = Double(imageHeight)
        let px = max(0.0, min(w, Double(normBox.origin.x) * w))
        let py = max(0.0, min(h, (1.0 - Double(normBox.origin.y) - Double(normBox.size.height)) * h))
        let pw = max(0.0, min(w - px, Double(normBox.size.width) * w))
        let ph = max(0.0, min(h - py, Double(normBox.size.height) * h))
        return [round1(px), round1(py), round1(pw), round1(ph)]
    }

    private func decodeCGImageFromOCRParams(_ params: [String: Any]) throws -> CGImage {
        if let rawB64 = (params["image_base64"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !rawB64.isEmpty {
            var cleaned = rawB64
            if let commaIdx = cleaned.firstIndex(of: ","), cleaned[..<commaIdx].contains("base64") {
                cleaned = String(cleaned[cleaned.index(after: commaIdx)...])
            }
            guard let data = Data(base64Encoded: cleaned, options: .ignoreUnknownCharacters), !data.isEmpty else {
                throw HelperError(message: "ocr_image failed to decode base64 image payload")
            }
            guard let src = CGImageSourceCreateWithData(data as CFData, nil),
                  let img = CGImageSourceCreateImageAtIndex(src, 0, nil)
            else {
                throw HelperError(message: "ocr_image failed to decode PNG/JPEG image from image_base64")
            }
            return img
        }
        if let rawPath = (params["image_path"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !rawPath.isEmpty {
            let url = URL(fileURLWithPath: rawPath)
            guard FileManager.default.fileExists(atPath: url.path) else {
                throw HelperError(message: "ocr_image image_path not found: \(rawPath)")
            }
            guard let src = CGImageSourceCreateWithURL(url as CFURL, nil),
                  let img = CGImageSourceCreateImageAtIndex(src, 0, nil)
            else {
                throw HelperError(message: "ocr_image failed to decode image from image_path: \(rawPath)")
            }
            return img
        }
        throw HelperError(message: "ocr_image requires 'image_base64' or 'image_path'")
    }

    private func opOCRImage(params: [String: Any]) throws -> [String: Any] {
        let cgImg = try decodeCGImageFromOCRParams(params)
        let width = cgImg.width
        let height = cgImg.height
        let fast = (params["fast"] as? Bool) ?? false
        var languages = ["zh-Hans", "en-US"]
        if let rawLangs = params["languages"] as? [Any] {
            let parsed = rawLangs.compactMap { ($0 as? String)?.trimmingCharacters(in: .whitespacesAndNewlines) }.filter { !$0.isEmpty }
            if !parsed.isEmpty {
                languages = parsed
            }
        }

        let request = VNRecognizeTextRequest()
        request.recognitionLevel = fast ? .fast : .accurate
        request.usesLanguageCorrection = !fast
        request.recognitionLanguages = languages

        let handler = VNImageRequestHandler(cgImage: cgImg, options: [:])
        do {
            try handler.perform([request])
        } catch {
            throw HelperError(message: "Apple Vision OCR failed: \(error.localizedDescription)")
        }

        var rawItems: [(text: String, conf: Double, box: [Double])] = []
        for obs in request.results ?? [] {
            guard let top = obs.topCandidates(1).first else { continue }
            let text = top.string.trimmingCharacters(in: .whitespacesAndNewlines)
            if text.isEmpty { continue }
            let box = visionBoxToTopLeftPixels(normBox: obs.boundingBox, imageWidth: width, imageHeight: height)
            rawItems.append((text: text, conf: round4(Double(top.confidence)), box: box))
        }

        // Reading order: top-to-bottom (grouping text on the same line within 12px), then left-to-right.
        rawItems.sort { a, b in
            if abs(a.box[1] - b.box[1]) > 12.0 {
                return a.box[1] < b.box[1]
            }
            return a.box[0] < b.box[0]
        }

        let items: [[String: Any]] = rawItems.map { item in
            [
                "text": item.text,
                "confidence": item.conf,
                "box": item.box
            ]
        }
        return [
            "engine": "apple_vision",
            "width": width,
            "height": height,
            "items": items
        ]
    }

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

    private func composeViewportRegion(windowBounds: CGRect, viewportFrame: CGRect, subRegion: CGRect?) -> CGRect? {
        let clamped = viewportFrame.intersection(windowBounds)
        guard !clamped.isNull, clamped.width > 4, clamped.height > 4 else {
            return nil
        }
        let baseRel = CGRect(
            x: clamped.origin.x - windowBounds.origin.x,
            y: clamped.origin.y - windowBounds.origin.y,
            width: clamped.width,
            height: clamped.height
        )
        guard let sub = subRegion, sub.width > 4, sub.height > 4 else {
            return baseRel
        }
        let shifted = CGRect(
            x: baseRel.origin.x + sub.origin.x,
            y: baseRel.origin.y + sub.origin.y,
            width: sub.width,
            height: sub.height
        )
        let inter = shifted.intersection(baseRel)
        guard !inter.isNull, inter.width > 4, inter.height > 4 else {
            return nil
        }
        return inter
    }

    private func opScreenshot(params: [String: Any], resolvedWindow: WindowDTO? = nil) throws -> [String: Any] {
        if !CGPreflightScreenCaptureAccess() {
            throw HelperError(message: "macOS Screen Recording permission is required; grant access to your terminal/host app in System Settings -> Privacy & Security -> Screen & System Audio Recording")
        }
        let allowedApps = try parseAllowedAppsPolicy(params)
        let fullScreen = (params["full_screen"] as? Bool) ?? false
        let webOnly = (params["web_only"] as? Bool) ?? false
        if fullScreen && webOnly {
            throw HelperError(message: "web_only screenshot cannot be combined with full_screen=true")
        }
        if fullScreen && !allowedApps.isEmpty {
            throw HelperError(message: "full_screen screenshot is disabled when --allow-app restrictions are active")
        }
        let maxDim = min(max(intParam(params["max_dim"]) ?? 1280, 320), 2048)
        let format = ((params["format"] as? String) ?? "png").lowercased()
        let quality = min(max(doubleParam(params["quality"]) ?? 0.85, 0.3), 1.0)
        let annotate = (params["annotate"] as? Bool) ?? false
        let engine = ((params["engine"] as? String) ?? "auto").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if engine != "auto" && engine != "screencapturekit" && engine != "screencapture" {
            throw HelperError(message: "invalid engine '\(engine)'; expected 'auto', 'screencapturekit', or 'screencapture'")
        }
        let saveTemp = (params["save_temp"] as? Bool) ?? false
        let outputPathRaw = ((params["output_path"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let validatedOutputPath: String? = outputPathRaw.isEmpty ? nil : try validateSafeOutputPath(outputPathRaw)
        let screenLocked = isScreenLocked()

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

        var webViewportRegion: CGRect?
        var shotWebURL: String?
        var shotWebTitle: String?
        if webOnly, let win = targetWin {
            try requireAccessibility()
            let axWin = try requireAXWindow(for: win, action: "screenshot")
            var webArea = findDescendantByRole(axWin, role: "AXWebArea")
            if webArea == nil {
                usleep(120_000)
                webArea = findDescendantByRole(axWin, role: "AXWebArea")
            }
            guard let wa = webArea, let waFrame = axFrame(wa) else {
                throw HelperError(message: "web_only screenshot failed: no visible AXWebArea found in window_id \(win.window_id); omit web_only to capture the full window")
            }
            var subRegion: CGRect?
            if let region = params["region"] as? [String: Any],
               let rx = doubleParam(region["x"]),
               let ry = doubleParam(region["y"]),
               let rw = doubleParam(region["width"]),
               let rh = doubleParam(region["height"]),
               rw > 4, rh > 4
            {
                subRegion = CGRect(x: rx, y: ry, width: rw, height: rh)
            }
            guard let composed = composeViewportRegion(windowBounds: logicalBounds, viewportFrame: waFrame, subRegion: subRegion) else {
                throw HelperError(message: "web_only screenshot failed: webpage viewport bounds do not intersect window_id \(win.window_id)")
            }
            webViewportRegion = composed
            shotWebURL = axURL(wa, "AXURL")?.absoluteString
            shotWebTitle = truncateText(axString(wa, kAXTitleAttribute), limit: 300)
        }

        let childWindowIDs: [Int] = (!fullScreen && targetWin != nil) ? findCoLocatedChildWindowIDs(for: targetWin!) : []

        let hasRegion: Bool = {
            if webViewportRegion != nil {
                return true
            }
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
        var sckBlankFallback = false
        var isBlankFrame = false

        if engine != "screencapture" {
            #if compiler(>=5.9)
            if #available(macOS 14.0, *) {
                let (scImg, timedOut) = captureWithScreenCaptureKit(
                    windowID: targetWin?.window_id,
                    childWindowIDs: childWindowIDs,
                    fullScreen: fullScreen,
                    displayScale: displayScale,
                    maxDim: maxDim,
                    hasRegion: hasRegion
                )
                sckTimedOut = timedOut
                if let scImg {
                    let blankCheck = analyzeImageBlankness(scImg)
                    if !blankCheck.isBlank || engine == "screencapturekit" {
                        capturedImg = scImg
                        captureEngine = "screencapturekit"
                        isBlankFrame = blankCheck.isBlank
                    } else {
                        // SCK returned a blank/transparent frame in auto mode; fall back to screencapture CLI.
                        sckBlankFallback = true
                    }
                }
            }
            #endif
            if capturedImg == nil && engine == "screencapturekit" {
                let note = sckTimedOut ? " (timed out after 4s)" : ""
                throw HelperError(message: "ScreenCaptureKit capture failed\(note); retry with engine='auto' or engine='screencapture'")
            }
        }

        if capturedImg == nil {
            var cliImg = try captureWithScreencaptureCLI(
                windowID: targetWin?.window_id,
                fullScreen: fullScreen,
                sckTimedOut: sckTimedOut
            )
            var cliBlank = analyzeImageBlankness(cliImg)
            if cliBlank.isBlank && !fullScreen && engine == "auto", let firstChild = childWindowIDs.first {
                if let childImg = try? captureWithScreencaptureCLI(windowID: firstChild, fullScreen: false, sckTimedOut: false) {
                    let childBlank = analyzeImageBlankness(childImg)
                    if !childBlank.isBlank {
                        cliImg = childImg
                        cliBlank = childBlank
                    }
                }
            }
            capturedImg = cliImg
            captureEngine = "screencapture"
            isBlankFrame = cliBlank.isBlank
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

        let effectiveRegion: CGRect? = {
            if let wr = webViewportRegion {
                return wr
            }
            if let region = params["region"] as? [String: Any],
               let rx = doubleParam(region["x"]),
               let ry = doubleParam(region["y"]),
               let rw = doubleParam(region["width"]),
               let rh = doubleParam(region["height"])
            {
                return CGRect(x: rx, y: ry, width: rw, height: rh)
            }
            return nil
        }()

        if let effRegion = effectiveRegion,
           let crop = computeCropRect(
               region: effRegion,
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
                if webOnly {
                    inspParams["web_only"] = true
                }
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

        // Do not pollute lastShot coordinate mapping with a blank/lock-screen frame.
        if !isBlankFrame {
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
        }

        var savedPath: String?
        if let outPath = validatedOutputPath {
            let outURL = URL(fileURLWithPath: outPath)
            let parentDir = outURL.deletingLastPathComponent()
            try FileManager.default.createDirectory(at: parentDir, withIntermediateDirectories: true)
            // Re-verify target is not a symlink right before writing.
            _ = try validateSafeOutputPath(outPath)
            try encoded.write(to: outURL)
            savedPath = outPath
        } else if saveTemp {
            let ext = (format == "jpeg" || format == "jpg") ? "jpg" : "png"
            let tag = fullScreen ? "screen" : "win-\(targetWin?.window_id ?? 0)"
            let tmpURL = FileManager.default.temporaryDirectory
                .appendingPathComponent("gbx-ui-\(tag)-\(UUID().uuidString.prefix(8)).\(ext)")
            try encoded.write(to: tmpURL)
            savedPath = tmpURL.path
        }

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
        if webOnly {
            out["web_only"] = true
            if let u = shotWebURL, !u.isEmpty { out["web_url"] = u }
            if let t = shotWebTitle, !t.isEmpty { out["web_title"] = t }
        }
        if sckBlankFallback {
            out["sck_blank_fallback"] = true
        }
        if isBlankFrame {
            out["blank_frame"] = true
        }
        if screenLocked {
            out["screen_locked"] = true
        }
        if let savedPath {
            out["saved_path"] = savedPath
        }
        if !childWindowIDs.isEmpty {
            out["child_window_ids"] = childWindowIDs
        }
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

    private func parseQualifiedRefKey(_ raw: String) -> (snapID: Int, bare: String)? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard trimmed.hasPrefix("s"), let colonIdx = trimmed.firstIndex(of: ":") else {
            return nil
        }
        let numStart = trimmed.index(after: trimmed.startIndex)
        guard numStart < colonIdx, let sid = Int(trimmed[numStart..<colonIdx]), sid > 0 else {
            return nil
        }
        let bare = String(trimmed[trimmed.index(after: colonIdx)...]).trimmingCharacters(in: .whitespacesAndNewlines)
        guard !bare.isEmpty else { return nil }
        return (sid, bare)
    }

    private func evaluateRefFreshness(
        ref: String,
        entrySnapshotID: Int,
        latestTargetSnapshotID: Int?,
        expectedWindowID: Int,
        entryWindowID: Int,
        windowStillExists: Bool,
        entryRole: String,
        entryLabel: String?,
        entryHadFrame: Bool,
        liveRole: String?,
        liveLabel: String?,
        liveWindowID: Int?,
        liveFrame: CGRect?,
        liveAXStatus: AXError
    ) -> String? {
        if let latest = latestTargetSnapshotID, entrySnapshotID < latest {
            return "stale ui ref '\(ref)': snapshot s\(entrySnapshotID) has been superseded by snapshot s\(latest); use a ref from s\(latest) or re-run ui_inspect"
        }
        if expectedWindowID > 0 && entryWindowID > 0 && entryWindowID != expectedWindowID {
            return "stale ui ref '\(ref)': handle belongs to window_id \(entryWindowID), not requested window_id \(expectedWindowID); re-run ui_inspect"
        }
        if entryWindowID > 0 && !windowStillExists {
            return "stale ui ref '\(ref)': target window_id \(entryWindowID) no longer exists; call ui_list_windows and ui_inspect again"
        }
        if liveAXStatus == .invalidUIElement || liveAXStatus == .cannotComplete || liveAXStatus == .notImplemented {
            return "stale ui ref '\(ref)': accessibility element is no longer valid (code \(liveAXStatus.rawValue), DOM or window changed); call ui_inspect again"
        }
        guard let lr = liveRole, !lr.isEmpty else {
            return "stale ui ref '\(ref)': accessibility element is detached or has no live role; call ui_inspect again"
        }
        if !entryRole.isEmpty && lr != entryRole {
            return "stale ui ref '\(ref)': element role changed from '\(entryRole)' to '\(lr)' (DOM or UI changed); call ui_inspect again"
        }
        if entryWindowID > 0, let lw = liveWindowID, lw > 0, lw != entryWindowID {
            return "stale ui ref '\(ref)': element moved from window_id \(entryWindowID) to window_id \(lw); call ui_inspect again"
        }
        if entryHadFrame {
            if liveFrame == nil || liveFrame!.width < 1 || liveFrame!.height < 1 {
                return "stale ui ref '\(ref)': element is no longer visible (detached or collapsed to zero size); call ui_inspect again"
            }
        }
        let labelVolatileRoles: Set<String> = [
            "AXTextField", "AXTextArea", "AXComboBox", "AXSearchField", "AXSecureTextField",
            "AXSlider", "AXIncrementor", "AXStaticText", "AXWebArea", "AXGroup",
            "AXPopUpButton", "AXMenuBarItem"
        ]
        if !labelVolatileRoles.contains(entryRole),
           let oldLbl = entryLabel?.trimmingCharacters(in: .whitespacesAndNewlines), !oldLbl.isEmpty,
           let newLbl = liveLabel?.trimmingCharacters(in: .whitespacesAndNewlines), !newLbl.isEmpty,
           oldLbl != newLbl
        {
            return "stale ui ref '\(ref)': element label changed from '\(oldLbl)' to '\(newLbl)' (DOM or UI changed); call ui_inspect again"
        }
        return nil
    }

    private func validateLiveRefEntry(_ entry: RefEntry, ref: String, expectedWindowID: Int) throws {
        let latestTargetSnap: Int? = (entry.scope == "window" && entry.windowID > 0)
            ? latestSnapshotByWindow[entry.windowID]
            : latestSnapshotByScope[entry.scope]

        // Fast fail on superseded generation, window_id mismatch, or closed window before AX IPC.
        if let latest = latestTargetSnap, entry.snapshotID < latest {
            throw HelperError(message: "stale ui ref '\(ref)': snapshot s\(entry.snapshotID) has been superseded by snapshot s\(latest); use a ref from s\(latest) or re-run ui_inspect")
        }
        if expectedWindowID > 0 && entry.windowID > 0 && entry.windowID != expectedWindowID {
            throw HelperError(message: "stale ui ref '\(ref)': handle belongs to window_id \(entry.windowID), not requested window_id \(expectedWindowID); re-run ui_inspect")
        }
        let winExists = (entry.windowID <= 0) || (queryWindowByID(entry.windowID) != nil)
        if !winExists {
            throw HelperError(message: "stale ui ref '\(ref)': target window_id \(entry.windowID) no longer exists; call ui_list_windows and ui_inspect again")
        }

        var rawValues: CFArray?
        let batchStatus = AXUIElementCopyMultipleAttributeValues(
            entry.element,
            CUAHelper.liveRefBatchAttrs,
            AXCopyMultipleAttributeOptions(rawValue: 0),
            &rawValues
        )
        var liveAXStatus: AXError = batchStatus
        var liveRole: String?
        var liveTitle: String?
        var liveDesc: String?
        var liveWinID: Int?

        if batchStatus == .success, let arr = rawValues as? [Any], arr.count == 5 {
            liveRole = cfToString(arr[0])
            liveTitle = cfToString(arr[2])
            liveDesc = cfToString(arr[3])
            if !isAXErrorSentinel(arr[4]), let winEl = asAXElement(arr[4] as CFTypeRef) {
                liveWinID = axWindowID(winEl)
            }
        } else if batchStatus != .invalidUIElement && batchStatus != .cannotComplete && batchStatus != .notImplemented {
            var rawRole: CFTypeRef?
            let roleErr = AXUIElementCopyAttributeValue(entry.element, kAXRoleAttribute as CFString, &rawRole)
            liveAXStatus = roleErr
            if roleErr == .success {
                liveRole = cfToString(rawRole)
                liveTitle = axString(entry.element, kAXTitleAttribute)
                liveDesc = axString(entry.element, kAXDescriptionAttribute)
            }
        }

        let liveLabel = normalizeRefLabel(liveTitle, liveDesc)
        let liveFrame = (liveAXStatus == .success && !(liveRole ?? "").isEmpty) ? axFrame(entry.element) : nil

        if let reason = evaluateRefFreshness(
            ref: ref,
            entrySnapshotID: entry.snapshotID,
            latestTargetSnapshotID: latestTargetSnap,
            expectedWindowID: expectedWindowID,
            entryWindowID: entry.windowID,
            windowStillExists: winExists,
            entryRole: entry.role,
            entryLabel: entry.label,
            entryHadFrame: entry.frame != nil,
            liveRole: liveRole,
            liveLabel: liveLabel,
            liveWindowID: liveWinID,
            liveFrame: liveFrame,
            liveAXStatus: liveAXStatus
        ) {
            throw HelperError(message: reason)
        }
    }

    private func lookupRef(_ ref: String, allowedApps: [String], expectedWindowID: Int = 0, validateLive: Bool = true) throws -> (RefEntry, String?) {
        let key = ref.trimmingCharacters(in: .whitespacesAndNewlines)
        let parsedQual = parseQualifiedRefKey(key)
        let isQualified = key.contains(":")
        var found: RefEntry?
        if let q = parsedQual {
            if let map = snapshotRefs[q.snapID] {
                found = map[key] ?? map[q.bare]
            }
            if found == nil {
                if q.snapID > snapshotSeq {
                    throw HelperError(message: "invalid ui ref '\(key)': snapshot s\(q.snapID) does not exist (current snapshot is s\(snapshotSeq)); call ui_inspect again")
                }
                if snapshotRefs[q.snapID] == nil {
                    throw HelperError(message: "expired ui ref '\(key)': snapshot s\(q.snapID) is no longer active (current snapshot is s\(snapshotSeq)); call ui_inspect again")
                }
                throw HelperError(message: "unknown ui ref '\(key)' in snapshot s\(q.snapID); call ui_inspect again")
            }
        } else if let e = latestRefs[key] {
            found = e
        } else {
            for snapID in snapshotRefs.keys.sorted(by: >) {
                if let e = snapshotRefs[snapID]?[key] {
                    found = e
                    break
                }
            }
        }
        guard let entry = found else {
            throw HelperError(message: "unknown or expired ui ref '\(key)'; call ui_inspect again to refresh refs")
        }
        if !(entry.bundleID == "com.apple.dock" && allowedApps.isEmpty) {
            try ensureAppPermitted(appName: entry.appName, bundleName: entry.bundleName, bundleID: entry.bundleID, allowedApps: allowedApps)
        }
        if expectedWindowID > 0 && entry.windowID > 0 && entry.windowID != expectedWindowID {
            let prefix = isQualified ? "stale ui ref" : "bare ref"
            throw HelperError(message: "\(prefix) '\(key)' belongs to window_id \(entry.windowID), not requested window_id \(expectedWindowID); pass a ref from window_id \(expectedWindowID) or re-run ui_inspect")
        }
        if validateLive {
            try validateLiveRefEntry(entry, ref: key, expectedWindowID: expectedWindowID)
        }
        var warning: String?
        if !isQualified && snapshotSeq > 1 && snapshotRefs.count > 1 {
            warning = "bare ref '\(key)' resolved against latest snapshot s\(entry.snapshotID); pass qualified '\(entry.qualifiedRef)' to avoid stale handle mismatches"
        }
        return (entry, warning)
    }

    private enum OcclusionPolicy: String {
        case raise
        case error
        case warn
    }

    private func parseOcclusionPolicy(_ params: [String: Any]) throws -> OcclusionPolicy {
        guard let raw = (params["on_occluded"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty else {
            return .raise
        }
        guard let policy = OcclusionPolicy(rawValue: raw.lowercased()) else {
            throw HelperError(message: "invalid on_occluded '\(raw)'; expected 'raise', 'error', or 'warn'")
        }
        return policy
    }

    private func processParentPID(_ pid: pid_t) -> pid_t? {
        guard pid > 1 else { return nil }
        var info = proc_bsdinfo()
        let size = Int32(MemoryLayout<proc_bsdinfo>.stride)
        let ret = proc_pidinfo(pid, PROC_PIDTBSDINFO, 0, &info, size)
        guard ret == size, info.pbi_ppid > 1 else { return nil }
        return pid_t(info.pbi_ppid)
    }

    private func processExecutablePath(_ pid: pid_t) -> String? {
        guard pid > 0 else { return nil }
        var buf = [CChar](repeating: 0, count: 4096)
        let len = proc_pidpath(pid, &buf, UInt32(buf.count))
        guard len > 0 else { return nil }
        return String(cString: buf)
    }

    private func enclosingAppBundlePath(_ path: String) -> String? {
        let lower = path.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if let r = lower.range(of: ".app/") {
            return String(lower[..<r.lowerBound]) + ".app"
        }
        if lower.hasSuffix(".app") {
            return lower
        }
        return nil
    }

    private func areProcessesRelated(_ pidA: pid_t, _ pidB: pid_t) -> Bool {
        if pidA <= 0 || pidB <= 0 { return false }
        if pidA == pidB { return true }
        let ppidA = processParentPID(pidA)
        let ppidB = processParentPID(pidB)
        if ppidA == pidB || ppidB == pidA { return true }
        if let pa = ppidA, let pb = ppidB, pa > 1, pa == pb { return true }
        if let pathA = processExecutablePath(pidA), let pathB = processExecutablePath(pidB),
           let appA = enclosingAppBundlePath(pathA), let appB = enclosingAppBundlePath(pathB),
           appA == appB
        {
            return true
        }
        let runA = NSRunningApplication(processIdentifier: pidA)
        let runB = NSRunningApplication(processIdentifier: pidB)
        if let urlA = runA?.bundleURL?.path, let urlB = runB?.bundleURL?.path,
           let appA = enclosingAppBundlePath(urlA), let appB = enclosingAppBundlePath(urlB),
           appA == appB
        {
            return true
        }
        let bidA = (runA?.bundleIdentifier ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let bidB = (runB?.bundleIdentifier ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if !bidA.isEmpty && !bidB.isEmpty {
            if bidA == bidB || bidA.hasPrefix(bidB + ".") || bidB.hasPrefix(bidA + ".") {
                return true
            }
        }
        return false
    }

    private func isCoLocatedAttachedBounds(target: CGRect, candidate: CGRect) -> Bool {
        let inter = target.intersection(candidate)
        if inter.isNull || inter.width < 10 || inter.height < 10 {
            return false
        }
        let targetArea = target.width * target.height
        let candArea = candidate.width * candidate.height
        guard targetArea > 0, candArea > 0 else { return false }
        let interArea = inter.width * inter.height
        let candInsideTarget = (interArea / candArea) >= 0.85
            && candidate.minX >= target.minX - 24
            && candidate.maxX <= target.maxX + 24
            && candidate.minY >= target.minY - 24
            && candidate.maxY <= target.maxY + 24
            && (interArea / targetArea) >= 0.50
        let unionArea = targetArea + candArea - interArea
        let iou = unionArea > 0 ? (interArea / unionArea) : 0
        return candInsideTarget || iou >= 0.70
    }

    private func isSameLogicalWindowTarget(
        targetPID: pid_t?,
        targetWindowID: Int,
        targetBounds: CGRect?,
        topWindowID: Int,
        topPID: pid_t,
        topBounds: CGRect,
        explicitPID: pid_t? = nil,
        candidatePIDs: Set<pid_t> = [],
        isRelatedProcess: (pid_t, pid_t) -> Bool
    ) -> Bool {
        if targetWindowID > 0 {
            if topWindowID == targetWindowID {
                return true
            }
            // Same PID with a different CGWindowID means another window of the same app
            // is covering the target window.
            if let tPID = targetPID, tPID > 0, topPID == tPID {
                return false
            }
            // Co-located attached child/host renderer window (e.g. WeChatAppEx inside WeChat)
            // shares bounds with the target window and belongs to a related or explicitly paired PID.
            guard let tBounds = targetBounds,
                  isCoLocatedAttachedBounds(target: tBounds, candidate: topBounds)
            else {
                return false
            }
            if let ep = explicitPID, ep > 0, topPID == ep {
                return true
            }
            if candidatePIDs.contains(topPID) {
                if let tPID = targetPID, tPID > 0 {
                    return isRelatedProcess(tPID, topPID)
                }
                return true
            }
            if let tPID = targetPID, tPID > 0 {
                return isRelatedProcess(tPID, topPID)
            }
            return false
        }
        if let tPID = targetPID, tPID > 0 {
            if topPID == tPID {
                return true
            }
            if let ep = explicitPID, ep > 0, topPID == ep {
                return true
            }
            if let tBounds = targetBounds,
               isCoLocatedAttachedBounds(target: tBounds, candidate: topBounds),
               isRelatedProcess(tPID, topPID)
            {
                return true
            }
            return false
        }
        return true
    }

    private func topWindowAt(_ pt: CGPoint) -> TopWindowHit? {
        guard let rawList = CGWindowListCopyWindowInfo([.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID) as? [[String: Any]] else {
            return nil
        }
        var appCache: [pid_t: NSRunningApplication] = [:]
        for info in rawList {
            guard let hit = topWindowHitFromCGInfo(info, appCache: &appCache),
                  hit.bounds.contains(pt)
            else {
                continue
            }
            return hit
        }
        return nil
    }

    private func checkOcclusion(
        at pt: CGPoint,
        targetPID: pid_t?,
        targetWindowID: Int,
        targetWindowBounds: CGRect? = nil,
        explicitPID: pid_t? = nil,
        background: Bool,
        allowedApps: [String],
        enforceOccluderAllowlist: Bool = true
    ) throws -> TopWindowHit? {
        guard let top = topWindowAt(pt) else {
            return nil
        }
        // Always guard against blocked sensitive system apps covering a target coordinate.
        if isBlockedApp(appName: top.appName, bundleName: top.bundleName, bundleID: top.bundleID) {
            throw HelperError(message: "target point (\(round1(Double(pt.x))), \(round1(Double(pt.y)))) is covered by blocked sensitive system application \(top.appName) (\(top.bundleID))")
        }
        var effBounds = targetWindowBounds
        var effPID = targetPID
        if targetWindowID > 0 && (effBounds == nil || effPID == nil) {
            if let w = queryWindowByID(targetWindowID) {
                if effBounds == nil {
                    effBounds = CGRect(x: w.bounds.x, y: w.bounds.y, width: w.bounds.width, height: w.bounds.height)
                }
                if effPID == nil {
                    effPID = w.pid
                }
            }
        }
        var candSet: Set<pid_t> = []
        if effBounds != nil,
           let cands = try? collectAXCandidatePIDs(
               primaryPID: effPID,
               explicitPID: explicitPID,
               windowBounds: effBounds,
               at: pt,
               allowedApps: allowedApps
           )
        {
            candSet = Set(cands)
        }
        let sameTarget = isSameLogicalWindowTarget(
            targetPID: effPID,
            targetWindowID: targetWindowID,
            targetBounds: effBounds,
            topWindowID: top.windowID,
            topPID: top.pid,
            topBounds: top.bounds,
            explicitPID: explicitPID,
            candidatePIDs: candSet,
            isRelatedProcess: areProcessesRelated
        )
        if !sameTarget {
            if !background && enforceOccluderAllowlist {
                try ensureAppPermitted(appName: top.appName, bundleName: top.bundleName, bundleID: top.bundleID, allowedApps: allowedApps)
            }
            return top
        }
        return nil
    }

    private func currentFrontmostPID() -> pid_t? {
        pumpMainRunLoop()
        return NSWorkspace.shared.frontmostApplication?.processIdentifier
    }

    private func restoreFrontmostApp(previousPID: pid_t?, activatedPID: pid_t?) -> Bool {
        guard let prev = previousPID, prev > 0 else { return false }
        if let act = activatedPID, act == prev { return false }
        if let app = NSRunningApplication(processIdentifier: prev), !app.isTerminated {
            usleep(40_000)
            let appEl = makeAppAXElement(prev, timeout: 1.0)
            let axOK = (AXUIElementSetAttributeValue(appEl, kAXFrontmostAttribute as CFString, kCFBooleanTrue) == .success)
            let ok = app.activate(options: [])
            return ok || axOK
        }
        return false
    }

    private struct ActivationResult {
        var appActivated: Bool = false
        var usedForceActivate: Bool = false
        var axFrontmostSet: Bool = false
        var axMainSet: Bool = false
        var axRaiseStatus: AXError?
        var axRaiseSucceeded: Bool = false
        var frontmostPIDAfter: pid_t?
        var occludedAfter: TopWindowHit?
    }

    @discardableResult
    private func activateApp(
        pid: pid_t,
        axWin: AXUIElement? = nil,
        targetWindow: WindowDTO? = nil,
        verifyPoint: CGPoint? = nil,
        explicitPID: pid_t? = nil,
        allowedApps: [String] = [],
        skipIfAlreadyFrontAndUnoccluded: Bool = false
    ) throws -> ActivationResult {
        var res = ActivationResult()
        let appEl = makeAppAXElement(pid, timeout: 1.5)
        let running = NSRunningApplication(processIdentifier: pid)

        let freshWin: WindowDTO? = targetWindow.flatMap { queryWindowByID($0.window_id) ?? $0 }
        let targetWID = freshWin?.window_id ?? targetWindow?.window_id ?? 0
        let targetBounds: CGRect? = freshWin.map { CGRect(x: $0.bounds.x, y: $0.bounds.y, width: $0.bounds.width, height: $0.bounds.height) }
        let checkPt: CGPoint? = {
            if let verifyPoint { return verifyPoint }
            if let rect = targetBounds, rect.width >= 4, rect.height >= 4 {
                return visibleSamplePoint(for: rect, displays: allDisplays())
            }
            return nil
        }()

        if skipIfAlreadyFrontAndUnoccluded, let pt = checkPt {
            let curFront = currentFrontmostPID()
            let frontAlreadyMatches = curFront.map { $0 == pid || areProcessesRelated($0, pid) } ?? false
            if frontAlreadyMatches {
                let occ = try checkOcclusion(
                    at: pt,
                    targetPID: pid,
                    targetWindowID: targetWID,
                    targetWindowBounds: targetBounds,
                    explicitPID: explicitPID,
                    background: false,
                    allowedApps: allowedApps,
                    enforceOccluderAllowlist: false
                )
                if occ == nil {
                    res.appActivated = true
                    res.frontmostPIDAfter = curFront
                    return res
                }
            }
        }

        func applyAXRaiseAndMain() {
            if AXUIElementSetAttributeValue(appEl, kAXFrontmostAttribute as CFString, kCFBooleanTrue) == .success {
                res.axFrontmostSet = true
            }
            if let axWin {
                if AXUIElementSetAttributeValue(axWin, kAXMainAttribute as CFString, kCFBooleanTrue) == .success {
                    res.axMainSet = true
                }
                let raiseErr = AXUIElementPerformAction(axWin, kAXRaiseAction as CFString)
                res.axRaiseStatus = raiseErr
                if raiseErr == .success {
                    res.axRaiseSucceeded = true
                }
            }
        }

        // Phase 1: Cooperative activation + AXFrontmost + AXMain + checked AXRaise.
        if let running {
            res.appActivated = running.activate(options: [])
        }
        applyAXRaiseAndMain()
        usleep(80_000)

        res.frontmostPIDAfter = currentFrontmostPID()
        if let pt = checkPt {
            res.occludedAfter = try checkOcclusion(
                at: pt,
                targetPID: pid,
                targetWindowID: targetWID,
                targetWindowBounds: targetBounds,
                explicitPID: explicitPID,
                background: false,
                allowedApps: allowedApps,
                enforceOccluderAllowlist: false
            )
        }

        let frontMatches = res.frontmostPIDAfter.map { $0 == pid || areProcessesRelated($0, pid) } ?? false
        let needsEscalation = (res.occludedAfter != nil) || !frontMatches || (axWin != nil && !res.axRaiseSucceeded)

        // Phase 2: Escalate with activateIgnoringOtherApps (rawValue 1 << 1) + re-apply AXFrontmost/AXMain/AXRaise.
        if needsEscalation {
            res.usedForceActivate = true
            let ignoreOtherApps = NSApplication.ActivationOptions(rawValue: 1 << 1)
            if let running {
                let forced = running.activate(options: [ignoreOtherApps])
                res.appActivated = res.appActivated || forced
            }
            applyAXRaiseAndMain()
            usleep(120_000)

            res.frontmostPIDAfter = currentFrontmostPID()
            if let pt = checkPt {
                res.occludedAfter = try checkOcclusion(
                    at: pt,
                    targetPID: pid,
                    targetWindowID: targetWID,
                    targetWindowBounds: targetBounds,
                    explicitPID: explicitPID,
                    background: false,
                    allowedApps: allowedApps,
                    enforceOccluderAllowlist: false
                )
                if res.occludedAfter != nil {
                    // Brief settle pass in case WindowServer compositing lags by a frame.
                    usleep(80_000)
                    res.frontmostPIDAfter = currentFrontmostPID()
                    res.occludedAfter = try checkOcclusion(
                        at: pt,
                        targetPID: pid,
                        targetWindowID: targetWID,
                        targetWindowBounds: targetBounds,
                        explicitPID: explicitPID,
                        background: false,
                        allowedApps: allowedApps,
                        enforceOccluderAllowlist: false
                    )
                }
            }
        }
        return res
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

    private func ensureExplicitPIDPermitted(_ pid: pid_t, parentPID: pid_t?, allowedApps: [String]) throws {
        guard pid > 0 else { return }
        if let running = NSRunningApplication(processIdentifier: pid) {
            let aName = running.localizedName ?? ""
            let bName = running.bundleURL?.deletingPathExtension().lastPathComponent ?? aName
            let bID = running.bundleIdentifier ?? ""
            if isBlockedApp(appName: aName, bundleName: bName, bundleID: bID) {
                throw HelperError(message: "access to sensitive system application \(aName) (\(bID)) is blocked")
            }
            if isAppPermitted(appName: aName, bundleName: bName, bundleID: bID, allowedApps: allowedApps) {
                return
            }
            if let pp = parentPID, pp > 0, areProcessesRelated(pp, pid) {
                return
            }
            try ensureAppPermitted(appName: aName, bundleName: bName, bundleID: bID, allowedApps: allowedApps)
        }
    }

    private func splitScrollDeltas(dx: Int, dy: Int, steps: Int) -> [(dx: Int32, dy: Int32)] {
        let n = min(max(steps, 1), 30)
        if n == 1 {
            return [(Int32(dx), Int32(dy))]
        }
        var out: [(dx: Int32, dy: Int32)] = []
        out.reserveCapacity(n)
        var remX = dx
        var remY = dy
        for i in 0..<n {
            let left = n - i
            let sx = remX / left
            let sy = remY / left
            remX -= sx
            remY -= sy
            out.append((Int32(sx), Int32(sy)))
        }
        return out
    }

    private func axDouble(_ el: AXUIElement, _ attr: String) -> Double? {
        var raw: CFTypeRef?
        guard AXUIElementCopyAttributeValue(el, attr as CFString, &raw) == .success, let val = raw else {
            return nil
        }
        if let d = val as? Double { return d }
        if let n = val as? NSNumber { return n.doubleValue }
        return nil
    }

    private func tryBackgroundAXScrollAtPoint(pid: pid_t, pt: CGPoint, dx: Int, dy: Int, unit: String) -> (method: String, pid: pid_t)? {
        let appEl = makeAppAXElement(pid)
        unlockWebAccessibility(appElement: appEl, pid: pid)
        var hit: AXUIElement?
        guard AXUIElementCopyElementAtPosition(appEl, Float(pt.x), Float(pt.y), &hit) == .success,
              var current = hit
        else {
            return nil
        }

        let vertical = (dy != 0 || dx == 0)
        let delta = vertical ? dy : dx
        if delta == 0 { return nil }

        for _ in 0..<12 {
            let role = axString(current, kAXRoleAttribute) ?? ""
            var scrollBar: AXUIElement?
            if role == "AXScrollBar" {
                scrollBar = current
            } else if role == "AXScrollArea" {
                let attr = vertical ? kAXVerticalScrollBarAttribute : kAXHorizontalScrollBarAttribute
                var rawBar: CFTypeRef?
                if AXUIElementCopyAttributeValue(current, attr as CFString, &rawBar) == .success,
                   let barEl = asAXElement(rawBar)
                {
                    scrollBar = barEl
                }
            }
            if let bar = scrollBar {
                if axIsSettable(bar, kAXValueAttribute), let curVal = axDouble(bar, kAXValueAttribute) {
                    // Negative dy scrolls down (higher scrollbar value towards 1.0).
                    let step = unit == "pixel" ? (Double(-delta) / 1200.0) : (Double(-delta) * 0.03)
                    let clampedStep = min(max(step, -0.5), 0.5)
                    let target = min(max(curVal + clampedStep, 0.0), 1.0)
                    if abs(target - curVal) >= 0.001,
                       AXUIElementSetAttributeValue(bar, kAXValueAttribute as CFString, NSNumber(value: target)) == .success
                    {
                        if let afterVal = axDouble(bar, kAXValueAttribute) {
                            if abs(afterVal - curVal) >= 0.0005 {
                                return ("ax_scroll_bar_value", pid)
                            }
                        } else {
                            return ("ax_scroll_bar_value", pid)
                        }
                    }
                }
                let actionName = (delta < 0) ? "AXIncrement" : "AXDecrement"
                let acts = axActions(bar)
                if acts.contains(actionName) {
                    let repeats = min(max(abs(unit == "pixel" ? delta / 40 : delta), 1), 8)
                    var anyOK = false
                    for _ in 0..<repeats {
                        if AXUIElementPerformAction(bar, actionName as CFString) == .success {
                            anyOK = true
                        }
                    }
                    if anyOK {
                        return ("ax_scroll_bar_action", pid)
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

    private func tryBackgroundAXScrollAcrossPIDs(pids: [pid_t], pt: CGPoint, dx: Int, dy: Int, unit: String) -> (method: String, pid: pid_t)? {
        for pid in pids {
            if let hit = tryBackgroundAXScrollAtPoint(pid: pid, pt: pt, dx: dx, dy: dy, unit: unit) {
                return hit
            }
        }
        return nil
    }

    private func collectAXCandidatePIDs(primaryPID: pid_t?, explicitPID: pid_t?, windowBounds: CGRect?, at pt: CGPoint, allowedApps: [String]) throws -> [pid_t] {
        var pids: [pid_t] = []
        func appendUnique(_ pid: pid_t) {
            if pid > 0 && !pids.contains(pid) {
                pids.append(pid)
            }
        }
        if let ep = explicitPID, ep > 0 {
            try ensureExplicitPIDPermitted(ep, parentPID: primaryPID, allowedApps: allowedApps)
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
                      isCoLocatedAttachedBounds(target: targetBounds, candidate: rect)
                else {
                    continue
                }
                if let pp = primaryPID, pp > 0, !areProcessesRelated(pp, pidNum) {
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
                if isBlockedApp(appName: ownerName, bundleName: bundleName, bundleID: bundleID) {
                    continue
                }
                if isAppPermitted(appName: ownerName, bundleName: bundleName, bundleID: bundleID, allowedApps: allowedApps)
                    || (primaryPID != nil && areProcessesRelated(primaryPID!, pidNum))
                {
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
        let coordWarning: String?

        init(point: CGPoint, targetPID: pid_t?, targetWindowID: Int, targetWindowBounds: CGRect?, occludedBy: TopWindowHit?, refWarning: String?, coordWarning: String? = nil) {
            self.point = point
            self.targetPID = targetPID
            self.targetWindowID = targetWindowID
            self.targetWindowBounds = targetWindowBounds
            self.occludedBy = occludedBy
            self.refWarning = refWarning
            self.coordWarning = coordWarning
        }
    }

    private func checkWindowLocalCoordBounds(x: Double, y: Double, width: Double, height: Double) throws -> String? {
        guard width > 0, height > 0 else { return nil }
        if x < -width * 0.5 || y < -height * 0.5 || x > width * 1.5 || y > height * 1.5 {
            throw HelperError(message: "window coordinate (\(round1(x)), \(round1(y))) is far outside target window bounds (\(round1(width))x\(round1(height))); check coord_space ('window' vs 'screen' or 'image')")
        }
        if x < 0 || y < 0 || x > width || y > height {
            return "window coordinate (\(round1(x)), \(round1(y))) is outside window bounds (\(round1(width))x\(round1(height)))"
        }
        return nil
    }

    private func resolveScreenPoint(params: [String: Any], allowedApps: [String], background: Bool = false, cachedWin: WindowDTO? = nil) throws -> ResolvedPoint {
        let explicitPID: pid_t? = intParam(params["pid"]).flatMap { $0 > 0 ? pid_t($0) : nil }
        if let ref = (params["ref"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !ref.isEmpty {
            let expectedWID = intParam(params["window_id"]) ?? 0
            let (entry, refWarning) = try lookupRef(ref, allowedApps: allowedApps, expectedWindowID: expectedWID)
            if let frame = axFrame(entry.element) {
                let pt = CGPoint(x: frame.midX, y: frame.midY)
                let bounds: CGRect? = entry.windowBounds.width > 0 ? entry.windowBounds : nil
                let occ = try checkOcclusion(
                    at: pt,
                    targetPID: entry.pid,
                    targetWindowID: entry.windowID,
                    targetWindowBounds: bounds,
                    explicitPID: explicitPID,
                    background: background,
                    allowedApps: allowedApps,
                    enforceOccluderAllowlist: false
                )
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
            let winBounds: CGRect? = shot.windowBounds.width > 0 ? shot.windowBounds : nil
            let occ = try checkOcclusion(
                at: pt,
                targetPID: shot.pid > 0 ? shot.pid : nil,
                targetWindowID: shot.windowID,
                targetWindowBounds: winBounds,
                explicitPID: explicitPID,
                background: background && shot.pid > 0,
                allowedApps: allowedApps,
                enforceOccluderAllowlist: shot.pid == 0
            )
            if shot.pid == 0 && !allowedApps.isEmpty {
                guard let top = topWindowAt(pt) else {
                    throw HelperError(message: "image point does not hit any permitted application window")
                }
                try ensureAppPermitted(appName: top.appName, bundleName: top.bundleName, bundleID: top.bundleID, allowedApps: allowedApps)
            }
            return ResolvedPoint(point: pt, targetPID: shot.pid > 0 ? shot.pid : nil, targetWindowID: shot.windowID, targetWindowBounds: winBounds, occludedBy: occ, refWarning: nil)
        }
        if coordSpace == "percent" || coordSpace == "fraction" {
            let eps = 1e-6
            if coordSpace == "fraction" && (x < -eps || x > 1.0 + eps || y < -eps || y > 1.0 + eps) {
                throw HelperError(message: "coord_space='fraction' expects coordinates in 0..1 (got \(round4(x)), \(round4(y))); use coord_space='percent' for 0..100")
            }
            let div: Double
            if coordSpace == "fraction" {
                div = 1.0
            } else if let explicitDiv = doubleParam(params["percent_divisor"]), explicitDiv > 0 {
                div = explicitDiv
            } else {
                div = (abs(x) > 1.0 || abs(y) > 1.0) ? 100.0 : 1.0
            }
            if hasWindowTarget || !allowedApps.isEmpty {
                let win = try cachedWin ?? resolveTargetWindow(params: params, allowedApps: allowedApps)
                let lx = (x / div) * win.bounds.width
                let ly = (y / div) * win.bounds.height
                let warn = try checkWindowLocalCoordBounds(x: lx, y: ly, width: win.bounds.width, height: win.bounds.height)
                let pt = CGPoint(x: win.bounds.x + lx, y: win.bounds.y + ly)
                let winRect = CGRect(x: win.bounds.x, y: win.bounds.y, width: win.bounds.width, height: win.bounds.height)
                let occ = try checkOcclusion(
                    at: pt,
                    targetPID: win.pid,
                    targetWindowID: win.window_id,
                    targetWindowBounds: winRect,
                    explicitPID: explicitPID,
                    background: background,
                    allowedApps: allowedApps,
                    enforceOccluderAllowlist: false
                )
                return ResolvedPoint(point: pt, targetPID: win.pid, targetWindowID: win.window_id, targetWindowBounds: winRect, occludedBy: occ, refWarning: nil, coordWarning: warn)
            }
            guard let disp = allDisplays().first else {
                throw HelperError(message: "no active display found for coord_space='\(coordSpace)'")
            }
            let pt = CGPoint(x: disp.x + (x / div) * disp.width, y: disp.y + (y / div) * disp.height)
            if let top = topWindowAt(pt) {
                try ensureAppPermitted(appName: top.appName, bundleName: top.bundleName, bundleID: top.bundleID, allowedApps: allowedApps)
                return ResolvedPoint(point: pt, targetPID: top.pid, targetWindowID: top.windowID, targetWindowBounds: top.bounds, occludedBy: nil, refWarning: nil)
            }
            return ResolvedPoint(point: pt, targetPID: nil, targetWindowID: 0, targetWindowBounds: nil, occludedBy: nil, refWarning: nil)
        }
        if coordSpace == "window" || (coordSpace.isEmpty && hasWindowTarget) {
            let win = try cachedWin ?? resolveTargetWindow(params: params, allowedApps: allowedApps)
            let warn = try checkWindowLocalCoordBounds(x: x, y: y, width: win.bounds.width, height: win.bounds.height)
            let pt = CGPoint(x: win.bounds.x + x, y: win.bounds.y + y)
            let winRect = CGRect(x: win.bounds.x, y: win.bounds.y, width: win.bounds.width, height: win.bounds.height)
            let occ = try checkOcclusion(
                at: pt,
                targetPID: win.pid,
                targetWindowID: win.window_id,
                targetWindowBounds: winRect,
                explicitPID: explicitPID,
                background: background,
                allowedApps: allowedApps,
                enforceOccluderAllowlist: false
            )
            return ResolvedPoint(point: pt, targetPID: win.pid, targetWindowID: win.window_id, targetWindowBounds: winRect, occludedBy: occ, refWarning: nil, coordWarning: warn)
        }
        let pt = CGPoint(x: x, y: y)
        // Even in coord_space='screen', honor an explicit window_id/pid/app selector so an
        // occluding window on top of pt never hijacks the target or suppresses occlusion detection.
        if hasWindowTarget {
            let win = try cachedWin ?? resolveTargetWindow(params: params, allowedApps: allowedApps)
            let winRect = CGRect(x: win.bounds.x, y: win.bounds.y, width: win.bounds.width, height: win.bounds.height)
            let occ = try checkOcclusion(
                at: pt,
                targetPID: win.pid,
                targetWindowID: win.window_id,
                targetWindowBounds: winRect,
                explicitPID: explicitPID,
                background: background,
                allowedApps: allowedApps,
                enforceOccluderAllowlist: false
            )
            return ResolvedPoint(point: pt, targetPID: win.pid, targetWindowID: win.window_id, targetWindowBounds: winRect, occludedBy: occ, refWarning: nil)
        }
        if let top = topWindowAt(pt) {
            try ensureAppPermitted(appName: top.appName, bundleName: top.bundleName, bundleID: top.bundleID, allowedApps: allowedApps)
            return ResolvedPoint(point: pt, targetPID: top.pid, targetWindowID: top.windowID, targetWindowBounds: top.bounds, occludedBy: nil, refWarning: nil)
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
            || !(((params["title"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
            || !(((params["title_contains"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
    }

    private struct ActContext {
        let params: [String: Any]
        let action: String
        let allowedApps: [String]
        let backgroundOnly: Bool
        let background: Bool
        let shouldActivate: Bool
        let explicitActivate: Bool?
        let onOccluded: OcclusionPolicy
        let restoreCursor: Bool
        let fallbackClick: Bool
        let activateIfNeeded: (pid_t, AXUIElement?, WindowDTO?, CGPoint?, Bool) throws -> ActivationResult?
    }

    private func prepareForegroundHIDDelivery(
        at pt: CGPoint,
        targetPID: pid_t?,
        targetWindowID: Int,
        targetWindowBounds: CGRect?,
        explicitPID: pid_t?,
        forceActivate: Bool,
        ctx: ActContext,
        detail: inout [String: Any]
    ) throws {
        let winDTO: WindowDTO? = targetWindowID > 0 ? queryWindowByID(targetWindowID) : nil
        let effPID: pid_t? = targetPID ?? winDTO?.pid
        let effBounds: CGRect? = targetWindowBounds ?? winDTO.map { CGRect(x: $0.bounds.x, y: $0.bounds.y, width: $0.bounds.width, height: $0.bounds.height) }

        guard targetWindowID > 0 || (effPID ?? 0) > 0 else {
            return
        }

        let targetDesc: String = {
            if let w = winDTO { return "window_id \(w.window_id) (\(w.app))" }
            if targetWindowID > 0 { return "window_id \(targetWindowID)" }
            if let p = effPID { return "pid \(p)" }
            return "target window"
        }()

        let preOcc = try checkOcclusion(
            at: pt,
            targetPID: effPID,
            targetWindowID: targetWindowID,
            targetWindowBounds: effBounds,
            explicitPID: explicitPID,
            background: false,
            allowedApps: ctx.allowedApps,
            enforceOccluderAllowlist: false
        )

        switch ctx.onOccluded {
        case .error:
            if let occ = preOcc {
                throw HelperError(message: "target \(targetDesc) at (\(round1(Double(pt.x))), \(round1(Double(pt.y)))) is occluded by \(occ.appName) (window_id \(occ.windowID), pid \(occ.pid)); aborting foreground \(ctx.action) because on_occluded='error'")
            }
            if let pid = effPID {
                let axWin = winDTO.flatMap { findAXWindow(for: $0) }
                _ = try ctx.activateIfNeeded(pid, axWin, winDTO, pt, forceActivate)
            }
            if let postOcc = try checkOcclusion(
                at: pt,
                targetPID: effPID,
                targetWindowID: targetWindowID,
                targetWindowBounds: effBounds,
                explicitPID: explicitPID,
                background: false,
                allowedApps: ctx.allowedApps,
                enforceOccluderAllowlist: false
            ) {
                throw HelperError(message: "target \(targetDesc) at (\(round1(Double(pt.x))), \(round1(Double(pt.y)))) became occluded by \(postOcc.appName) (window_id \(postOcc.windowID), pid \(postOcc.pid)); aborting foreground \(ctx.action) because on_occluded='error'")
            }

        case .raise:
            let axWin = winDTO.flatMap { findAXWindow(for: $0) }
            var raisedForOcc = false
            if preOcc != nil {
                if let pid = effPID {
                    _ = try ctx.activateIfNeeded(pid, axWin, winDTO, pt, true)
                    raisedForOcc = true
                }
            } else if let pid = effPID {
                _ = try ctx.activateIfNeeded(pid, axWin, winDTO, pt, forceActivate)
            }
            var postOcc = try checkOcclusion(
                at: pt,
                targetPID: effPID,
                targetWindowID: targetWindowID,
                targetWindowBounds: effBounds,
                explicitPID: explicitPID,
                background: false,
                allowedApps: ctx.allowedApps,
                enforceOccluderAllowlist: false
            )
            if postOcc != nil && !raisedForOcc, let pid = effPID {
                _ = try ctx.activateIfNeeded(pid, axWin, winDTO, pt, true)
                raisedForOcc = true
                postOcc = try checkOcclusion(
                    at: pt,
                    targetPID: effPID,
                    targetWindowID: targetWindowID,
                    targetWindowBounds: effBounds,
                    explicitPID: explicitPID,
                    background: false,
                    allowedApps: ctx.allowedApps,
                    enforceOccluderAllowlist: false
                )
            }
            if let occ = postOcc {
                throw HelperError(message: "target \(targetDesc) at (\(round1(Double(pt.x))), \(round1(Double(pt.y)))) is still occluded by \(occ.appName) (window_id \(occ.windowID), pid \(occ.pid)) after raising; aborting foreground \(ctx.action) to avoid misdirected HID input (pass on_occluded='warn' for legacy best-effort delivery)")
            }
            if raisedForOcc {
                detail["raised_for_occlusion"] = true
            }

        case .warn:
            if let pid = effPID {
                let axWin = winDTO.flatMap { findAXWindow(for: $0) }
                _ = try ctx.activateIfNeeded(pid, axWin, winDTO, pt, forceActivate)
            }
            if let postOcc = try checkOcclusion(
                at: pt,
                targetPID: effPID,
                targetWindowID: targetWindowID,
                targetWindowBounds: effBounds,
                explicitPID: explicitPID,
                background: false,
                allowedApps: ctx.allowedApps,
                enforceOccluderAllowlist: true
            ) {
                detail["occluded"] = true
                detail["occluded_by"] = postOcc.toDict()
            }
        }
    }

    private func actWindow(_ ctx: ActContext, detail: inout [String: Any], resolvedWindow: inout WindowDTO?) throws {
        let win = try resolveTargetWindow(params: ctx.params, allowedApps: ctx.allowedApps)
        resolvedWindow = win
        switch ctx.action {
        case "activate", "raise":
            let lookup = findAXWindowWithDiag(for: win)
            let axWin: AXUIElement?
            if let found = lookup.element {
                axWin = found
            } else if ctx.action == "raise" || !lookup.availableWindowIDs.isEmpty {
                // Fail loudly with actionable diagnostics instead of activating/raising the wrong window.
                _ = try requireAXWindow(for: win, action: ctx.action)
                axWin = nil
            } else {
                axWin = nil
            }
            let actRes = try activateApp(
                pid: win.pid,
                axWin: axWin,
                targetWindow: win,
                verifyPoint: nil,
                allowedApps: ctx.allowedApps
            )
            detail["background"] = false
            detail["foreground_required"] = true
            detail["window_id"] = win.window_id
            detail["app"] = win.app
            detail["method"] = "activate"
            detail["ax_frontmost_set"] = actRes.axFrontmostSet
            detail["ax_main_set"] = actRes.axMainSet
            if let raiseStatus = actRes.axRaiseStatus {
                detail["ax_raise_ok"] = actRes.axRaiseSucceeded
                if raiseStatus != .success {
                    detail["ax_raise_error"] = Int(raiseStatus.rawValue)
                }
            }
            if actRes.usedForceActivate {
                detail["force_activated"] = true
            }
            if let occ = actRes.occludedAfter {
                if ctx.onOccluded == .warn {
                    detail["occluded"] = true
                    detail["occluded_by"] = occ.toDict()
                    detail["verified_unoccluded"] = false
                } else {
                    let raiseNote: String
                    if let status = actRes.axRaiseStatus, status != .success {
                        raiseNote = " (AXRaise error code \(status.rawValue))"
                    } else {
                        raiseNote = ""
                    }
                    throw HelperError(message: "failed to bring window_id \(win.window_id) (\(win.app)) to front\(raiseNote): still occluded by \(occ.appName) (window_id \(occ.windowID), pid \(occ.pid))")
                }
            } else {
                detail["occluded"] = false
                detail["verified_unoccluded"] = true
            }

        case "move_window":
            guard let x = doubleParam(ctx.params["x"]), let y = doubleParam(ctx.params["y"]) else {
                throw HelperError(message: "move_window requires numeric 'x' and 'y'")
            }
            let axWin = try requireAXWindow(for: win, action: "move_window")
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
            let axWin = try requireAXWindow(for: win, action: "resize_window")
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
            let axWin = try requireAXWindow(for: win, action: ctx.action)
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
            let axWin = try requireAXWindow(for: win, action: "close_window")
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
            if let coordWarn = res.coordWarning { detail["coord_warning"] = coordWarn }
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
                    bgOcc = try checkOcclusion(
                        at: pt,
                        targetPID: targetPID,
                        targetWindowID: explicitWID,
                        targetWindowBounds: res.targetWindowBounds,
                        explicitPID: explicitPID,
                        background: true,
                        allowedApps: ctx.allowedApps,
                        enforceOccluderAllowlist: false
                    )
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

            try prepareForegroundHIDDelivery(
                at: pt,
                targetPID: targetPID,
                targetWindowID: targetWID,
                targetWindowBounds: res.targetWindowBounds,
                explicitPID: explicitPID,
                forceActivate: false,
                ctx: ctx,
                detail: &detail
            )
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
            try prepareForegroundHIDDelivery(
                at: startPt,
                targetPID: targetPID,
                targetWindowID: targetWID,
                targetWindowBounds: res1.targetWindowBounds,
                explicitPID: explicitPID,
                forceActivate: ctx.explicitActivate ?? true,
                ctx: ctx,
                detail: &detail
            )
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
            let dx = intParam(ctx.params["dx"]) ?? 0
            let dy = intParam(ctx.params["dy"]) ?? -5
            let steps = min(max(intParam(ctx.params["steps"]) ?? 1, 1), 30)
            let unitStr = ((ctx.params["unit"] as? String) ?? "line").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            guard unitStr == "line" || unitStr == "pixel" else {
                throw HelperError(message: "invalid scroll unit '\(unitStr)'; expected 'line' or 'pixel'")
            }
            let cgUnit: CGScrollEventUnit = (unitStr == "pixel") ? .pixel : .line
            let fallbackForeground = (ctx.params["fallback_foreground"] as? Bool) ?? false
            if ctx.backgroundOnly && fallbackForeground {
                throw HelperError(message: "fallback_foreground=true requires foreground input, which is blocked in background_only mode")
            }
            let verifyChange = (ctx.params["verify_change"] as? Bool) ?? fallbackForeground
            let chunks = splitScrollDeltas(dx: dx, dy: dy, steps: steps)

            if let ep = explicitPID, ep > 0 {
                try ensureExplicitPIDPermitted(ep, parentPID: targetPID, allowedApps: ctx.allowedApps)
            }

            let candPIDs = try collectAXCandidatePIDs(
                primaryPID: targetPID,
                explicitPID: explicitPID,
                windowBounds: res.targetWindowBounds,
                at: pt,
                allowedApps: ctx.allowedApps
            )
            // Prefer explicit PID, then discovered child renderer PID (e.g. WeChatAppEx), then parent PID.
            let scrollPID: pid_t? = explicitPID
                ?? candPIDs.first(where: { $0 != targetPID })
                ?? targetPID

            if ctx.backgroundOnly && (scrollPID ?? 0) <= 0 {
                throw HelperError(message: "background_only scroll requires a target window, app, or ref")
            }

            let targetWinDTO: WindowDTO? = (verifyChange && targetWID > 0) ? queryWindowByID(targetWID) : nil
            let beforeFP: [UInt8]? = (verifyChange && targetWID > 0) ? captureWindowLumaFingerprint(windowID: targetWID, winDTO: targetWinDTO) : nil

            func postScrollChunks(pid: pid_t?, background: Bool) {
                for (idx, chunk) in chunks.enumerated() {
                    if let ev = CGEvent(scrollWheelEvent2Source: nil, units: cgUnit, wheelCount: 2, wheel1: chunk.dy, wheel2: chunk.dx, wheel3: 0) {
                        ev.location = pt
                        if background, let pid, pid > 0 {
                            ev.postToPid(pid)
                        } else {
                            ev.post(tap: .cghidEventTap)
                        }
                    }
                    if idx < chunks.count - 1 {
                        usleep(16_000)
                    }
                }
            }

            func performForegroundScroll() throws {
                if isScreenLocked() {
                    throw HelperError(message: "macOS screen is locked (screen_locked=true); foreground scroll cannot deliver HID input while locked")
                }
                let prevLoc = CGEvent(source: nil)?.location
                try prepareForegroundHIDDelivery(
                    at: pt,
                    targetPID: targetPID,
                    targetWindowID: targetWID,
                    targetWindowBounds: res.targetWindowBounds,
                    explicitPID: explicitPID,
                    forceActivate: false,
                    ctx: ctx,
                    detail: &detail
                )
                CGEvent(mouseEventSource: nil, mouseType: .mouseMoved, mouseCursorPosition: pt, mouseButton: .left)?.post(tap: .cghidEventTap)
                usleep(25_000)
                postScrollChunks(pid: nil, background: false)
                restoreCursorIfNeeded(prevLoc, enabled: ctx.restoreCursor)
            }

            let useBG = ctx.background && (scrollPID ?? 0) > 0
            if useBG, let pid = scrollPID {
                let bgOcc: TopWindowHit?
                if explicitWID > 0 && res.targetWindowID != explicitWID {
                    bgOcc = try checkOcclusion(
                        at: pt,
                        targetPID: targetPID,
                        targetWindowID: explicitWID,
                        targetWindowBounds: res.targetWindowBounds,
                        explicitPID: explicitPID,
                        background: true,
                        allowedApps: ctx.allowedApps,
                        enforceOccluderAllowlist: false
                    )
                } else {
                    bgOcc = res.occludedBy
                }
                if let occ = bgOcc {
                    detail["occluded"] = true
                    detail["occluded_by"] = occ.toDict()
                }
                if let axScroll = tryBackgroundAXScrollAcrossPIDs(pids: candPIDs, pt: pt, dx: dx, dy: dy, unit: unitStr) {
                    detail["background"] = true
                    detail["method"] = axScroll.method
                    detail["scroll_pid"] = Int(axScroll.pid)
                } else {
                    postScrollChunks(pid: pid, background: true)
                    detail["background"] = true
                    detail["method"] = "cg_pid_scroll"
                    detail["scroll_pid"] = Int(pid)
                    if !verifyChange {
                        detail["delivery_note"] = "cg_pid_scroll delivery varies by app on macOS; pass verify_change=true, fallback_foreground=true, or background=false to guarantee scrolling"
                    }
                }

                if verifyChange {
                    if let beforeFP {
                        usleep(90_000)
                        if let afterFP = captureWindowLumaFingerprint(windowID: targetWID, winDTO: targetWinDTO) {
                            let diff = compareLumaFingerprints(beforeFP, afterFP)
                            detail["verified_change"] = true
                            detail["scrolled"] = diff.changed
                            detail["change_mad"] = diff.mad
                            detail["change_ratio"] = diff.changedRatio
                            if !diff.changed && fallbackForeground && !ctx.backgroundOnly {
                                try performForegroundScroll()
                                usleep(90_000)
                                detail["fallback_used"] = true
                                detail["background"] = false
                                detail["foreground_required"] = true
                                detail["method"] = "cg_hid_scroll_fallback"
                                if let afterFG = captureWindowLumaFingerprint(windowID: targetWID, winDTO: targetWinDTO) {
                                    let fgDiff = compareLumaFingerprints(beforeFP, afterFG)
                                    detail["scrolled"] = fgDiff.changed
                                    detail["change_mad"] = fgDiff.mad
                                    detail["change_ratio"] = fgDiff.changedRatio
                                }
                            } else if !diff.changed {
                                detail["delivery_note"] = "background scroll produced no visible window change; retry with background=false or fallback_foreground=true"
                            }
                        } else {
                            detail["verify_skipped"] = "post-scroll window capture returned blank or unavailable"
                        }
                    } else {
                        detail["verify_skipped"] = "pre-scroll window capture unavailable (screen recording permission or blank frame)"
                    }
                }
            } else {
                try performForegroundScroll()
                detail["background"] = false
                detail["foreground_required"] = true
                detail["method"] = "cg_hid_scroll"
                if verifyChange {
                    if let beforeFP {
                        usleep(90_000)
                        if let afterFP = captureWindowLumaFingerprint(windowID: targetWID, winDTO: targetWinDTO) {
                            let diff = compareLumaFingerprints(beforeFP, afterFP)
                            detail["verified_change"] = true
                            detail["scrolled"] = diff.changed
                            detail["change_mad"] = diff.mad
                            detail["change_ratio"] = diff.changedRatio
                        } else {
                            detail["verify_skipped"] = "post-scroll window capture returned blank or unavailable"
                        }
                    } else {
                        detail["verify_skipped"] = "pre-scroll window capture unavailable (screen recording permission or blank frame)"
                    }
                }
            }
            detail["dx"] = dx
            detail["dy"] = dy
            detail["steps"] = steps
            detail["unit"] = unitStr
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
                if err == .invalidUIElement || err == .cannotComplete {
                    throw HelperError(message: "stale ui ref '\(ref)': AXSetValue failed because element is no longer valid (code \(err.rawValue), DOM or UI changed); call ui_inspect again")
                }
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
            if !ctx.background, let frame = axFrame(entry.element) {
                let pt = CGPoint(x: frame.midX, y: frame.midY)
                try prepareForegroundHIDDelivery(
                    at: pt,
                    targetPID: entry.pid,
                    targetWindowID: entry.windowID,
                    targetWindowBounds: entry.windowBounds.width > 0 ? entry.windowBounds : nil,
                    explicitPID: nil,
                    forceActivate: false,
                    ctx: ctx,
                    detail: &detail
                )
                _ = AXUIElementSetAttributeValue(entry.element, kAXFocusedAttribute as CFString, kCFBooleanTrue)
                postMouseClick(at: pt, button: .left, clickCount: 1, flags: [], pid: entry.pid, background: false, restoreCursor: ctx.restoreCursor)
            } else {
                let winDTO: WindowDTO? = entry.windowID > 0 ? queryWindowByID(entry.windowID) : nil
                let axWin: AXUIElement? = winDTO.flatMap { findAXWindow(for: $0) }
                _ = try ctx.activateIfNeeded(entry.pid, axWin, winDTO, nil, false)
                let focusErr = AXUIElementSetAttributeValue(entry.element, kAXFocusedAttribute as CFString, kCFBooleanTrue)
                if ctx.background && focusErr != .success {
                    _ = performPrimaryAXAction(entry.element)
                }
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
                try prepareForegroundHIDDelivery(
                    at: pt,
                    targetPID: pid,
                    targetWindowID: targetWID,
                    targetWindowBounds: res.targetWindowBounds,
                    explicitPID: explicitPID,
                    forceActivate: false,
                    ctx: ctx,
                    detail: &detail
                )
                postMouseClick(at: pt, button: .left, clickCount: 1, flags: [], pid: pid, background: false, restoreCursor: ctx.restoreCursor)
            }
        } else if hasExplicitWindowSelector(ctx.params) {
            let win = try resolveTargetWindow(params: ctx.params, allowedApps: ctx.allowedApps)
            targetPID = win.pid
            actedWindowID = win.window_id
            _ = try ctx.activateIfNeeded(win.pid, findAXWindow(for: win), win, nil, false)
        } else if ctx.backgroundOnly {
            throw HelperError(message: "background_only type requires ref, window_id, app, or pid so text is never sent to the user's active window")
        } else if let win = try? resolveTargetWindow(params: ctx.params, allowedApps: ctx.allowedApps) {
            targetPID = win.pid
            actedWindowID = win.window_id
            _ = try ctx.activateIfNeeded(win.pid, findAXWindow(for: win), win, nil, false)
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
            detail["clipboard_used"] = true
        } else {
            postUnicodeText(text, pid: targetPID, background: useBG)
            detail["method"] = "unicode_keystrokes"
            detail["clipboard_used"] = false
        }
        detail["background"] = useBG
        if !useBG { detail["foreground_required"] = true }
        if pressEnter {
            usleep(40_000)
            postKey(code: resolveKeyCode(for: "return") ?? 36, flags: [], pid: targetPID, background: useBG)
        }
    }

    private func actKeyboard(_ ctx: ActContext, detail: inout [String: Any], actedWindowID: inout Int) throws {
        var keys = (ctx.params["keys"] as? [String]) ?? []
        if keys.isEmpty, let singleKey = (ctx.params["key"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines), !singleKey.isEmpty {
            if singleKey.contains("+") && singleKey != "+" {
                keys = singleKey.split(separator: "+").map { String($0).trimmingCharacters(in: .whitespacesAndNewlines) }.filter { !$0.isEmpty }
            } else {
                keys = [singleKey]
            }
        }
        guard !keys.isEmpty else { throw HelperError(message: "\(ctx.action) requires non-empty 'key' or 'keys'") }
        var targetPID: pid_t?
        var targetWinDTO: WindowDTO?
        if hasExplicitWindowSelector(ctx.params) {
            let win = try resolveTargetWindow(params: ctx.params, allowedApps: ctx.allowedApps)
            targetPID = win.pid
            targetWinDTO = win
            actedWindowID = win.window_id
        } else if ctx.backgroundOnly {
            throw HelperError(message: "background_only \(ctx.action) requires window_id, app, title, or pid so keystrokes are never sent to the user's active window")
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
            throw HelperError(message: "\(ctx.action) requires a non-modifier key")
        }
        detail["keys"] = keys
        if ctx.action == "key" {
            detail["key"] = primaryKeyName
        }
        if ctx.background, let pid = targetPID, pid > 0,
           let menuTitle = tryTriggerMenuShortcut(pid: pid, key: primaryKeyName, keyCode: code, flags: flags)
        {
            detail["background"] = true
            detail["method"] = "ax_menu_shortcut"
            detail["menu_item"] = menuTitle
            return
        }
        if let pid = targetPID {
            let axWin = targetWinDTO.flatMap { findAXWindow(for: $0) }
            _ = try ctx.activateIfNeeded(pid, axWin, targetWinDTO, nil, false)
        }
        let useBG = ctx.background && (targetPID ?? 0) > 0
        postKey(code: code, flags: flags, pid: targetPID, background: useBG)
        detail["background"] = useBG
        if !useBG { detail["foreground_required"] = true }
        detail["method"] = useBG ? "cg_pid_key" : "cg_hid_key"
    }

    private func computeLumaFrameDiff(_ a: [UInt8], _ b: [UInt8], threshold: Double) -> (meanDiff: Double, hotRatio: Double, exceeded: Bool) {
        let n = min(a.count, b.count)
        guard n > 0 else { return (1.0, 1.0, true) }
        let cellGate = max(4, Int((threshold * 255.0 * 2.2).rounded()))
        var sum = 0.0
        var hot = 0
        for i in 0..<n {
            let d = abs(Int(a[i]) - Int(b[i]))
            sum += Double(d) / 255.0
            if d >= cellGate {
                hot += 1
            }
        }
        let mean = sum / Double(n)
        let hotRatio = Double(hot) / Double(n)
        let exceeded = mean >= threshold || hotRatio >= max(0.015, threshold * 2.5)
        return (round4(mean), round4(hotRatio), exceeded)
    }

    private func actWait(_ ctx: ActContext, detail: inout [String: Any], resolvedWindow: inout WindowDTO?) throws {
        var pollWin: WindowDTO?
        if hasExplicitWindowSelector(ctx.params) {
            pollWin = try resolveTargetWindow(params: ctx.params, allowedApps: ctx.allowedApps)
            resolvedWindow = pollWin
        }
        let waitFor = ((ctx.params["wait_for"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let query = ((ctx.params["wait_for_query"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if !waitFor.isEmpty && !query.isEmpty {
            throw HelperError(message: "wait_for and wait_for_query are mutually exclusive; pass only one")
        }
        if !waitFor.isEmpty {
            guard waitFor == "stable" || waitFor == "change" || waitFor == "settle" else {
                throw HelperError(message: "invalid wait_for '\(waitFor)'; expected 'stable', 'change', or 'settle'")
            }
            if !CGPreflightScreenCaptureAccess() {
                throw HelperError(message: "macOS Screen Recording permission is required for visual wait_for='\(waitFor)'")
            }
            let win = try pollWin ?? resolveTargetWindow(params: ctx.params, allowedApps: ctx.allowedApps)
            resolvedWindow = win
            let threshold = min(max(doubleParam(ctx.params["threshold"]) ?? 0.012, 0.0005), 0.5)
            let timeoutMs = min(max(intParam(ctx.params["timeout_ms"]) ?? 5000, 200), 15000)
            let pollMs = min(max(intParam(ctx.params["poll_ms"]) ?? 180, 50), 1000)
            let stableMs = min(max(intParam(ctx.params["stable_ms"]) ?? 500, 100), 5000)
            let started = Date()
            let deadline = started.addingTimeInterval(Double(timeoutMs) / 1000.0)
            guard let baseFP = captureWindowLumaFingerprint(windowID: win.window_id, winDTO: win) else {
                throw HelperError(message: "visual wait initial window capture failed for window_id \(win.window_id)")
            }
            var prevFP = baseFP
            var prevAt = Date()
            var stableSince: Date?
            var sawChange = (waitFor != "settle")
            var frames = 1
            var consecutiveErrors = 0
            var lastDiff = 0.0
            var lastHot = 0.0
            while Date() < deadline {
                let elapsedSincePrevMs = Int(Date().timeIntervalSince(prevAt) * 1000.0)
                let sleepMs = max(0, pollMs - elapsedSincePrevMs)
                if sleepMs > 0 {
                    usleep(UInt32(sleepMs * 1000))
                }
                if Date() >= deadline { break }
                let cycleStart = Date()
                let freshWin = queryWindowByID(win.window_id) ?? win
                guard let curFP = captureWindowLumaFingerprint(windowID: win.window_id, winDTO: freshWin) else {
                    consecutiveErrors += 1
                    if consecutiveErrors >= 3 {
                        throw HelperError(message: "visual wait_for='\(waitFor)' aborted after 3 consecutive window capture failures")
                    }
                    prevAt = cycleStart
                    continue
                }
                consecutiveErrors = 0
                let capturedAt = Date()
                frames += 1
                if waitFor == "change" {
                    let m = computeLumaFrameDiff(baseFP, curFP, threshold: threshold)
                    lastDiff = m.meanDiff
                    lastHot = m.hotRatio
                    if m.exceeded {
                        detail["method"] = "wait_visual_change"
                        detail["matched"] = true
                        detail["changed"] = true
                        detail["frames"] = frames
                        detail["diff"] = lastDiff
                        detail["hot_ratio"] = lastHot
                        detail["waited_ms"] = Int(capturedAt.timeIntervalSince(started) * 1000.0)
                        return
                    }
                } else {
                    if !sawChange {
                        let baseM = computeLumaFrameDiff(baseFP, curFP, threshold: threshold)
                        if baseM.exceeded {
                            sawChange = true
                            stableSince = nil
                        }
                    }
                    let stepM = computeLumaFrameDiff(prevFP, curFP, threshold: threshold)
                    lastDiff = stepM.meanDiff
                    lastHot = stepM.hotRatio
                    if sawChange && !stepM.exceeded {
                        if stableSince == nil {
                            stableSince = prevAt
                        }
                        if let s = stableSince, Int(capturedAt.timeIntervalSince(s) * 1000.0) >= stableMs {
                            detail["method"] = waitFor == "settle" ? "wait_visual_settle" : "wait_visual_stable"
                            detail["matched"] = true
                            detail["changed"] = (waitFor == "settle") ? true : computeLumaFrameDiff(baseFP, curFP, threshold: threshold).exceeded
                            detail["settled"] = true
                            detail["frames"] = frames
                            detail["diff"] = lastDiff
                            detail["hot_ratio"] = lastHot
                            detail["stable_ms"] = Int(capturedAt.timeIntervalSince(s) * 1000.0)
                            detail["waited_ms"] = Int(capturedAt.timeIntervalSince(started) * 1000.0)
                            return
                        }
                    } else {
                        stableSince = nil
                    }
                }
                prevFP = curFP
                prevAt = cycleStart
            }
            throw HelperError(message: "timed out waiting for window \(win.window_id) visual '\(waitFor)' after \(timeoutMs)ms (frames=\(frames), changed=\(sawChange), last_diff=\(lastDiff))")
        } else if !query.isEmpty {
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
        let onOccluded = try parseOcclusionPolicy(params)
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

        // Fast-fail foreground ui_act when the macOS session screen is locked (D-P1-3).
        let requiresForeground = !background || action == "activate" || action == "raise" || action == "drag" || action == "move"
        if requiresForeground && action != "wait" && isScreenLocked() {
            throw HelperError(message: "macOS screen is locked (screen_locked=true); foreground ui_act '\(action)' cannot deliver HID input while locked")
        }

        let restoreFocusDefault = (action != "activate" && action != "raise" && action != "open_app")
        let restoreFocus = (params["restore_focus"] as? Bool) ?? restoreFocusDefault
        let previousFrontPID = currentFrontmostPID()
        var activatedTargetPID: pid_t?
        var didRestoreFocus = false

        func activateIfNeeded(
            pid: pid_t,
            axWin: AXUIElement? = nil,
            targetWindow: WindowDTO? = nil,
            verifyPoint: CGPoint? = nil,
            force: Bool = false
        ) throws -> ActivationResult? {
            guard !backgroundOnly, (force || shouldActivate) else { return nil }
            let actRes = try activateApp(
                pid: pid,
                axWin: axWin,
                targetWindow: targetWindow,
                verifyPoint: verifyPoint,
                allowedApps: allowedApps,
                skipIfAlreadyFrontAndUnoccluded: (verifyPoint != nil && !force)
            )
            if previousFrontPID != pid {
                activatedTargetPID = pid
            }
            return actRes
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
            onOccluded: onOccluded,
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
            } else if err == .invalidUIElement || err == .cannotComplete {
                throw HelperError(message: "stale ui ref '\(ref)': AXPress failed because element is no longer valid (code \(err.rawValue), DOM or UI changed); call ui_inspect again")
            } else if fallbackClick, let frame = axFrame(entry.element), frame.width >= 1, frame.height >= 1 {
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
                    try prepareForegroundHIDDelivery(
                        at: pt,
                        targetPID: entry.pid,
                        targetWindowID: entry.windowID,
                        targetWindowBounds: entry.windowBounds.width > 0 ? entry.windowBounds : nil,
                        explicitPID: nil,
                        forceActivate: false,
                        ctx: actCtx,
                        detail: &detail
                    )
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
            let focusWin: WindowDTO? = entry.windowID > 0 ? queryWindowByID(entry.windowID) : nil
            let focusAXWin: AXUIElement? = focusWin.flatMap { findAXWindow(for: $0) }
            _ = try activateIfNeeded(pid: entry.pid, axWin: focusAXWin, targetWindow: focusWin, verifyPoint: nil, force: false)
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

        case "hotkey", "key":
            try actKeyboard(actCtx, detail: &detail, actedWindowID: &actedWindowID)

        case "wait":
            try actWait(actCtx, detail: &detail, resolvedWindow: &resolvedWindow)
            if let w = resolvedWindow { actedWindowID = w.window_id }

        default:
            let hint = (action == "press_key" || action == "shortcut" || action == "keyevent") ? " (did you mean 'key' or 'hotkey'?)" : ""
            throw HelperError(message: "unsupported action '\(action)'\(hint); valid actions: \(CUAHelper.validActions.joined(separator: ", "))")
        }

        if action != "wait" {
            let explicitWait = intParam(params["wait_ms"])
            let settleMs = min(max(explicitWait ?? 120, 0), 10000)
            if settleMs > 0 {
                usleep(UInt32(settleMs * 1000))
            }
            if explicitWait != nil && settleMs > 0 {
                detail["settled_ms"] = settleMs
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

        // 7. Batch 1 [D-P0-2]: _AXUIElementGetWindow symbol, exact findAXWindow matching,
        //    on_occluded policy parsing, co-located child renderer detection, and z-order occlusion.
        try assertCheck(axUIElementGetWindowSym != nil, "ax_get_window_symbol_loaded")
        try assertCheck(try parseOcclusionPolicy([:]) == .raise, "on_occluded_default_raise")
        try assertCheck(try parseOcclusionPolicy(["on_occluded": "error"]) == .error, "on_occluded_error")
        try assertCheck(try parseOcclusionPolicy(["on_occluded": "WARN"]) == .warn, "on_occluded_warn")
        var invalidOccThrew = false
        do { _ = try parseOcclusionPolicy(["on_occluded": "ignore"]) } catch { invalidOccThrew = true }
        try assertCheck(invalidOccThrew, "on_occluded_invalid_throws")

        let axCandidates = [
            AXWindowCandidateInfo(index: 0, windowID: 100, frame: CGRect(x: 100, y: 100, width: 414, height: 736), title: "WeChat"),
            AXWindowCandidateInfo(index: 1, windowID: 200, frame: CGRect(x: 100, y: 100, width: 414, height: 736), title: "WeChat")
        ]
        try assertCheck(
            selectMatchingAXWindowIndex(targetWindowID: 200, targetRect: CGRect(x: 100, y: 100, width: 414, height: 736), targetTitle: "WeChat", candidates: axCandidates) == 1,
            "ax_window_exact_cgwindowid_match"
        )
        try assertCheck(
            selectMatchingAXWindowIndex(targetWindowID: 999, targetRect: CGRect(x: 100, y: 100, width: 414, height: 736), targetTitle: "WeChat", candidates: axCandidates) == nil,
            "ax_window_mismatch_no_first_fallback"
        )
        let unknownCandidates = [
            AXWindowCandidateInfo(index: 0, windowID: nil, frame: CGRect(x: 0, y: 0, width: 800, height: 600), title: "Main"),
            AXWindowCandidateInfo(index: 1, windowID: nil, frame: CGRect(x: 100, y: 100, width: 414, height: 736), title: "Mini")
        ]
        try assertCheck(
            selectMatchingAXWindowIndex(targetWindowID: 555, targetRect: CGRect(x: 102, y: 101, width: 414, height: 736), targetTitle: "Mini", candidates: unknownCandidates) == 1,
            "ax_window_unknown_id_tight_bounds_match"
        )
        try assertCheck(
            selectMatchingAXWindowIndex(targetWindowID: 555, targetRect: CGRect(x: 900, y: 900, width: 300, height: 300), targetTitle: "Other", candidates: unknownCandidates) == nil,
            "ax_window_unknown_id_unmatched_nil"
        )

        try assertCheck(
            enclosingAppBundlePath("/Applications/WeChat.app/Contents/MacOS/WeChatAppEx.app/Contents/MacOS/WeChatAppEx") == "/applications/wechat.app",
            "enclosing_app_nested_helper"
        )
        try assertCheck(
            enclosingAppBundlePath("/Applications/WeChat.app/Contents/MacOS/WeChat") == "/applications/wechat.app",
            "enclosing_app_host"
        )
        try assertCheck(
            enclosingAppBundlePath("/Users/dev/my.app.dir/Other.app/Contents/MacOS/Other") == "/users/dev/my.app.dir/other.app",
            "enclosing_app_ignores_dot_app_dir"
        )

        let wechatShell = CGRect(x: 100, y: 100, width: 414, height: 736)
        let wechatChild = CGRect(x: 100, y: 144, width: 414, height: 692)
        let maxChrome = CGRect(x: 0, y: 25, width: 1440, height: 875)
        let wechatMain = CGRect(x: 50, y: 50, width: 1000, height: 700)
        try assertCheck(isCoLocatedAttachedBounds(target: wechatShell, candidate: wechatChild), "colocated_inset_child")
        try assertCheck(isCoLocatedAttachedBounds(target: wechatChild, candidate: wechatShell), "colocated_parent_shell")
        try assertCheck(!isCoLocatedAttachedBounds(target: wechatShell, candidate: maxChrome), "not_colocated_maximized_chrome")
        try assertCheck(!isCoLocatedAttachedBounds(target: wechatMain, candidate: wechatChild), "not_colocated_mini_over_main")

        let mockRelated: (pid_t, pid_t) -> Bool = { a, b in
            (a == 100 && b == 101) || (a == 101 && b == 100) || a == b
        }
        // WeChatAppEx (pid 101, wid 501) inside WeChat shell (pid 100, wid 500) is same logical target.
        try assertCheck(
            isSameLogicalWindowTarget(targetPID: 100, targetWindowID: 500, targetBounds: wechatShell, topWindowID: 501, topPID: 101, topBounds: wechatChild, isRelatedProcess: mockRelated),
            "logical_target_wechat_child_renderer"
        )
        // Unrelated Chrome (pid 200, wid 600) even with identical bounds is NOT same target.
        try assertCheck(
            !isSameLogicalWindowTarget(targetPID: 100, targetWindowID: 500, targetBounds: wechatShell, topWindowID: 600, topPID: 200, topBounds: wechatShell, isRelatedProcess: mockRelated),
            "logical_target_chrome_occludes"
        )
        // Sibling window of same PID (wid 499 vs wid 500) IS occlusion, not same target.
        try assertCheck(
            !isSameLogicalWindowTarget(targetPID: 100, targetWindowID: 500, targetBounds: wechatShell, topWindowID: 499, topPID: 100, topBounds: wechatShell, isRelatedProcess: mockRelated),
            "logical_target_same_pid_sibling_occludes"
        )

        // Stack occlusion check: floating panel > WeChatAppEx > WeChat shell.
        let stack = [
            TopWindowHit(windowID: 700, pid: 300, appName: "FloatingPanel", bundleName: "FloatingPanel", bundleID: "com.example.float", bounds: CGRect(x: 150, y: 200, width: 300, height: 300), layer: 3),
            TopWindowHit(windowID: 501, pid: 101, appName: "WeChatAppEx", bundleName: "WeChatAppEx", bundleID: "com.tencent.xinWeChat.WeChatAppEx", bounds: wechatChild, layer: 0),
            TopWindowHit(windowID: 500, pid: 100, appName: "WeChat", bundleName: "WeChat", bundleID: "com.tencent.xinWeChat", bounds: wechatShell, layer: 0)
        ]
        // Center of WeChat shell is (307, 468), covered by FloatingPanel (wid 700).
        let occByFloat = findOccludingWindowInStack(targetWindowID: 500, targetPID: 100, targetBounds: wechatShell, targetStackIndex: 2, at: CGPoint(x: 307, y: 468), visibleStack: stack, isRelatedProcess: mockRelated)
        try assertCheck(occByFloat?.windowID == 700, "stack_occlusion_detects_floating")
        // Lower point (307, 700) is below FloatingPanel; only WeChatAppEx is above WeChat shell -> NOT occluded!
        let occOnlyChild = findOccludingWindowInStack(targetWindowID: 500, targetPID: 100, targetBounds: wechatShell, targetStackIndex: 2, at: CGPoint(x: 307, y: 700), visibleStack: stack, isRelatedProcess: mockRelated)
        try assertCheck(occOnlyChild == nil, "stack_occlusion_ignores_child_renderer")

        // 8. Batch 2 [D-P0-3 / D-P0-4 / M-P0-1]: blank-frame detection, scroll splitting,
        //    luma fingerprint diff, Vision box mapping, and end-to-end ocr_image on synthetic text.
        func makeSyntheticCGImage(width: Int, height: Int, draw: (CGContext) -> Void) -> CGImage? {
            let cs = CGColorSpaceCreateDeviceRGB()
            guard let ctx = CGContext(
                data: nil,
                width: width,
                height: height,
                bitsPerComponent: 8,
                bytesPerRow: 0,
                space: cs,
                bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
            ) else { return nil }
            draw(ctx)
            return ctx.makeImage()
        }

        guard let blankWhiteImg = makeSyntheticCGImage(width: 200, height: 120, draw: { ctx in
            ctx.setFillColor(CGColor(red: 1, green: 1, blue: 1, alpha: 1))
            ctx.fill(CGRect(x: 0, y: 0, width: 200, height: 120))
        }),
        let blankClearImg = makeSyntheticCGImage(width: 200, height: 120, draw: { ctx in
            ctx.clear(CGRect(x: 0, y: 0, width: 200, height: 120))
        }),
        let textImg = makeSyntheticCGImage(width: 400, height: 120, draw: { ctx in
            ctx.setFillColor(CGColor(red: 1, green: 1, blue: 1, alpha: 1))
            ctx.fill(CGRect(x: 0, y: 0, width: 400, height: 120))
            let font = CTFontCreateWithName("Helvetica-Bold" as CFString, 44, nil)
            let attr = NSAttributedString(string: "GBX 2026", attributes: [
                NSAttributedString.Key(kCTFontAttributeName as String): font,
                NSAttributedString.Key(kCTForegroundColorAttributeName as String): CGColor(red: 0, green: 0, blue: 0, alpha: 1)
            ])
            let ctLine = CTLineCreateWithAttributedString(attr)
            ctx.textMatrix = .identity
            ctx.textPosition = CGPoint(x: 36, y: 40)
            CTLineDraw(ctLine, ctx)
        }) else {
            throw HelperError(message: "selftest failed: could not synthesize CGImage fixtures")
        }

        let whiteAnalysis = analyzeImageBlankness(blankWhiteImg)
        let clearAnalysis = analyzeImageBlankness(blankClearImg)
        let textAnalysis = analyzeImageBlankness(textImg)
        try assertCheck(whiteAnalysis.isBlank && !whiteAnalysis.allTransparent, "blank_detector_solid_white")
        try assertCheck(clearAnalysis.isBlank && clearAnalysis.allTransparent, "blank_detector_transparent")
        try assertCheck(!textAnalysis.isBlank && textAnalysis.rgbVariance > 10.0, "blank_detector_text_nonblank")

        let chunks4 = splitScrollDeltas(dx: 0, dy: -10, steps: 4)
        try assertCheck(chunks4.count == 4 && chunks4.reduce(0) { $0 + Int($1.dy) } == -10, "scroll_split_4_exact_sum")
        let chunks10 = splitScrollDeltas(dx: 7, dy: -400, steps: 10)
        try assertCheck(
            chunks10.count == 10
                && chunks10.reduce(0) { $0 + Int($1.dx) } == 7
                && chunks10.reduce(0) { $0 + Int($1.dy) } == -400,
            "scroll_split_10_xy_exact_sum"
        )

        if let fpWhite = computeLumaFingerprint(blankWhiteImg), let fpText = computeLumaFingerprint(textImg) {
            try assertCheck(!compareLumaFingerprints(fpWhite, fpWhite).changed, "fingerprint_identical_unchanged")
            try assertCheck(compareLumaFingerprints(fpWhite, fpText).changed, "fingerprint_different_changed")
        } else {
            throw HelperError(message: "selftest failed: computeLumaFingerprint returned nil")
        }

        let mappedBox = visionBoxToTopLeftPixels(normBox: CGRect(x: 0.1, y: 0.2, width: 0.5, height: 0.3), imageWidth: 1000, imageHeight: 800)
        try assertCheck(mappedBox == [100.0, 400.0, 500.0, 240.0], "vision_box_bottom_left_to_top_left")

        let (pngData, _) = try encodeImage(textImg, format: "png", quality: 1.0)
        let ocrRes = try opOCRImage(params: [
            "image_base64": pngData.base64EncodedString(),
            "languages": ["en-US"],
            "fast": true
        ])
        let ocrItems = (ocrRes["items"] as? [[String: Any]]) ?? []
        let joinedOCR = ocrItems.compactMap { $0["text"] as? String }.joined(separator: " ").uppercased()
        try assertCheck((ocrRes["engine"] as? String) == "apple_vision", "ocr_image_engine")
        try assertCheck((ocrRes["width"] as? Int) == 400 && (ocrRes["height"] as? Int) == 120, "ocr_image_dimensions")
        try assertCheck(!ocrItems.isEmpty && (joinedOCR.contains("GBX") || joinedOCR.contains("2026")), "ocr_image_recognizes_synthetic_text")
        if let firstBox = ocrItems.first?["box"] as? [Double] {
            try assertCheck(firstBox.count == 4 && firstBox[2] > 5 && firstBox[3] > 5 && firstBox[0] >= 0 && firstBox[1] >= 0, "ocr_image_valid_pixel_box")
        } else {
            throw HelperError(message: "selftest failed: ocr_image_missing_box")
        }

        // 9. Batch 3 [D-P1-5 / D-P2-1 / D-P2-2 / D-P2-4]: action='key', title selectors,
        //    helper_pid status, window coordinate bounds guard, and localized luma diff.
        try assertCheck(CUAHelper.validActions.contains("key"), "valid_actions_contains_key")
        try assertCheck(hasExplicitWindowSelector(["title_contains": "House"]), "selector_recognizes_title_contains")
        try assertCheck((opStatus()["helper_pid"] as? Int ?? 0) > 0, "status_exposes_helper_pid")
        try assertCheck((try checkWindowLocalCoordBounds(x: 100, y: 100, width: 400, height: 300)) == nil, "window_coord_inside_bounds")
        try assertCheck((try checkWindowLocalCoordBounds(x: 420, y: 100, width: 400, height: 300)) != nil, "window_coord_mild_outside_warns")
        var farOutsideThrew = false
        do { _ = try checkWindowLocalCoordBounds(x: 1200, y: 900, width: 400, height: 300) } catch { farOutsideThrew = true }
        try assertCheck(farOutsideThrew, "window_coord_far_outside_throws")
        let fpA = [UInt8](repeating: 40, count: 1024)
        var fpB = fpA
        for idx in 0..<24 { fpB[idx] = 220 }
        let localDiff = computeLumaFrameDiff(fpA, fpB, threshold: 0.012)
        try assertCheck(localDiff.exceeded && localDiff.hotRatio >= 0.02, "luma_diff_detects_localized_change")

        // 10. Main RunLoop dispatch thread invariant + one-shot SCK raw RGBA wire round-trip.
        try assertCheck(Thread.isMainThread, "request_runs_on_main_thread")
        let rawTmpURL = FileManager.default.temporaryDirectory
            .appendingPathComponent("gbx-selftest-\(UUID().uuidString).rgba")
        defer { try? FileManager.default.removeItem(at: rawTmpURL) }
        try assertCheck(writeRawRGBAImage(textImg, toPath: rawTmpURL.path), "raw_rgba_write_succeeds")
        if let decodedText = readRawRGBAImage(fromPath: rawTmpURL.path) {
            let decodedTextBlank = analyzeImageBlankness(decodedText)
            try assertCheck(
                decodedText.width == textImg.width
                    && decodedText.height == textImg.height
                    && !decodedTextBlank.isBlank
                    && decodedTextBlank.rgbVariance > 10.0,
                "raw_rgba_roundtrip_preserves_image"
            )
        } else {
            throw HelperError(message: "selftest failed: readRawRGBAImage returned nil for textImg")
        }
        if let clearData = encodeRawRGBAImage(blankClearImg),
           let decodedClear = decodeRawRGBAImage(clearData)
        {
            let clearRoundTrip = analyzeImageBlankness(decodedClear)
            try assertCheck(clearRoundTrip.isBlank && clearRoundTrip.allTransparent, "raw_rgba_preserves_alpha")
        } else {
            throw HelperError(message: "selftest failed: raw RGBA roundtrip failed for blankClearImg")
        }
        try assertCheck(decodeRawRGBAImage(Data([0x00, 0x01, 0x02])) == nil, "raw_rgba_rejects_truncated_data")
        let parsedSCK = parseSCKCaptureRequest("{\"window_id\":42,\"child_window_ids\":[43],\"full_screen\":false,\"display_scale\":2,\"max_dim\":1280,\"has_region\":true}")
        try assertCheck(
            parsedSCK?.windowID == 42
                && parsedSCK?.childWindowIDs == [43]
                && parsedSCK?.fullScreen == false
                && parsedSCK?.displayScale == 2.0
                && parsedSCK?.maxDim == 1280
                && parsedSCK?.hasRegion == true,
            "sck_capture_request_parse"
        )
        try assertCheck(parseSCKCaptureRequest("not-json") == nil, "sck_capture_request_rejects_invalid_json")

        // 11. Feedback 2026-12-30: stale ref / generation freshness checks, dialog/portal role_root,
        //     portable role filters & query aliases for unlabeled textareas, and web_only viewport crop.
        let parsedQ = parseQualifiedRefKey("s12:e4")
        try assertCheck(parsedQ?.snapID == 12 && parsedQ?.bare == "e4", "parse_qualified_ref_valid")
        try assertCheck(parseQualifiedRefKey("e4") == nil && parseQualifiedRefKey("s0:e4") == nil, "parse_qualified_ref_rejects_bare_and_zero")

        let validRect = CGRect(x: 10, y: 20, width: 100, height: 32)
        try assertCheck(
            evaluateRefFreshness(
                ref: "s2:e1", entrySnapshotID: 2, latestTargetSnapshotID: 2,
                expectedWindowID: 100, entryWindowID: 100, windowStillExists: true,
                entryRole: "AXButton", entryLabel: "Confirm", entryHadFrame: true,
                liveRole: "AXButton", liveLabel: "Confirm", liveWindowID: 100,
                liveFrame: validRect, liveAXStatus: .success
            ) == nil,
            "ref_freshness_valid"
        )
        try assertCheck(
            evaluateRefFreshness(
                ref: "s1:e1", entrySnapshotID: 1, latestTargetSnapshotID: 2,
                expectedWindowID: 100, entryWindowID: 100, windowStillExists: true,
                entryRole: "AXButton", entryLabel: "Confirm", entryHadFrame: true,
                liveRole: "AXButton", liveLabel: "Confirm", liveWindowID: 100,
                liveFrame: validRect, liveAXStatus: .success
            )?.contains("superseded") == true,
            "ref_freshness_rejects_superseded_snapshot"
        )
        try assertCheck(
            evaluateRefFreshness(
                ref: "s2:e1", entrySnapshotID: 2, latestTargetSnapshotID: 2,
                expectedWindowID: 200, entryWindowID: 100, windowStillExists: true,
                entryRole: "AXButton", entryLabel: "Confirm", entryHadFrame: true,
                liveRole: "AXButton", liveLabel: "Confirm", liveWindowID: 100,
                liveFrame: validRect, liveAXStatus: .success
            )?.contains("window_id") == true,
            "ref_freshness_rejects_window_mismatch"
        )
        try assertCheck(
            evaluateRefFreshness(
                ref: "s2:e1", entrySnapshotID: 2, latestTargetSnapshotID: 2,
                expectedWindowID: 100, entryWindowID: 100, windowStillExists: false,
                entryRole: "AXButton", entryLabel: "Confirm", entryHadFrame: true,
                liveRole: "AXButton", liveLabel: "Confirm", liveWindowID: 100,
                liveFrame: validRect, liveAXStatus: .success
            )?.contains("no longer exists") == true,
            "ref_freshness_rejects_closed_window"
        )
        try assertCheck(
            evaluateRefFreshness(
                ref: "s2:e1", entrySnapshotID: 2, latestTargetSnapshotID: 2,
                expectedWindowID: 100, entryWindowID: 100, windowStillExists: true,
                entryRole: "AXButton", entryLabel: "Confirm", entryHadFrame: true,
                liveRole: nil, liveLabel: nil, liveWindowID: nil,
                liveFrame: nil, liveAXStatus: .invalidUIElement
            )?.contains("no longer valid") == true,
            "ref_freshness_rejects_invalid_ax_element"
        )
        try assertCheck(
            evaluateRefFreshness(
                ref: "s2:e1", entrySnapshotID: 2, latestTargetSnapshotID: 2,
                expectedWindowID: 100, entryWindowID: 100, windowStillExists: true,
                entryRole: "AXButton", entryLabel: "Confirm", entryHadFrame: true,
                liveRole: "AXStaticText", liveLabel: "Confirm", liveWindowID: 100,
                liveFrame: validRect, liveAXStatus: .success
            )?.contains("role changed") == true,
            "ref_freshness_rejects_role_drift"
        )
        try assertCheck(
            evaluateRefFreshness(
                ref: "s2:e1", entrySnapshotID: 2, latestTargetSnapshotID: 2,
                expectedWindowID: 100, entryWindowID: 100, windowStillExists: true,
                entryRole: "AXButton", entryLabel: "Cancel", entryHadFrame: true,
                liveRole: "AXButton", liveLabel: "Delete", liveWindowID: 100,
                liveFrame: validRect, liveAXStatus: .success
            )?.contains("label changed") == true,
            "ref_freshness_rejects_button_label_drift"
        )
        try assertCheck(
            evaluateRefFreshness(
                ref: "s2:e1", entrySnapshotID: 2, latestTargetSnapshotID: 2,
                expectedWindowID: 100, entryWindowID: 100, windowStillExists: true,
                entryRole: "AXButton", entryLabel: "Confirm", entryHadFrame: true,
                liveRole: "AXButton", liveLabel: "Confirm", liveWindowID: 100,
                liveFrame: CGRect(x: 10, y: 20, width: 0, height: 0), liveAXStatus: .success
            )?.contains("no longer visible") == true,
            "ref_freshness_rejects_collapsed_frame"
        )
        try assertCheck(
            evaluateRefFreshness(
                ref: "s2:e2", entrySnapshotID: 2, latestTargetSnapshotID: 2,
                expectedWindowID: 100, entryWindowID: 100, windowStillExists: true,
                entryRole: "AXTextArea", entryLabel: "Old", entryHadFrame: true,
                liveRole: "AXTextArea", liveLabel: "New", liveWindowID: 100,
                liveFrame: validRect, liveAXStatus: .success
            ) == nil,
            "ref_freshness_allows_editable_label_change"
        )

        try assertCheck(normalizeRoleRoot(roleRoot: "dialog", webOnly: false) == "dialog", "role_root_dialog")
        try assertCheck(normalizeRoleRoot(roleRoot: "modal", webOnly: true) == "dialog", "role_root_modal_alias")
        try assertCheck(normalizeRoleRoot(roleRoot: "portal", webOnly: false) == "dialog", "role_root_portal_alias")
        try assertCheck(
            shouldKeepNode(
                role: "AXTextArea", subrole: nil, title: nil, desc: nil, val: nil, placeholder: nil,
                editable: true, actions: [], interactiveOnly: false, parentLabel: nil,
                query: "textarea", roles: []
            ),
            "keep_unlabeled_textarea_by_query"
        )
        try assertCheck(
            shouldKeepNode(
                role: "AXTextArea", subrole: nil, title: nil, desc: nil, val: nil, placeholder: nil,
                editable: true, actions: [], interactiveOnly: false, parentLabel: nil,
                query: "", roles: ["textarea"]
            ),
            "keep_unlabeled_textarea_by_role_filter"
        )
        try assertCheck(
            !shouldKeepNode(
                role: "AXButton", subrole: nil, title: "OK", desc: nil, val: nil, placeholder: nil,
                editable: false, actions: ["AXPress"], interactiveOnly: false, parentLabel: nil,
                query: "", roles: ["textarea"]
            ),
            "role_filter_excludes_non_matching_button"
        )
        let vpCrop = composeViewportRegion(
            windowBounds: CGRect(x: 100, y: 50, width: 1200, height: 800),
            viewportFrame: CGRect(x: 100, y: 138, width: 1200, height: 712),
            subRegion: nil
        )
        try assertCheck(
            vpCrop == CGRect(x: 0, y: 88, width: 1200, height: 712),
            "web_only_viewport_crop_excludes_chrome"
        )
        let vpSub = composeViewportRegion(
            windowBounds: CGRect(x: 100, y: 50, width: 1200, height: 800),
            viewportFrame: CGRect(x: 100, y: 138, width: 1200, height: 712),
            subRegion: CGRect(x: 20, y: 30, width: 400, height: 300)
        )
        try assertCheck(
            vpSub == CGRect(x: 20, y: 118, width: 400, height: 300),
            "web_only_viewport_subregion_composes"
        )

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

// MARK: - One-Shot ScreenCaptureKit Subprocess & Raw RGBA Transfer

private struct SCKCaptureRequest {
    let windowID: Int?
    let childWindowIDs: [Int]
    let fullScreen: Bool
    let displayScale: Double
    let maxDim: Int
    let hasRegion: Bool
}

private func parseSCKCaptureRequest(_ jsonString: String) -> SCKCaptureRequest? {
    guard let data = jsonString.data(using: .utf8),
          let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any]
    else {
        return nil
    }
    let windowID: Int? = {
        if let i = obj["window_id"] as? Int { return i }
        if let n = obj["window_id"] as? NSNumber { return n.intValue }
        return nil
    }()
    let childWindowIDs: [Int] = ((obj["child_window_ids"] as? [Any]) ?? []).compactMap { v in
        if let i = v as? Int { return i }
        if let n = v as? NSNumber { return n.intValue }
        return nil
    }
    let fullScreen = (obj["full_screen"] as? Bool) ?? false
    let displayScale: Double = {
        if let d = obj["display_scale"] as? Double, d > 0 { return d }
        if let n = obj["display_scale"] as? NSNumber, n.doubleValue > 0 { return n.doubleValue }
        return 2.0
    }()
    let maxDim: Int = {
        if let i = obj["max_dim"] as? Int, i > 0 { return i }
        if let n = obj["max_dim"] as? NSNumber, n.intValue > 0 { return n.intValue }
        return 1280
    }()
    let hasRegion = (obj["has_region"] as? Bool) ?? false
    return SCKCaptureRequest(
        windowID: windowID,
        childWindowIDs: childWindowIDs,
        fullScreen: fullScreen,
        displayScale: displayScale,
        maxDim: maxDim,
        hasRegion: hasRegion
    )
}

private let rawRGBAMagic: [UInt8] = [0x47, 0x42, 0x58, 0x52] // "GBXR"
private let rawRGBAHeaderSize = 16
private let rawRGBAMaxDim = 16384
private let rawRGBAMaxPixels = 67_108_864 // 256 MiB RGBA ceiling

private func writeLE32(_ value: UInt32, into buf: UnsafeMutableRawPointer, offset: Int) {
    buf.storeBytes(of: UInt8(value & 0xff), toByteOffset: offset, as: UInt8.self)
    buf.storeBytes(of: UInt8((value >> 8) & 0xff), toByteOffset: offset + 1, as: UInt8.self)
    buf.storeBytes(of: UInt8((value >> 16) & 0xff), toByteOffset: offset + 2, as: UInt8.self)
    buf.storeBytes(of: UInt8((value >> 24) & 0xff), toByteOffset: offset + 3, as: UInt8.self)
}

private func readLE32(from data: Data, offset: Int) -> UInt32 {
    let b0 = UInt32(data[offset])
    let b1 = UInt32(data[offset + 1]) << 8
    let b2 = UInt32(data[offset + 2]) << 16
    let b3 = UInt32(data[offset + 3]) << 24
    return b0 | b1 | b2 | b3
}

private func encodeRawRGBAImage(_ img: CGImage) -> Data? {
    let w = img.width
    let h = img.height
    guard w > 0, h > 0, w <= rawRGBAMaxDim, h <= rawRGBAMaxDim, w * h <= rawRGBAMaxPixels else {
        return nil
    }
    let bytesPerRow = w * 4
    let pixelBytes = h * bytesPerRow
    var out = Data(count: rawRGBAHeaderSize + pixelBytes)
    let cs = CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB()
    let ok = out.withUnsafeMutableBytes { rawBuf -> Bool in
        guard let base = rawBuf.baseAddress else { return false }
        for (i, b) in rawRGBAMagic.enumerated() {
            base.storeBytes(of: b, toByteOffset: i, as: UInt8.self)
        }
        writeLE32(UInt32(w), into: base, offset: 4)
        writeLE32(UInt32(h), into: base, offset: 8)
        writeLE32(UInt32(bytesPerRow), into: base, offset: 12)
        guard let ctx = CGContext(
            data: base.advanced(by: rawRGBAHeaderSize),
            width: w,
            height: h,
            bitsPerComponent: 8,
            bytesPerRow: bytesPerRow,
            space: cs,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue
        ) else {
            return false
        }
        ctx.interpolationQuality = .none
        ctx.clear(CGRect(x: 0, y: 0, width: w, height: h))
        ctx.draw(img, in: CGRect(x: 0, y: 0, width: w, height: h))
        return true
    }
    return ok ? out : nil
}

private func writeRawRGBAImage(_ img: CGImage, toPath path: String) -> Bool {
    guard let data = encodeRawRGBAImage(img) else { return false }
    let fd = Darwin.open(path, O_CREAT | O_EXCL | O_WRONLY | O_NOFOLLOW, 0o600)
    guard fd >= 0 else { return false }
    let ok = data.withUnsafeBytes { rawBuf -> Bool in
        guard let base = rawBuf.baseAddress else { return false }
        var offset = 0
        let total = rawBuf.count
        while offset < total {
            let n = Darwin.write(fd, base.advanced(by: offset), total - offset)
            if n > 0 {
                offset += n
            } else if n < 0 && errno == EINTR {
                continue
            } else {
                return false
            }
        }
        return true
    }
    Darwin.close(fd)
    if !ok {
        Darwin.unlink(path)
    }
    return ok
}

private func decodeRawRGBAImage(_ data: Data) -> CGImage? {
    guard data.count >= rawRGBAHeaderSize else { return nil }
    for (i, b) in rawRGBAMagic.enumerated() {
        if data[i] != b { return nil }
    }
    let w = Int(readLE32(from: data, offset: 4))
    let h = Int(readLE32(from: data, offset: 8))
    let bytesPerRow = Int(readLE32(from: data, offset: 12))
    guard w > 0, h > 0, w <= rawRGBAMaxDim, h <= rawRGBAMaxDim,
          w * h <= rawRGBAMaxPixels, bytesPerRow == w * 4,
          data.count == rawRGBAHeaderSize + h * bytesPerRow
    else {
        return nil
    }
    let pixels = Data(data.subdata(in: rawRGBAHeaderSize..<data.count))
    guard let provider = CGDataProvider(data: pixels as CFData) else { return nil }
    let cs = CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB()
    return CGImage(
        width: w,
        height: h,
        bitsPerComponent: 8,
        bitsPerPixel: 32,
        bytesPerRow: bytesPerRow,
        space: cs,
        bitmapInfo: CGBitmapInfo(rawValue: CGImageAlphaInfo.premultipliedLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue),
        provider: provider,
        decode: nil,
        shouldInterpolate: true,
        intent: .defaultIntent
    )
}

private func readRawRGBAImage(fromPath path: String) -> CGImage? {
    guard let data = try? Data(contentsOf: URL(fileURLWithPath: path)) else { return nil }
    return decodeRawRGBAImage(data)
}

private func acquireSCKCaptureLock(timeoutSeconds: Double) -> Int32? {
    let lockPath = FileManager.default.temporaryDirectory
        .appendingPathComponent("gbx-sck-capture.lock").path
    let fd = Darwin.open(lockPath, O_CREAT | O_RDWR | O_NOFOLLOW, 0o600)
    guard fd >= 0 else { return nil }
    let deadline = Date().timeIntervalSinceReferenceDate + timeoutSeconds
    while true {
        if flock(fd, LOCK_EX | LOCK_NB) == 0 {
            return fd
        }
        if errno != EWOULDBLOCK && errno != EINTR {
            Darwin.close(fd)
            return nil
        }
        if Date().timeIntervalSinceReferenceDate >= deadline {
            Darwin.close(fd)
            return nil
        }
        usleep(10_000)
    }
}

private func runSCKCaptureSubcommand(_ args: [String]) -> Int32 {
    guard args.count >= 2, let req = parseSCKCaptureRequest(args[1]) else {
        return 2
    }
    let outputPath = args[0]
    guard let lockFD = acquireSCKCaptureLock(timeoutSeconds: 1.8) else {
        return 3
    }
    defer {
        _ = flock(lockFD, LOCK_UN)
        Darwin.close(lockFD)
    }

    #if compiler(>=5.9)
    if #available(macOS 14.0, *) {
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
            let cfg = SCStreamConfiguration()
            cfg.showsCursor = false
            let srcW: Double
            let srcH: Double
            if req.fullScreen {
                guard let display = content.displays.first(where: { $0.displayID == mainDisplayID }) ?? content.displays.first else {
                    return
                }
                filter = SCContentFilter(display: display, excludingWindows: [])
                srcW = Double(display.width) * req.displayScale
                srcH = Double(display.height) * req.displayScale
            } else if let wid = req.windowID,
                      let scWin = content.windows.first(where: { Int($0.windowID) == wid })
            {
                let childSet = Set(req.childWindowIDs)
                let childSCWins = childSet.isEmpty ? [] : content.windows.filter { childSet.contains(Int($0.windowID)) }
                if !childSCWins.isEmpty,
                   let hostDisplay = content.displays.first(where: { $0.frame.intersects(scWin.frame) }) ?? content.displays.first
                {
                    // Composite parent shell + attached child renderer windows (e.g. WeChat + WeChatAppEx).
                    let included = [scWin] + childSCWins
                    filter = SCContentFilter(display: hostDisplay, including: included)
                    cfg.sourceRect = CGRect(
                        x: scWin.frame.origin.x - hostDisplay.frame.origin.x,
                        y: scWin.frame.origin.y - hostDisplay.frame.origin.y,
                        width: scWin.frame.width,
                        height: scWin.frame.height
                    )
                } else {
                    filter = SCContentFilter(desktopIndependentWindow: scWin)
                    cfg.ignoreShadowsSingleWindow = true
                }
                srcW = Double(scWin.frame.width) * req.displayScale
                srcH = Double(scWin.frame.height) * req.displayScale
            } else {
                return
            }
            if srcW < 4 || srcH < 4 { return }
            var targetW = Int(srcW.rounded())
            var targetH = Int(srcH.rounded())
            let limitDim = req.hasRegion ? max(req.maxDim, 4096) : req.maxDim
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
        if sem.wait(timeout: .now() + 3.5) == .timedOut {
            task.cancel()
            return 4
        }
        guard let img = box.get() else {
            return 1
        }
        return writeRawRGBAImage(img, toPath: outputPath) ? 0 : 5
    }
    #endif
    return 1
}

if CommandLine.arguments.count >= 2 && CommandLine.arguments[1] == "--sck-capture" {
    exit(runSCKCaptureSubcommand(Array(CommandLine.arguments.dropFirst(2))))
} else {
    CUAHelper().run()
}
