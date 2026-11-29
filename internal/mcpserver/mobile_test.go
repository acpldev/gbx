package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

func makeTestPNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestParseADBDevicesOutput(t *testing.T) {
	raw := `List of devices attached
emulator-5554          device product:sdk_gphone64_arm64 model:sdk_gphone64_arm64 device:emu64a transport_id:1
R58M123456A            device usb:1-1 product:dm3q model:SM_S918B device:dm3q transport_id:2
OFFLINE999             offline transport_id:3
UNAUTH001              unauthorized transport_id:4
`
	online := parseADBDevicesOutput(raw, false)
	if len(online) != 2 {
		t.Fatalf("online devices = %+v, want 2", online)
	}
	if online[0].DeviceID != "emulator-5554" || online[0].Kind != "emulator" || online[0].State != "connected" {
		t.Fatalf("unexpected emulator entry: %+v", online[0])
	}
	if online[1].DeviceID != "R58M123456A" || online[1].Kind != "physical" || online[1].Model != "SM S918B" {
		t.Fatalf("unexpected physical entry: %+v", online[1])
	}

	all := parseADBDevicesOutput(raw, true)
	if len(all) != 4 {
		t.Fatalf("all devices = %+v, want 4", all)
	}
}

func TestParseSimctlAndDevicectlJSON(t *testing.T) {
	simJSON := []byte(`{
		"devices": {
			"com.apple.CoreSimulator.SimRuntime.iOS-27-0": [
				{"udid": "SIM-BOOTED-1", "name": "iPhone 18 Pro Max", "state": "Booted", "isAvailable": true},
				{"udid": "SIM-SHUT-2", "name": "iPhone 16", "state": "Shutdown", "isAvailable": true},
				{"udid": "SIM-UNAVAIL-3", "name": "Old", "state": "Shutdown", "isAvailable": false}
			]
		}
	}`)
	booted := parseSimctlDevicesJSON(simJSON, "simctl+devicehub", false)
	if len(booted) != 1 || booted[0].DeviceID != "SIM-BOOTED-1" || booted[0].OSVersion != "iOS 27.0" || booted[0].Backend != "simctl+devicehub" {
		t.Fatalf("booted sims = %+v", booted)
	}
	allSims := parseSimctlDevicesJSON(simJSON, "simctl+devicehub", true)
	if len(allSims) != 2 {
		t.Fatalf("all available sims = %+v, want 2", allSims)
	}

	dcJSON := []byte(`{
		"result": {
			"devices": [
				{
					"connectionProperties": {"tunnelState": "connected"},
					"deviceProperties": {"name": "ywhb", "osVersionNumber": "26.5.2"},
					"hardwareProperties": {"udid": "PHYS-1", "reality": "physical", "platform": "iOS", "marketingName": "iPhone 14 Pro Max"}
				},
				{
					"connectionProperties": {"tunnelState": "connected"},
					"deviceProperties": {"name": "iPhone 18 Pro Max"},
					"hardwareProperties": {"udid": "SIM-BOOTED-1", "reality": "simulated", "platform": "iOS"}
				},
				{
					"connectionProperties": {"tunnelState": "unavailable"},
					"deviceProperties": {"name": "OldPhone"},
					"hardwareProperties": {"udid": "PHYS-2", "reality": "physical", "platform": "iOS"}
				}
			]
		}
	}`)
	phys := parseDevicectlDevicesJSON(dcJSON, "devicectl", false)
	if len(phys) != 1 || phys[0].DeviceID != "PHYS-1" || phys[0].Kind != "physical" || phys[0].OSVersion != "iOS 26.5.2" {
		t.Fatalf("physical ios devices = %+v", phys)
	}
}

