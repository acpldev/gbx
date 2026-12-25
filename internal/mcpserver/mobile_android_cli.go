package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// findAndroidCLIPath locates Google's official Android CLI (`android`) across
// ANDROID_CLI_PATH, PATH, and standard macOS/Linux/Windows install locations.
func findAndroidCLIPath() string {
	if envPath := strings.TrimSpace(os.Getenv("ANDROID_CLI_PATH")); envPath != "" {
		if info, err := os.Stat(envPath); err == nil && !info.IsDir() {
			return envPath
		}
	}
	var candidates []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if runtime.GOOS == "windows" {
			if localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localApp != "" {
				candidates = append(candidates,
					filepath.Join(localApp, "Android", "cli", "bin", "android.exe"),
					filepath.Join(localApp, "android-cli", "android.exe"),
				)
			}
			candidates = append(candidates, filepath.Join(home, ".android", "cli", "bin", "android.exe"))
		} else {
			candidates = append(candidates,
				filepath.Join(home, ".android", "cli", "bin", "android"),
				filepath.Join(home, ".local", "bin", "android"),
			)
		}
	}
	if runtime.GOOS == "darwin" {
		candidates = append(candidates, "/opt/homebrew/bin/android", "/usr/local/bin/android")
	} else if runtime.GOOS == "linux" {
		candidates = append(candidates, "/usr/local/bin/android")
	}
	return findMobileBinary("android", candidates)
}

// resolveAndroidCLISDK queries `android info sdk` once per CLI path so GBX aligns
// its adb binary with the exact SDK used by Android CLI (preventing adb server restarts).
func (b *defaultMobileBackend) resolveAndroidCLISDK(ctx context.Context, cliPath string) string {
	if cliPath == "" {
		return ""
	}
	b.mu.Lock()
	if b.androidCLISDKChecked && b.androidCLISDKFor == cliPath {
		sdk := b.androidCLISDK
		b.mu.Unlock()
		return sdk
	}
	b.mu.Unlock()

	cmdCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, _, err := b.runner.Run(cmdCtx, nil, cliPath, "info", "sdk")
	sdk := ""
	if err == nil {
		line := strings.TrimSpace(string(out))
		if idx := strings.IndexByte(line, '\n'); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line != "" && !strings.Contains(strings.ToLower(line), "not found") {
			sdk = line
		}
	}

	b.mu.Lock()
	b.androidCLISDKChecked = true
	b.androidCLISDKFor = cliPath
	b.androidCLISDK = sdk
	b.mu.Unlock()
	return sdk
}

func findADBPathWithPreferredSDK(preferredSDK string) string {
	bin := "adb"
	if runtime.GOOS == "windows" {
		bin = "adb.exe"
	}
	if preferredSDK != "" {
		cand := filepath.Join(preferredSDK, "platform-tools", bin)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	return findADBPath()
}

func isPotentialDroidsimSerial(serial string) bool {
	s := strings.ToLower(strings.TrimSpace(serial))
	return strings.HasPrefix(s, "127.0.0.1:") || strings.HasPrefix(s, "localhost:") || strings.HasPrefix(s, "emulator-")
}

// isDroidsimDevice checks and caches whether an ADB serial is an `android apksim` (droidsim)
// host-ART instance (`getprop ro.droidsim == 1`), which has a reduced adb shell without sh -c
// or app_process support.
func (b *defaultMobileBackend) isDroidsimDevice(ctx context.Context, adbPath, serial string) bool {
	if adbPath == "" || serial == "" || !isPotentialDroidsimSerial(serial) {
		return false
	}
	b.mu.Lock()
	if v, ok := b.droidsimSerials[serial]; ok {
		b.mu.Unlock()
		return v
	}
	b.mu.Unlock()

	cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, _, err := b.runner.Run(cmdCtx, nil, adbPath, "-s", serial, "shell", "getprop", "ro.droidsim")
	isSim := err == nil && strings.TrimSpace(string(out)) == "1"

	b.mu.Lock()
	if b.droidsimSerials == nil {
		b.droidsimSerials = map[string]bool{}
	}
	b.droidsimSerials[serial] = isSim
	b.mu.Unlock()
	return isSim
}

func (b *defaultMobileBackend) hasActiveTouches(serial string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.activeTouches[serial]) > 0
}