func TestParseAndroidUIHierarchyXMLPruningAndPasswordRedaction(t *testing.T) {
	xmlInput := []byte(`UI hierchary dumped to: /dev/tty
<?xml version='1.0' encoding='UTF-8' standalone='yes' ?>
<hierarchy rotation="0">
  <node class="android.widget.FrameLayout" bounds="[0,0][1080,2400]" clickable="false" enabled="true">
    <node class="android.widget.LinearLayout" bounds="[0,0][1080,2400]" clickable="false" enabled="true">
      <node class="android.widget.TextView" resource-id="com.app:id/title" text="Sign In" bounds="[40,120][400,200]" clickable="false" enabled="true" />
      <node class="android.widget.EditText" resource-id="com.app:id/password" text="super-secret-123" password="true" clickable="true" enabled="true" focused="true" bounds="[40,260][1040,380]" />
      <node class="android.widget.Button" resource-id="com.app:id/submit" text="Continue" content-desc="Continue" clickable="true" enabled="true" bounds="[40,420][1040,540]" />
    </node>
  </node>
</hierarchy>`)

	nodes, w, h, truncated, err := parseAndroidUIHierarchyXML(xmlInput, "", false, 150)
	if err != nil {
		t.Fatalf("parseAndroidUIHierarchyXML: %v", err)
	}
	if w != 1080 || h != 2400 || truncated {
		t.Fatalf("dimensions = %dx%d truncated=%v", w, h, truncated)
	}
	// Empty FrameLayout and LinearLayout wrappers must be pruned.
	if len(nodes) != 3 {
		t.Fatalf("expected 3 pruned nodes, got %d: %+v", len(nodes), nodes)
	}
	if nodes[0].Role != "TextView" || nodes[0].Text != "Sign In" || nodes[0].Ref != "e1" {
		t.Fatalf("node[0] = %+v", nodes[0])
	}
	if !nodes[1].Secure || nodes[1].Text != "[REDACTED]" || !nodes[1].Editable || !nodes[1].Focused {
		t.Fatalf("password field must be redacted: %+v", nodes[1])
	}
	if nodes[2].Role != "Button" || nodes[2].Text != "Continue" || nodes[2].Description != "" || !nodes[2].Clickable {
		t.Fatalf("node[2] = %+v", nodes[2])
	}

	// Query filter & interactive_only
	filtered, _, _, _, err := parseAndroidUIHierarchyXML(xmlInput, "continue", true, 150)
	if err != nil || len(filtered) != 1 || filtered[0].Text != "Continue" {
		t.Fatalf("filtered = %+v (err=%v)", filtered, err)
	}
}

func TestParseWDAHierarchyXMLRedactsSecureFields(t *testing.T) {
	xmlInput := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<AppiumAUT>
  <XCUIElementTypeApplication name="Settings" x="0" y="0" width="430" height="932" visible="true" enabled="true">
    <XCUIElementTypeOther x="0" y="0" width="430" height="932" visible="true" enabled="true">
      <XCUIElementTypeStaticText name="Wi-Fi" label="Wi-Fi" value="Wi-Fi" x="20" y="100" width="200" height="30" visible="true" enabled="true"/>
      <XCUIElementTypeSecureTextField name="Password" label="Password" value="topsecret" x="20" y="150" width="390" height="44" visible="true" enabled="true"/>
      <XCUIElementTypeButton name="Join" label="Join" x="20" y="210" width="390" height="44" visible="true" enabled="true"/>
      <XCUIElementTypeButton name="Hidden" label="Hidden" x="20" y="270" width="100" height="44" visible="false" enabled="true"/>
    </XCUIElementTypeOther>
  </XCUIElementTypeApplication>
</AppiumAUT>`)

	nodes, w, h, _, err := parseWDAHierarchyXML(xmlInput, "", false, 150)
	if err != nil {
		t.Fatalf("parseWDAHierarchyXML: %v", err)
	}
	if w != 430 || h != 932 {
		t.Fatalf("wda dims = %dx%d", w, h)
	}
	if len(nodes) != 3 {
		t.Fatalf("expected 3 visible nodes, got %+v", nodes)
	}
	if !nodes[1].Secure || nodes[1].Value != "[REDACTED]" {
		t.Fatalf("secure field not redacted: %+v", nodes[1])
	}
	if nodes[2].Role != "Button" || nodes[2].Text != "Join" {
		t.Fatalf("node[2] = %+v", nodes[2])
	}
}

func TestProcessMobileScreenshotBytesResizeAndCrop(t *testing.T) {
	rawPNG := makeTestPNGBytes(t, 1200, 2400)
	res, meta, err := processMobileScreenshotBytes(rawPNG, "dev-1", "ios", "simctl", 1200, "png", nil)
	if err != nil {
		t.Fatalf("processMobileScreenshotBytes: %v", err)
	}
	if res.DeviceWidth != 1200 || res.DeviceHeight != 2400 || res.ImageWidth != 600 || res.ImageHeight != 1200 {
		t.Fatalf("unexpected resized dimensions: %+v", res)
	}
	if res.ScaleX != 2.0 || res.ScaleY != 2.0 || res.MimeType != "image/png" || res.ImageBase64 == "" {
		t.Fatalf("unexpected scale/mime: %+v", res)
	}
	if meta.ScaleX != 2.0 || meta.CropX != 0 {
		t.Fatalf("unexpected meta: %+v", meta)
	}

	// Region crop + JPEG output.
	cropped, cMeta, err := processMobileScreenshotBytes(rawPNG, "dev-1", "ios", "simctl", 1280, "jpeg", &MobileRegion{
		X: 100, Y: 200, Width: 400, Height: 600,
	})
	if err != nil {
		t.Fatalf("cropped jpeg: %v", err)
	}
	if cropped.CropX != 100 || cropped.CropY != 200 || cropped.ImageWidth != 400 || cropped.ImageHeight != 600 || cropped.MimeType != "image/jpeg" {
		t.Fatalf("unexpected cropped result: %+v", cropped)
	}
	if cMeta.ScaleX != 1.0 || cMeta.CropY != 200 {
		t.Fatalf("unexpected cropped meta: %+v", cMeta)
	}
}

func TestMobileScreenshotAnnotationsOverlay(t *testing.T) {
	rawPNG := makeTestPNGBytes(t, 1080, 2160)
	nodes := []MobileNode{
		{Ref: "e1", Role: "Button", Text: "Continue", Clickable: true, Box: [4]float64{100, 200, 400, 120}},
		{Ref: "e2", Role: "TextField", Placeholder: "Email", Editable: true, Box: [4]float64{100, 210, 400, 120}}, // intentionally overlapping e1 to exercise pill collision avoidance
		{Ref: "e3", Role: "Switch", Text: "Dark Mode", Clickable: true, Box: [4]float64{800, 600, 140, 80}},
	}
	plain, _, err := processMobileScreenshotBytesWithNodes(rawPNG, "dev-1", "android", "adb", 1080, "png", nil, false, 0, nil)
	if err != nil {
		t.Fatalf("plain shot: %v", err)
	}
	annotated, _, err := processMobileScreenshotBytesWithNodes(rawPNG, "dev-1", "android", "adb", 1080, "png", nil, true, 4, nodes)
	if err != nil {
		t.Fatalf("annotated shot: %v", err)
	}
	if !annotated.Annotated || annotated.Snapshot != 4 || annotated.AnnotatedCount != 3 || len(annotated.Elements) != 3 {
		t.Fatalf("unexpected annotated metadata: %+v", annotated)
	}
	if annotated.Elements[0].Ref != "e1" || annotated.Elements[0].Label != "Continue" || annotated.Elements[1].Label != "Email" {
		t.Fatalf("unexpected legend elements: %+v", annotated.Elements)
	}
	if annotated.ImageBase64 == plain.ImageBase64 {
		t.Fatal("annotated screenshot pixels must differ from unannotated screenshot")
	}
	decodedBytes, err := base64.StdEncoding.DecodeString(annotated.ImageBase64)
	if err != nil {
		t.Fatalf("decode annotated base64: %v", err)
	}
	if cfg, err := png.DecodeConfig(bytes.NewReader(decodedBytes)); err != nil || cfg.Width != 540 || cfg.Height != 1080 {
		t.Fatalf("annotated PNG dimensions invalid: cfg=%+v err=%v", cfg, err)
	}
}

func TestEscapeADBInputText(t *testing.T) {
	got := escapeADBInputText(`hello world "a&b"`)
	want := `hello%sworld%s\"a\&b\"`
	if got != want {
		t.Fatalf("escapeADBInputText = %q, want %q", got, want)
	}
}

type fakeMobileCmdRunner struct {
	mu      sync.Mutex
	calls   [][]string
	stdin   map[string]string
	handler func(stdin []byte, name string, args ...string) ([]byte, []byte, error)
}

func (f *fakeMobileCmdRunner) Run(_ context.Context, stdin []byte, name string, args ...string) ([]byte, []byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string{name}, args...))
	if f.stdin == nil {
		f.stdin = map[string]string{}
	}
	if len(stdin) > 0 {
		f.stdin[strings.Join(args, " ")] = string(stdin)
	}
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		return h(stdin, name, args...)
	}
	return nil, nil, nil
}