// ── Android CLI Layout Inspection (`android layout --flat`) ──────────────────

type androidCLILayoutNode struct {
	Class        string                 `json:"class"`
	Role         string                 `json:"role"`
	Package      string                 `json:"package"`
	Text         string                 `json:"text"`
	ResourceID   string                 `json:"resource-id"`
	ContentDesc  string                 `json:"content-desc"`
	Interactions []string               `json:"interactions"`
	State        []string               `json:"state"`
	Bounds       string                 `json:"bounds"`
	Center       string                 `json:"center"`
	OffScreen    bool                   `json:"off-screen"`
	Hidden       bool                   `json:"hidden"`
	Disabled     bool                   `json:"disabled"`
	Children     []androidCLILayoutNode `json:"children"`
	Nodes        []androidCLILayoutNode `json:"nodes"`
}

var androidCenterRE = regexp.MustCompile(`\[\s*(\d+)\s*,\s*(\d+)\s*\]`)

func parseAndroidCenter(raw string) (float64, float64, bool) {
	m := androidCenterRE.FindStringSubmatch(raw)
	if len(m) != 3 {
		return 0, 0, false
	}
	x, err1 := strconv.Atoi(m[1])
	y, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return float64(x), float64(y), true
}

func parseAndroidCLILayoutJSON(data []byte, query string, interactiveOnly bool, maxNodes int) ([]MobileNode, string, int, int, bool, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, "", 0, 0, false, errors.New("empty android layout JSON")
	}

	var roots []androidCLILayoutNode
	switch trimmed[0] {
	case '[':
		if err := json.Unmarshal(trimmed, &roots); err != nil {
			return nil, "", 0, 0, false, fmt.Errorf("parse android layout array: %w", err)
		}
	case '{':
		var env struct {
			Windows  []androidCLILayoutNode `json:"windows"`
			Nodes    []androidCLILayoutNode `json:"nodes"`
			Children []androidCLILayoutNode `json:"children"`
		}
		if err := json.Unmarshal(trimmed, &env); err != nil {
			return nil, "", 0, 0, false, fmt.Errorf("parse android layout object: %w", err)
		}
		switch {
		case len(env.Windows) > 0:
			roots = env.Windows
		case len(env.Nodes) > 0:
			roots = env.Nodes
		case len(env.Children) > 0:
			roots = env.Children
		default:
			var single androidCLILayoutNode
			if err := json.Unmarshal(trimmed, &single); err != nil {
				return nil, "", 0, 0, false, err
			}
			if single.Class != "" || single.Bounds != "" || single.Text != "" || single.ResourceID != "" {
				roots = []androidCLILayoutNode{single}
			}
		}
	default:
		return nil, "", 0, 0, false, errors.New("android layout output is not JSON")
	}

	var (
		nodes      []MobileNode
		topPackage string
		maxX, maxY int
		truncated  bool
	)

	var walk func(n androidCLILayoutNode, depth int, inheritedPkg string)
	walk = func(n androidCLILayoutNode, depth int, inheritedPkg string) {
		pkg := strings.TrimSpace(n.Package)
		if pkg == "" {
			pkg = inheritedPkg
		}
		if topPackage == "" && pkg != "" && !strings.HasPrefix(pkg, "com.android.systemui") {
			topPackage = pkg
		}

		box, hasBox := parseAndroidBounds(n.Bounds)
		if !hasBox {
			if cx, cy, ok := parseAndroidCenter(n.Center); ok {
				box = [4]float64{cx - 12, cy - 12, 24, 24}
				hasBox = true
			}
		}
		if hasBox {
			if rx := int(math.Round(box[0] + box[2])); rx > maxX {
				maxX = rx
			}
			if ry := int(math.Round(box[1] + box[3])); ry > maxY {
				maxY = ry
			}
		}

		var clickable, focusable, scrollable, checkable, longClickable, secure bool
		for _, act := range n.Interactions {
			switch strings.ToUpper(strings.TrimSpace(act)) {
			case "CLICKABLE":
				clickable = true
			case "FOCUSABLE":
				focusable = true
			case "SCROLLABLE":
				scrollable = true
			case "CHECKABLE":
				checkable = true
			case "LONG-CLICKABLE", "LONG_CLICKABLE":
				longClickable = true
			case "PASSWORD":
				secure = true
			}
		}
		var checked, focused, selected bool
		for _, st := range n.State {
			switch strings.ToUpper(strings.TrimSpace(st)) {
			case "CHECKED":
				checked = true
			case "FOCUSED":
				focused = true
			case "SELECTED":
				selected = true
			}
		}

		role := shortAndroidClass(firstNonEmptyStr(n.Class, n.Role))
		if strings.Contains(strings.ToLower(role), "password") {
			secure = true
		}
		editable := strings.Contains(role, "EditText") || strings.Contains(role, "AutoCompleteTextView")
		text := truncateMobileText(n.Text, 160)
		desc := truncateMobileText(n.ContentDesc, 160)
		resID := strings.TrimSpace(n.ResourceID)
		if secure {
			text = "<redacted>"
		}

		isInteractive := clickable || editable || scrollable || checkable || longClickable || (focusable && (text != "" || desc != ""))
		hasContent := text != "" || desc != "" || resID != ""
		keep := hasBox && !n.Hidden && (!androidContainerClasses[role] || isInteractive || hasContent)
		// Mini-program / WebView canvases emit anonymous filler boxes (no class/role, no text,
		// no interactions); dropping them keeps sparse-canvas detection honest.
		if role == "" && !isInteractive && !hasContent {
			keep = false
		}
		if interactiveOnly {
			keep = hasBox && !n.Hidden && isInteractive
		}
		if keep && query != "" {
			hay := strings.ToLower(role + " " + resID + " " + text + " " + desc)
			if !strings.Contains(hay, query) {
				keep = false
			}
		}
		if keep {
			if len(nodes) >= maxNodes {
				truncated = true
			} else {
				mn := MobileNode{
					Ref:         fmt.Sprintf("e%d", len(nodes)+1),
					Role:        role,
					ResourceID:  resID,
					Text:        text,
					Description: desc,
					Clickable:   clickable || longClickable,
					Editable:    editable,
					Scrollable:  scrollable,
					Focused:     focused,
					Disabled:    n.Disabled,
					Secure:      secure,
					Box:         box,
					Depth:       depth,
				}
				if checkable || checked {
					v := checked
					mn.Checked = &v
				}
				if selected && mn.Value == "" && !secure {
					mn.Value = "selected"
				}
				nodes = append(nodes, mn)
			}
		}

		for _, ch := range n.Children {
			walk(ch, depth+1, pkg)
		}
		for _, ch := range n.Nodes {
			walk(ch, depth+1, pkg)
		}
	}

	for _, r := range roots {
		walk(r, 0, "")
	}
	return nodes, topPackage, maxX, maxY, truncated, nil
}

func (b *defaultMobileBackend) inspectAndroidWithCLI(ctx context.Context, dev MobileDevice, cliPath, adbPath, query string, interactiveOnly bool, maxNodes int, recordSnapshot bool) (MobileInspectResult, error) {
	if cliPath == "" {
		return MobileInspectResult{}, errors.New("android CLI not available")
	}
	runLayout := func(noIdle bool) ([]byte, error) {
		cmdCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		args := []string{"layout", "--device=" + dev.DeviceID, "--flat"}
		if !interactiveOnly {
			args = append(args, "--full")
		}
		if noIdle {
			args = append(args, "--no-idle")
		}
		out, stderr, err := b.runner.Run(cmdCtx, nil, cliPath, args...)
		if err != nil {
			return nil, fmt.Errorf("android layout failed: %v (%s)", err, strings.TrimSpace(string(stderr)))
		}
		return out, nil
	}

	out, err := runLayout(false)
	if err != nil {
		// Animated screens can miss the default idle wait; retry once with --no-idle.
		out, err = runLayout(true)
		if err != nil {
			return MobileInspectResult{}, err
		}
	}

	nodes, topPkg, devW, devH, truncated, err := parseAndroidCLILayoutJSON(out, query, interactiveOnly, maxNodes)
	if err != nil {
		return MobileInspectResult{}, err
	}
	if devW == 0 || devH == 0 {
		devW, devH = b.getAndroidScreenSize(ctx, adbPath, dev.DeviceID)
	} else {
		b.rememberDeviceSize(dev.DeviceID, devW, devH)
	}
	var snapID int
	if recordSnapshot {
		snapID = b.storeMobileSnapshot(dev.DeviceID, dev.Platform, nodes, nil, 0)
	}

	currentApp := ""
	if adbPath != "" {
		focusCtx, focusCancel := context.WithTimeout(ctx, 2*time.Second)
		if focusOut, _, ferr := b.runner.Run(focusCtx, nil, adbPath, "-s", dev.DeviceID, "shell", "dumpsys window displays 2>/dev/null | grep -m 2 -E 'mCurrentFocus|mFocusedApp' || true"); ferr == nil {
			currentApp = parseAndroidCurrentApp(string(focusOut))
		}
		focusCancel()
	}
	if currentApp == "" {
		currentApp = topPkg
	}

	hint := ""
	if query == "" && isSparseCanvasNodes(nodes) {
		hint = "Sparse Accessibility tree (likely a WebView, Flutter/Unity canvas, or mini-game). Prefer mobile_screenshot(detect_visual=true) to auto-label clickable visual refs (v1, v2...) or mobile_screenshot(grid=true, format='jpeg') with stateful mobile_act actions (touch_down, touch_move with dx/dy, touch_up, touch_path), or mobile_inspect(ocr_fallback=true) / mobile_screenshot(ocr=true) for host-OCR text boxes (t1, t2...) usable via mobile_act(ref='t1') or mobile_act(action='tap', ocr_text='...')."
	}
	return MobileInspectResult{
		Snapshot:     snapID,
		DeviceID:     dev.DeviceID,
		Platform:     "android",
		Backend:      "android-cli",
		CurrentApp:   currentApp,
		DeviceWidth:  devW,
		DeviceHeight: devH,
		Orientation:  mobileOrientation(devW, devH),
		NodeCount:    len(nodes),
		Truncated:    truncated,
		Hint:         hint,
		Nodes:        nodes,
	}, nil
}