type fakeMobileCUABridge struct {
	mu      sync.Mutex
	calls   []string
	params  []map[string]any
	windows []cuaWindowInfo
}

func (f *fakeMobileCUABridge) Call(_ context.Context, op string, params map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	f.calls = append(f.calls, op)
	f.params = append(f.params, params)
	wins := f.windows
	f.mu.Unlock()
	switch op {
	case "list_windows":
		b, _ := json.Marshal(map[string]any{"accessibility": true, "screen_recording": true, "windows": wins})
		return b, nil
	case "inspect":
		b, _ := json.Marshal(map[string]any{
			"snapshot":           7,
			"subrole_root_found": true,
			"root_bounds":        map[string]any{"x": 800, "y": 200, "width": 300, "height": 600},
			"node_count":         2,
			"truncated":          false,
			"nodes": []map[string]any{
				{"ref": "e1", "role": "AXButton", "description": "Connect", "actions": []string{"AXPress"}, "box": []float64{50, 300, 200, 40}, "depth": 0},
				{"ref": "e2", "role": "AXTextField", "placeholder": "Server URL", "editable": true, "actions": []string{"AXPress"}, "box": []float64{50, 200, 200, 30}, "depth": 0},
			},
		})
		return b, nil
	case "act":
		b, _ := json.Marshal(map[string]any{"action": params["action"], "method": "ok"})
		return b, nil
	default:
		return []byte(`{}`), nil
	}
}
func (f *fakeMobileCUABridge) Close() error { return nil }