// ── Android CLI Semantic Actions (`android input`) ───────────────────────────

func (b *defaultMobileBackend) actAndroidWithCLI(ctx context.Context, dev MobileDevice, caps MobileCapabilities, req MobileActRequest, res *MobileActResult, runAgent func(string, time.Duration) (bool, error)) (bool, error) {
	selector := strings.TrimSpace(req.Selector)
	untilSelector := strings.TrimSpace(req.UntilSelector)
	if selector == "" && untilSelector == "" {
		return false, nil
	}
	if b.hasActiveTouches(dev.DeviceID) {
		return true, errors.New("cannot run selector-based android input while touch_down pointers are active; call touch_up or touch_cancel first")
	}
	cli := caps.AndroidCLIPath
	if cli == "" {
		return true, errors.New("selector / until_selector requires Google Android CLI (`android`); install Android CLI or use mobile_inspect + ref instead")
	}

	matchMode := strings.ToLower(strings.TrimSpace(req.Match))
	if matchMode != "" && matchMode != "single" && matchMode != "first" {
		return true, fmt.Errorf("unsupported match mode %q (expected 'single' or 'first')", req.Match)
	}

	runCLI := func(timeout time.Duration, args ...string) (string, error) {
		cmdCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		full := append([]string{"input", "--device=" + dev.DeviceID}, args...)
		out, stderr, err := b.runner.Run(cmdCtx, nil, cli, full...)
		if err != nil {
			msg := strings.TrimSpace(string(stderr))
			if msg == "" {
				msg = strings.TrimSpace(string(out))
			}
			return "", fmt.Errorf("android %s failed: %v (%s)", strings.Join(full, " "), err, msg)
		}
		return strings.TrimSpace(string(out)), nil
	}

	switch res.Action {
	case "tap":
		args := []string{"tap"}
		if matchMode != "" {
			args = append(args, "--match="+matchMode)
		}
		args = append(args, selector)
		out, err := runCLI(10*time.Second, args...)
		if err != nil {
			return true, err
		}
		res.Backend = "android-cli"
		res.Method = "android_cli_input_tap"
		res.Detail["selector"] = selector
		if out != "" {
			res.Detail["output"] = truncateMobileText(out, 400)
		}
		return true, nil

	case "type":
		if selector == "" {
			return false, nil
		}
		// Pure ASCII single-line text can go directly to `android input text`, which clears & types atomically.
		// For CJK/Emoji/multiline text, focus via `android input tap <selector>` then let GbxTouchAgent PASTE_B64 handle UTF-8 cleanly.
		if req.Text != "" && canUseADBInputTextSegments(req.Text) && !strings.ContainsAny(req.Text, "\r\n\t") {
			args := []string{"text"}
			if matchMode != "" {
				args = append(args, "--match="+matchMode)
			}
			if req.PressEnter {
				args = append(args, "--submit")
			}
			args = append(args, req.Text, selector)
			out, err := runCLI(12*time.Second, args...)
			if err != nil {
				return true, err
			}
			res.Backend = "android-cli"
			res.Method = "android_cli_input_text"
			res.Detail["selector"] = selector
			res.Detail["length"] = len(req.Text)
			if out != "" {
				res.Detail["output"] = truncateMobileText(out, 400)
			}
			return true, nil
		}
		// Focus via Android CLI selector, then fall through to GbxTouchAgent/adb UTF-8 paste.
		tapArgs := []string{"tap"}
		if matchMode != "" {
			tapArgs = append(tapArgs, "--match="+matchMode)
		}
		tapArgs = append(tapArgs, selector)
		if _, err := runCLI(10*time.Second, tapArgs...); err != nil {
			return true, err
		}
		res.Detail["selector"] = selector
		time.Sleep(100 * time.Millisecond)
		// Return handled=false so actAndroid executes Clear + PASTE_B64/sendAndroidText + PressEnter without re-tapping.
		return false, nil

	case "swipe":
		dir := strings.ToLower(strings.TrimSpace(req.Direction))
		if dir == "" {
			dir = "down"
		}
		switch dir {
		case "up", "down", "left", "right":
		default:
			return true, fmt.Errorf("unsupported direction %q for android input (expected up/down/left/right)", req.Direction)
		}
		if untilSelector != "" {
			targetSel := selector
			effectiveMatch := matchMode
			if targetSel == "" {
				targetSel = "scrollable=true"
				if effectiveMatch == "" {
					effectiveMatch = "first"
				}
			}
			args := []string{"scroll"}
			if effectiveMatch != "" {
				args = append(args, "--match="+effectiveMatch)
			}
			args = append(args, "--dir="+dir, "--until="+untilSelector, targetSel)
			out, err := runCLI(15*time.Second, args...)
			if err != nil {
				return true, err
			}
			res.Backend = "android-cli"
			res.Method = "android_cli_input_scroll"
			res.Detail["selector"] = targetSel
			res.Detail["until_selector"] = untilSelector
			res.Detail["direction"] = dir
			if out != "" {
				res.Detail["output"] = truncateMobileText(out, 400)
			}
			return true, nil
		}
		args := []string{"swipe"}
		if matchMode != "" {
			args = append(args, "--match="+matchMode)
		}
		args = append(args, "--dir="+dir)
		if req.Distance > 0 && req.Distance <= 1.0 {
			args = append(args, fmt.Sprintf("--distance=%.2f", req.Distance))
		}
		args = append(args, selector)
		out, err := runCLI(12*time.Second, args...)
		if err != nil {
			return true, err
		}
		res.Backend = "android-cli"
		res.Method = "android_cli_input_swipe"
		res.Detail["selector"] = selector
		res.Detail["direction"] = dir
		if out != "" {
			res.Detail["output"] = truncateMobileText(out, 400)
		}
		return true, nil

	default:
		return true, fmt.Errorf("selector is only supported for tap, type, and swipe actions (got %q)", res.Action)
	}
}