func TestDefaultMobileBackendAndroidAndWDARoundTrip(t *testing.T) {
	samplePNG := makeTestPNGBytes(t, 1080, 2160)

	// 1. Test Android adb inspect, screenshot, coord_space='image' tap, ref tap, swipe, type, key, launch_app.
	androidXML := []byte(`<?xml version='1.0'?>
<hierarchy>
  <node class="android.widget.EditText" resource-id="com.app:id/input" text="" clickable="true" enabled="true" bounds="[100,200][980,320]"/>
  <node class="android.widget.EditText" resource-id="com.app:id/pwd" text="secret" password="true" clickable="true" enabled="true" bounds="[100,360][980,480]"/>
  <node class="android.widget.Button" resource-id="com.app:id/go" text="Submit" clickable="true" enabled="true" bounds="[100,520][980,640]"/>
</hierarchy>`)

	runner := &fakeMobileCmdRunner{
		handler: func(stdin []byte, name string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case joined == "devices -l":
				return []byte("List of devices attached\nemulator-5554 device model:Pixel_9 transport_id:1\n"), nil, nil
			case strings.Contains(joined, "uiautomator dump /dev/tty"):
				return androidXML, nil, nil
			case strings.Contains(joined, "screencap -p"):
				return samplePNG, nil, nil
			case strings.Contains(joined, "wm size"):
				return []byte("Physical size: 1080x2160\n"), nil, nil
			default:
				return []byte("ok\n"), nil, nil
			}
		},
	}

	b := newDefaultMobileBackend(nil, nil)
	b.runner = runner
	dev := MobileDevice{DeviceID: "emulator-5554", Platform: "android", Kind: "emulator", Name: "Pixel 9", State: "connected", Backend: "adb"}
	caps := MobileCapabilities{ADBPath: "/fake/adb"}

	insp, err := b.inspectAndroid(context.Background(), dev, caps.ADBPath, "", false, 150)
	if err != nil || insp.NodeCount != 3 || insp.DeviceWidth != 980 {
		t.Fatalf("inspectAndroid = %+v, err=%v", insp, err)
	}
	if !insp.Nodes[1].Secure || insp.Nodes[1].Text != "[REDACTED]" {
		t.Fatalf("android password not redacted: %+v", insp.Nodes[1])
	}

	// Refuse typing into password field ref e2.
	var actRes MobileActResult
	actRes.Action = "type"
	if err := b.actAndroid(context.Background(), dev, caps, MobileActRequest{Action: "type", Ref: "e2", Text: "abc"}, &actRes); err == nil {
		t.Fatal("expected refusal when typing into Android password field")
	}

	// Tap button ref e3 -> center of [100,520][980,640] = (540, 580).
	actRes = MobileActResult{Action: "tap", Detail: map[string]any{}}
	if err := b.actAndroid(context.Background(), dev, caps, MobileActRequest{Action: "tap", Ref: "e3"}, &actRes); err != nil {
		t.Fatalf("tap ref e3 failed: %v", err)
	}
	if actRes.Detail["x"] != 540 || actRes.Detail["y"] != 580 {
		t.Fatalf("unexpected tap center: %+v", actRes.Detail)
	}

	// Screenshot & coord_space='image' tap mapping (1080x2160 -> 540x1080 when max_dim=1080, scale=2.0).
	shotRes, meta, err := processMobileScreenshotBytes(samplePNG, dev.DeviceID, "android", "adb", 1080, "png", nil)
	if err != nil || shotRes.ImageWidth != 540 || meta.ScaleX != 2.0 {
		t.Fatalf("shotRes=%+v err=%v", shotRes, err)
	}
	b.rememberShot(dev.DeviceID, meta)
	imgX, imgY := 100.0, 250.0
	actRes = MobileActResult{Action: "tap", Detail: map[string]any{}}
	if err := b.actAndroid(context.Background(), dev, caps, MobileActRequest{Action: "tap", CoordSpace: "image", X: &imgX, Y: &imgY}, &actRes); err != nil {
		t.Fatalf("image tap failed: %v", err)
	}
	if actRes.Detail["x"] != 200 || actRes.Detail["y"] != 500 {
		t.Fatalf("image coord_space did not scale 2x: %+v", actRes.Detail)
	}

	// Directional swipe + key + launch_app + open_url.
	b.rememberDeviceSize(dev.DeviceID, 1080, 2160)
	for _, req := range []MobileActRequest{
		{Action: "swipe", Direction: "up"},
		{Action: "type", Text: "hello world", PressEnter: true},
		{Action: "key", Key: "back"},
		{Action: "launch_app", App: "com.android.settings"},
		{Action: "open_url", URL: "https://example.com"},
	} {
		r := MobileActResult{Action: req.Action, Detail: map[string]any{}}
		if err := b.actAndroid(context.Background(), dev, caps, req, &r); err != nil {
			t.Fatalf("android action %s failed: %v", req.Action, err)
		}
	}

	// 2. Test WDA HTTP round-trip (works for physical iOS & Simulator).
	var wdaPaths []string
	var wdaMu sync.Mutex
	wdaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wdaMu.Lock()
		wdaPaths = append(wdaPaths, r.Method+" "+r.URL.Path)
		wdaMu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/status":
			_, _ = w.Write([]byte(`{"value":{"ready":true}}`))
		case "/session":
			_, _ = w.Write([]byte(`{"sessionId":"wda-sess-1"}`))
		case "/source":
			_, _ = w.Write([]byte(`{"value":"<AppiumAUT><XCUIElementTypeApplication x=\"0\" y=\"0\" width=\"430\" height=\"932\" visible=\"true\"><XCUIElementTypeButton label=\"Allow\" x=\"100\" y=\"400\" width=\"200\" height=\"44\" visible=\"true\" enabled=\"true\"/></XCUIElementTypeApplication></AppiumAUT>"}`))
		case "/screenshot":
			_, _ = w.Write([]byte(`{"value":"` + base64.StdEncoding.EncodeToString(samplePNG) + `"}`))
		default:
			_, _ = w.Write([]byte(`{"value":null}`))
		}
	}))
	defer wdaSrv.Close()

	iosDev := MobileDevice{DeviceID: "PHYS-IOS-1", Platform: "ios", Kind: "physical", Name: "My iPhone", State: "connected", Backend: "wda"}
	iosCaps := MobileCapabilities{WDAURL: wdaSrv.URL}
	wdaInsp, err := b.inspectWDA(context.Background(), iosDev, wdaSrv.URL, "", false, 150)
	if err != nil || wdaInsp.NodeCount != 1 || wdaInsp.Nodes[0].Text != "Allow" {
		t.Fatalf("inspectWDA = %+v err=%v", wdaInsp, err)
	}
	wdaPNG, err := b.captureWDAPNG(context.Background(), wdaSrv.URL)
	if err != nil || len(wdaPNG) == 0 {
		t.Fatalf("captureWDAPNG err=%v", err)
	}
	for _, req := range []MobileActRequest{
		{Action: "tap", Ref: "e1"},
		{Action: "swipe", Direction: "up"},
		{Action: "type", Text: "hi", PressEnter: true},
		{Action: "key", Key: "home"},
	} {
		r := MobileActResult{Action: req.Action, Detail: map[string]any{}}
		if err := b.actWDA(context.Background(), iosDev, iosCaps, req, &r); err != nil {
			t.Fatalf("actWDA %s failed: %v", req.Action, err)
		}
	}

	// 3. Test macOS DeviceHub iOSContentGroup mapping & --allow-app guardrail.
	dhWin := cuaWindowInfo{
		WindowID: 45038, PID: 1234, App: "Device Hub", BundleName: "DeviceHub", BundleID: "com.apple.dt.Devices",
		Title: "iPhone 18 Pro Max", IsOnScreen: true,
	}
	dhWin.Bounds.X = 288
	dhWin.Bounds.Y = 164
	dhWin.Bounds.Width = 1100
	dhWin.Bounds.Height = 800
	cuaBridge := &fakeMobileCUABridge{windows: []cuaWindowInfo{dhWin}}
	// When --allow-app only allows Calculator, DeviceHub window lookup must be blocked.
	restricted := newDefaultMobileBackend(cuaBridge, func(app, bundle, bid string) bool {
		return strings.EqualFold(bundle, "Calculator")
	})
	if win, err := restricted.findMacWindow(context.Background(), []string{"com.apple.dt.Devices"}, "iPhone 18 Pro Max", true); err != nil || win != nil {
		t.Fatalf("expected DeviceHub window blocked by allowMacApp, got win=%+v err=%v", win, err)
	}

	// When allowed, inspectIOSSimulatorHost scales iOSContentGroup boxes to device pixels and tap uses background AXPress.
	simBackend := newDefaultMobileBackend(cuaBridge, nil)
	simBackend.rememberDeviceSize("SIM-1", 1200, 2400)
	simDev := MobileDevice{DeviceID: "SIM-1", Platform: "ios", Kind: "simulator", Name: "iPhone 18 Pro Max", State: "booted", Backend: "simctl+devicehub"}
	simInsp, err := simBackend.inspectIOSSimulatorHost(context.Background(), simDev, MobileCapabilities{}, "", false, 150)
	if err != nil || simInsp.NodeCount != 2 {
		t.Fatalf("inspectIOSSimulatorHost = %+v err=%v", simInsp, err)
	}
	// root_bounds is 300x600 while device is 1200x2400 -> 4x scale! Box [50,300,200,40] -> [200,1200,800,160].
	if simInsp.Nodes[0].Box != [4]float64{200, 1200, 800, 160} {
		t.Fatalf("iOSContentGroup box scaling mismatch: got %v, want [200 1200 800 160]", simInsp.Nodes[0].Box)
	}
	tapRes := MobileActResult{Action: "tap", Detail: map[string]any{}}
	if err := simBackend.actIOSHostWindow(context.Background(), simDev, MobileCapabilities{}, "", MobileActRequest{Action: "tap", Ref: "e1"}, &tapRes); err != nil {
		t.Fatalf("sim tap ref e1 failed: %v", err)
	}
	if tapRes.Method != "ios_ax_press" {
		t.Fatalf("expected background ios_ax_press on Simulator ref, got %q", tapRes.Method)
	}
	// Coordinate tap maps device pixel (600, 1200) -> center of root_bounds (800+150=950, 200+300=500).
	cx, cy := 600.0, 1200.0
	coordRes := MobileActResult{Action: "tap", Detail: map[string]any{}}
	if err := simBackend.actIOSHostWindow(context.Background(), simDev, MobileCapabilities{}, "", MobileActRequest{Action: "tap", X: &cx, Y: &cy}, &coordRes); err != nil {
		t.Fatalf("sim coord tap failed: %v", err)
	}
	pts, _ := coordRes.Detail["screen_point"].([]float64)
	if len(pts) != 2 || pts[0] != 950 || pts[1] != 500 {
		t.Fatalf("expected screen_point [950, 500], got %+v", coordRes.Detail)
	}
	_ = os.Getenv("HOME")
}