// ── Android CLI Visual CV Capture (`android screen capture --annotate`) ──────

var (
	reResolvedCoordPair  = regexp.MustCompile(`^\s*(\d+(?:\.\d+)?)\s+(\d+(?:\.\d+)?)\s*$`)
	reAndroidCLILabelRef = regexp.MustCompile(`#(\d+)`)
)

// firstInvalidAndroidCLILabel extracts the single rejected "#N" label from Android CLI
// diagnostics. Returns 0 when the message is ambiguous (e.g. echoes the whole query).
func firstInvalidAndroidCLILabel(diag string, maxLabels int) int {
	seen := map[int]bool{}
	for _, m := range reAndroidCLILabelRef.FindAllStringSubmatch(diag, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 1 && n <= maxLabels {
			seen[n] = true
		}
	}
	if len(seen) != 1 {
		return 0
	}
	for n := range seen {
		return n
	}
	return 0
}

// androidCLIProbeSizes returns up to k ascending, evenly spaced label counts covering [lo, hi].
func androidCLIProbeSizes(lo, hi, k int) []int {
	if hi < lo || k <= 0 {
		return nil
	}
	span := hi - lo + 1
	if span <= k {
		out := make([]int, 0, span)
		for n := lo; n <= hi; n++ {
			out = append(out, n)
		}
		return out
	}
	out := make([]int, 0, k)
	for i := 1; i <= k; i++ {
		n := lo - 1 + (i*span+k-1)/k
		if len(out) == 0 || out[len(out)-1] != n {
			out = append(out, n)
		}
	}
	return out
}

func parseAndroidCLIResolvedLabels(resolved string) []MobileVisualElement {
	parts := strings.Split(resolved, "|")
	var elems []MobileVisualElement
	for i, part := range parts {
		m := reResolvedCoordPair.FindStringSubmatch(part)
		if len(m) != 3 {
			continue
		}
		x, err1 := strconv.ParseFloat(m[1], 64)
		y, err2 := strconv.ParseFloat(m[2], 64)
		if err1 != nil || err2 != nil {
			continue
		}
		// Keep handle numbering aligned with Android CLI badge numbering (#N -> vN).
		elems = append(elems, MobileVisualElement{
			Ref: "v" + strconv.Itoa(i+1),
			X:   math.Round(x*10) / 10,
			Y:   math.Round(y*10) / 10,
		})
	}
	return elems
}

// refineAndroidCLIVisualBoxes attaches real bounding boxes to center-only Android CLI CV
// labels by matching them against pure-Go edge-detected boxes on the clean frame.
func refineAndroidCLIVisualBoxes(clean image.Image, elems []MobileVisualElement) []MobileVisualElement {
	if clean == nil || len(elems) == 0 {
		return elems
	}
	bnds := clean.Bounds()
	w, h := float64(bnds.Dx()), float64(bnds.Dy())
	if w <= 0 || h <= 0 {
		return elems
	}
	cands := detectVisualBoxes(clean, nil, 0, 80, mobileShotMeta{})
	maxArea := w * h * 0.25
	out := make([]MobileVisualElement, len(elems))
	for i, el := range elems {
		if el.Box[2] <= 0 || el.Box[3] <= 0 {
			bestArea := math.MaxFloat64
			for _, c := range cands {
				bx := c.Box
				area := bx[2] * bx[3]
				if area <= 0 || area > maxArea || area >= bestArea {
					continue
				}
				if el.X >= bx[0] && el.X <= bx[0]+bx[2] && el.Y >= bx[1] && el.Y <= bx[1]+bx[3] {
					bestArea = area
					el.Box = bx
					el.Roundness = c.Roundness
				}
			}
			if el.Box[2] <= 0 || el.Box[3] <= 0 {
				const half = 24.0
				x0 := math.Max(0, el.X-half)
				y0 := math.Max(0, el.Y-half)
				x1 := math.Min(w, el.X+half)
				y1 := math.Min(h, el.Y+half)
				el.Box = [4]float64{x0, y0, math.Max(1, x1-x0), math.Max(1, y1-y0)}
			}
			el.Area = int(math.Round(el.Box[2] * el.Box[3]))
		}
		out[i] = el
	}
	return out
}

func (b *defaultMobileBackend) captureAndroidCLIVisualAnnotated(ctx context.Context, dev MobileDevice, cliPath string, minRound float64) (image.Image, []MobileVisualElement, error) {
	if cliPath == "" {
		return nil, nil, errors.New("android CLI not available")
	}
	tmpFile, err := os.CreateTemp("", "gbx-acli-cv-*.png")
	if err != nil {
		return nil, nil, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	args := []string{"screen", "capture", "--device=" + dev.DeviceID, "--annotate", "--output=" + tmpPath}
	if minRound > 0 && minRound <= 1.0 {
		args = append(args, fmt.Sprintf("--min-round=%.2f", minRound))
	}
	capCtx, capCancel := context.WithTimeout(ctx, 12*time.Second)
	_, stderr, err := b.runner.Run(capCtx, nil, cliPath, args...)
	capCancel()
	if err != nil {
		return nil, nil, fmt.Errorf("android screen capture --annotate failed: %v (%s)", err, strings.TrimSpace(string(stderr)))
	}

	raw, err := os.ReadFile(tmpPath)
	if err != nil || len(raw) < 8 {
		return nil, nil, fmt.Errorf("read android screen capture output failed: %w", err)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, fmt.Errorf("decode android screen capture PNG: %w", err)
	}

	elems := b.resolveAndroidCLIVisualLabels(ctx, cliPath, tmpPath, 60)
	return img, elems, nil
}

func (b *defaultMobileBackend) resolveAndroidCLIVisualLabels(ctx context.Context, cliPath, pngPath string, maxLabels int) []MobileVisualElement {
	if maxLabels <= 0 {
		maxLabels = 60
	}
	resolveBatch := func(n int) (string, string, error) {
		tokens := make([]string, n)
		for i := 1; i <= n; i++ {
			tokens[i-1] = "#" + strconv.Itoa(i)
		}
		rCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		out, stderr, err := b.runner.Run(rCtx, nil, cliPath, "screen", "resolve", "--screenshot="+pngPath, "--string="+strings.Join(tokens, "|"))
		if err != nil {
			return "", strings.TrimSpace(string(stderr) + "\n" + string(out)), err
		}
		return strings.TrimSpace(string(out)), "", nil
	}

	resolvedStr, diag, err := resolveBatch(maxLabels)
	if err == nil {
		return parseAndroidCLIResolvedLabels(resolvedStr)
	}

	// Some Android CLI builds exit non-zero if any #N exceeds the detected label count.
	// 1. Trust an unambiguous "#N" diagnostic and retry once with labels #1..#N-1.
	if n := firstInvalidAndroidCLILabel(diag, maxLabels); n > 0 {
		if n == 1 {
			return nil
		}
		if out, _, rerr := resolveBatch(n - 1); rerr == nil {
			return parseAndroidCLIResolvedLabels(out)
		}
	}

	// 2. Bounded parallel probing (<= 3 concurrent rounds of <= 8 processes) instead of a
	// serial binary search that spawned 6-8 sequential `android screen resolve` processes.
	// A batch of #1..#k succeeds iff k <= label count, so each round narrows [lo, hi].
	lo, hi := 1, maxLabels
	best, bestOut := 0, ""
	for round := 0; round < 3 && lo <= hi && ctx.Err() == nil; round++ {
		sizes := androidCLIProbeSizes(lo, hi, 8)
		type probeResult struct {
			ok  bool
			out string
		}
		results := make([]probeResult, len(sizes))
		var wg sync.WaitGroup
		for i, n := range sizes {
			wg.Add(1)
			go func(i, n int) {
				defer wg.Done()
				out, _, perr := resolveBatch(n)
				results[i] = probeResult{ok: perr == nil && out != "", out: out}
			}(i, n)
		}
		wg.Wait()
		newLo, newHi := lo, hi
		for i, n := range sizes {
			if results[i].ok {
				best, bestOut = n, results[i].out
				newLo = n + 1
				continue
			}
			newHi = n - 1
			break
		}
		lo, hi = newLo, newHi
	}
	if best == 0 {
		return nil
	}
	return parseAndroidCLIResolvedLabels(bestOut)
}

// mergeVisualRefs registers detected visual elements (v1, v2...) into latestRefs
// without wiping existing Accessibility refs (e1, e2...), so mobile_act(ref="v3")
// and mobile_act(ref="e1") coexist seamlessly.
func (b *defaultMobileBackend) mergeVisualRefs(deviceID, platform string, elems []MobileVisualElement) {
	if len(elems) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.latestRefs[deviceID]
	if m == nil {
		m = map[string]mobileRefEntry{}
		b.latestRefs[deviceID] = m
	}
	// Replace prior visual refs (v1..vN) while preserving Accessibility refs (e1..eN, sN:eM).
	for k := range m {
		if strings.HasPrefix(k, "v") && len(k) > 1 && k[1] >= '0' && k[1] <= '9' {
			delete(m, k)
		}
	}
	for _, el := range elems {
		box := el.Box
		if box[2] <= 0 || box[3] <= 0 {
			box = [4]float64{el.X - 12, el.Y - 12, 24, 24}
		}
		m[el.Ref] = mobileRefEntry{
			DeviceID: deviceID,
			Platform: platform,
			Box:      box,
			CenterX:  el.X,
			CenterY:  el.Y,
		}
	}
}
