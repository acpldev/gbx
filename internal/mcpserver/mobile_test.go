package mcpserver

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func makeTestPNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	pix := img.Pix
	stride := img.Stride
	for y := 0; y < h; y++ {
		row := pix[y*stride : y*stride+w*4]
		gy := uint8(y)
		for x := 0; x < w; x++ {
			off := x * 4
			row[off+0] = uint8(x)
			row[off+1] = gy
			row[off+2] = 128
			row[off+3] = 255
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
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
	rawPNG := makeTestPNGBytes(t, 240, 480)
	res, meta, err := processMobileScreenshotBytes(rawPNG, "dev-1", "ios", "simctl", 240, "png", nil)
	if err != nil {
		t.Fatalf("processMobileScreenshotBytes: %v", err)
	}
	if res.DeviceWidth != 240 || res.DeviceHeight != 480 || res.ImageWidth != 120 || res.ImageHeight != 240 {
		t.Fatalf("unexpected resized dimensions: %+v", res)
	}
	if res.ScaleX != 2.0 || res.ScaleY != 2.0 || res.MimeType != "image/png" || res.ImageBase64 == "" {
		t.Fatalf("unexpected scale/mime: %+v", res)
	}
	if meta.ScaleX != 2.0 || meta.CropX != 0 {
		t.Fatalf("unexpected meta: %+v", meta)
	}

	// Region crop + JPEG output.
	cropped, cMeta, err := processMobileScreenshotBytes(rawPNG, "dev-1", "ios", "simctl", 256, "jpeg", &MobileRegion{
		X: 20, Y: 40, Width: 80, Height: 120,
	})
	if err != nil {
		t.Fatalf("cropped jpeg: %v", err)
	}
	if cropped.CropX != 20 || cropped.CropY != 40 || cropped.ImageWidth != 80 || cropped.ImageHeight != 120 || cropped.MimeType != "image/jpeg" {
		t.Fatalf("unexpected cropped result: %+v", cropped)
	}
	if cMeta.ScaleX != 1.0 || cMeta.CropY != 40 {
		t.Fatalf("unexpected cropped meta: %+v", cMeta)
	}
}

func TestMobileScreenshotAnnotationsOverlay(t *testing.T) {
	rawPNG := makeTestPNGBytes(t, 270, 540)
	nodes := []MobileNode{
		{Ref: "e1", Role: "Button", Text: "Continue", Clickable: true, Box: [4]float64{25, 50, 100, 30}},
		{Ref: "e2", Role: "TextField", Placeholder: "Email", Editable: true, Box: [4]float64{25, 52, 100, 30}}, // intentionally overlapping e1 to exercise pill collision avoidance
		{Ref: "e3", Role: "Switch", Text: "Dark Mode", Clickable: true, Box: [4]float64{200, 150, 35, 20}},
	}
	plain, _, err := processMobileScreenshotBytesWithNodes(rawPNG, "dev-1", "android", "adb", 270, "png", nil, false, 0, nil)
	if err != nil {
		t.Fatalf("plain shot: %v", err)
	}
	annotated, _, err := processMobileScreenshotBytesWithNodes(rawPNG, "dev-1", "android", "adb", 270, "png", nil, true, 4, nodes)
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
	if cfg, err := png.DecodeConfig(bytes.NewReader(decodedBytes)); err != nil || cfg.Width != 135 || cfg.Height != 270 {
		t.Fatalf("annotated PNG dimensions invalid: cfg=%+v err=%v", cfg, err)
	}
}

func TestEscapeADBInputText(t *testing.T) {
	got := escapeADBInputText(`hello world "a&b" 'c'`)
	want := `'hello%sworld%s"a&b"%s'\''c'\'''`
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
	samplePNG := makeTestPNGBytes(t, 270, 540)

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

	// Screenshot & coord_space='image' tap mapping (270x540 -> 135x270 when max_dim=270, scale=2.0).
	shotRes, meta, err := processMobileScreenshotBytes(samplePNG, dev.DeviceID, "android", "adb", 270, "png", nil)
	if err != nil || shotRes.ImageWidth != 135 || meta.ScaleX != 2.0 {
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
	if lastParams := cuaBridge.params[len(cuaBridge.params)-1]; lastParams["restore_focus"] != true || lastParams["activate"] != true {
		t.Fatalf("expected host_window_tap to pass activate=true and restore_focus=true, got %+v", lastParams)
	}

	// Under backgroundOnly=true, background AXPress / AXSetValue still work while foreground host-window fallbacks are blocked.
	simBackend.backgroundOnly = true
	bgTapRes := MobileActResult{Action: "tap", Detail: map[string]any{}}
	if err := simBackend.actIOSHostWindow(context.Background(), simDev, MobileCapabilities{}, "", MobileActRequest{Action: "tap", Ref: "e1"}, &bgTapRes); err != nil || bgTapRes.Method != "ios_ax_press" {
		t.Fatalf("expected background ios_ax_press to stay allowed in backgroundOnly mode, got method=%q err=%v", bgTapRes.Method, err)
	}
	bgTypeRes := MobileActResult{Action: "type", Detail: map[string]any{}}
	if err := simBackend.actIOSHostWindow(context.Background(), simDev, MobileCapabilities{}, "", MobileActRequest{Action: "type", Ref: "e2", Text: "hello"}, &bgTypeRes); err != nil || bgTypeRes.Method != "ios_ax_set_value" {
		t.Fatalf("expected background ios_ax_set_value to stay allowed in backgroundOnly mode, got method=%q err=%v", bgTypeRes.Method, err)
	}
	blockedCoordRes := MobileActResult{Action: "tap", Detail: map[string]any{}}
	if err := simBackend.actIOSHostWindow(context.Background(), simDev, MobileCapabilities{}, "", MobileActRequest{Action: "tap", X: &cx, Y: &cy}, &blockedCoordRes); err == nil || !strings.Contains(err.Error(), "--background-only") {
		t.Fatalf("expected foreground host-window tap blocked in backgroundOnly mode, got err=%v", err)
	}
	blockedSwipeRes := MobileActResult{Action: "swipe", Detail: map[string]any{}}
	if err := simBackend.actIOSHostWindow(context.Background(), simDev, MobileCapabilities{}, "", MobileActRequest{Action: "swipe", Direction: "up"}, &blockedSwipeRes); err == nil || !strings.Contains(err.Error(), "--background-only") {
		t.Fatalf("expected foreground host-window swipe blocked in backgroundOnly mode, got err=%v", err)
	}
	simBackend.backgroundOnly = false
	_ = os.Getenv("HOME")
}

func TestMobileSecurityGuardrailsAndRegressionFixes(t *testing.T) {
	// 1. WDA URL SSRF & fragment smuggling guardrails.
	t.Setenv("GBX_WDA_URL", "")
	for _, allowed := range []string{
		"http://127.0.0.1:8100",
		"http://localhost:8100/",
		"http://[::1]:8100",
	} {
		if got, err := sanitizeWDAURL(allowed); err != nil || got == "" {
			t.Fatalf("expected %q allowed, got (%q, %v)", allowed, got, err)
		}
	}
	for _, blocked := range []string{
		"http://169.254.169.254/latest/meta-data",
		"http://10.0.0.5:8100",
		"http://example.com:8100",
		"file:///etc/passwd",
		"http://127.0.0.1:8100/secret#",
		"http://127.0.0.1:8100?foo=bar",
		"http://user:pass@127.0.0.1:8100",
		"http://127.0.0.1:8100/../admin",
	} {
		if got, err := sanitizeWDAURL(blocked); err == nil {
			t.Fatalf("expected %q rejected by sanitizeWDAURL, got %q", blocked, got)
		}
	}
	// User-configured GBX_WDA_URL permits that LAN WDA origin.
	t.Setenv("GBX_WDA_URL", "http://192.168.1.50:8100/")
	if got, err := sanitizeWDAURL(""); err != nil || got != "http://192.168.1.50:8100" {
		t.Fatalf("expected env GBX_WDA_URL allowed, got (%q, %v)", got, err)
	}
	if got, err := sanitizeWDAURL("http://192.168.1.50:8100"); err != nil || got != "http://192.168.1.50:8100" {
		t.Fatalf("expected matching explicit WDA URL allowed, got (%q, %v)", got, err)
	}
	if _, err := sanitizeWDAURL("http://192.168.1.99:8100"); err == nil {
		t.Fatalf("expected mismatched LAN host rejected")
	}
	t.Setenv("GBX_WDA_URL", "")

	// Cross-host redirect from loopback WDA server must be blocked.
	evilTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"value":{"ready":true}}`))
	}))
	defer evilTarget.Close()
	redirectWDA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(evilTarget.URL, "127.0.0.1", "localhost", 1)+r.URL.Path, http.StatusFound)
	}))
	defer redirectWDA.Close()
	b := newDefaultMobileBackend(nil, nil)
	if b.probeWDA(context.Background(), redirectWDA.URL) {
		t.Fatalf("expected cross-host WDA redirect to be blocked")
	}

	// 2. Android shell quoting (& query URL, multiline/tab ASCII text) & package/URL validation.
	runner := &fakeMobileCmdRunner{}
	b.runner = runner
	dev := MobileDevice{DeviceID: "emulator-5554", Platform: "android", Kind: "emulator", State: "connected", Backend: "adb"}
	caps := MobileCapabilities{ADBPath: "/fake/adb"}

	for _, bad := range []MobileActRequest{
		{Action: "launch_app", App: "com.app; id"},
		{Action: "launch_app", App: "-n"},
		{Action: "terminate_app", App: "com.app && rm -rf /"},
		{Action: "open_url", URL: "javascript:alert(1)"},
		{Action: "open_url", URL: "file:///sdcard/secret"},
		{Action: "open_url", URL: "-d"},
	} {
		r := MobileActResult{Action: bad.Action, Detail: map[string]any{}}
		if err := b.actAndroid(context.Background(), dev, caps, bad, &r); err == nil {
			t.Fatalf("expected Android validation error for %+v", bad)
		}
	}

	// Query URL with '&' must be passed inside single quotes as a single shell command.
	urlRes := MobileActResult{Action: "open_url", Detail: map[string]any{}}
	if err := b.actAndroid(context.Background(), dev, caps, MobileActRequest{
		Action: "open_url",
		URL:    "https://example.com/callback?code=1&state=2",
	}, &urlRes); err != nil {
		t.Fatalf("open_url with & failed: %v", err)
	}
	lastCall := runner.calls[len(runner.calls)-1]
	wantShellCmd := "am start -a android.intent.action.VIEW -d 'https://example.com/callback?code=1&state=2'"
	if len(lastCall) != 5 || lastCall[3] != "shell" || lastCall[4] != wantShellCmd {
		t.Fatalf("unexpected open_url adb args: %#v (want shell %q)", lastCall, wantShellCmd)
	}

	// Multiline + tab ASCII text uses input text + keyevent 61/66 without requiring clipboard.
	runner.calls = nil
	typeRes := MobileActResult{Action: "type", Detail: map[string]any{}}
	if err := b.actAndroid(context.Background(), dev, caps, MobileActRequest{
		Action: "type",
		Text:   "ab\tcd\nef",
	}, &typeRes); err != nil {
		t.Fatalf("multiline Android type failed: %v", err)
	}
	if len(runner.calls) != 5 {
		t.Fatalf("expected 5 adb shell commands (ab, tab, cd, enter, ef), got %d: %#v", len(runner.calls), runner.calls)
	}

	// 3. inspectIDB with 0 matching nodes serializes "nodes": [] (never null).
	idbRunner := &fakeMobileCmdRunner{
		handler: func(_ []byte, _ string, _ ...string) ([]byte, []byte, error) {
			return []byte(`[]`), nil, nil
		},
	}
	b.runner = idbRunner
	idbInsp, err := b.inspectIDB(context.Background(), MobileDevice{DeviceID: "SIM-EMPTY", Platform: "ios", Kind: "simulator"}, "/fake/idb", "", true, 50)
	if err != nil {
		t.Fatalf("inspectIDB failed: %v", err)
	}
	rawJSON, _ := json.Marshal(idbInsp)
	if strings.Contains(string(rawJSON), `"nodes":null`) || !strings.Contains(string(rawJSON), `"nodes":[]`) {
		t.Fatalf("expected non-null empty nodes array, got: %s", rawJSON)
	}

	// 4. actIDB with text starting with '-' places --udid before '--'.
	idbRunner.calls = nil
	idbActRes := MobileActResult{Action: "type", Detail: map[string]any{}}
	if err := b.actIDB(context.Background(), MobileDevice{DeviceID: "SIM-1", Platform: "ios", Kind: "simulator"}, MobileCapabilities{}, "/fake/idb", MobileActRequest{
		Action: "type",
		Text:   "--flag-looking-text",
	}, &idbActRes); err != nil {
		t.Fatalf("actIDB dashed text failed: %v", err)
	}
	if len(idbRunner.calls) != 1 || strings.Join(idbRunner.calls[0], "|") != "/fake/idb|ui|text|--udid|SIM-1|--|--flag-looking-text" {
		t.Fatalf("unexpected idb args for dashed text: %#v", idbRunner.calls)
	}

	// 5. handleMobileWait(wait_for_query) does not overwrite prior latestRefs!
	xmlSeq := 0
	waitRunner := &fakeMobileCmdRunner{
		handler: func(_ []byte, _ string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "devices -l") {
				return []byte("List of devices attached\nemulator-5554 device model:Pixel_9 transport_id:1\n"), nil, nil
			}
			xmlSeq++
			if xmlSeq == 1 {
				return []byte(`<hierarchy><node class="android.widget.Button" text="InitialBtn" clickable="true" enabled="true" bounds="[10,20][110,80]"/></hierarchy>`), nil, nil
			}
			return []byte(`<hierarchy><node class="android.widget.TextView" text="LoadedToast" clickable="false" enabled="true" bounds="[500,500][700,560]"/></hierarchy>`), nil, nil
		},
	}
	wb := newDefaultMobileBackend(nil, nil)
	wb.runner = waitRunner
	firstInsp, err := wb.inspectAndroid(context.Background(), dev, "/fake/adb", "", false, 150)
	if err != nil || firstInsp.NodeCount != 1 {
		t.Fatalf("initial inspect failed: %+v %v", firstInsp, err)
	}
	wb.cachedList = MobileListResult{
		Capabilities: MobileCapabilities{ADBPath: "/fake/adb"},
		Devices:      []MobileDevice{dev},
	}
	wb.cachedListAt = wb.cachedListAt.Add(0) // force fresh via Act -> resolveDevice -> ListDevices
	waitRes := MobileActResult{Action: "wait", Detail: map[string]any{}}
	if _, _, err := wb.handleMobileWait(context.Background(), dev, MobileCapabilities{ADBPath: "/fake/adb"}, MobileActRequest{
		Action:       "wait",
		WaitForQuery: "LoadedToast",
		TimeoutMs:    1000,
	}, &waitRes); err != nil {
		t.Fatalf("handleMobileWait failed: %v", err)
	}
	entry, ok := wb.lookupMobileRef(dev.DeviceID, "e1")
	if !ok || entry.CenterX != 60 || entry.CenterY != 50 {
		t.Fatalf("wait_for_query clobbered prior latestRefs e1: ok=%v entry=%+v", ok, entry)
	}
}

type fakeAndroidTouchAgent struct {
	mu       sync.Mutex
	cmds     []string
	w, h     int
	rot      int
	closed   bool
	cmdError error
}

func (f *fakeAndroidTouchAgent) Command(_ context.Context, line string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmds = append(f.cmds, line)
	if f.cmdError != nil {
		return "", formatAndroidInjectError(f.cmdError)
	}
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(line)), "DISPLAY") {
		return strings.Join([]string{itoa(f.w), itoa(f.h), itoa(f.rot)}, " "), nil
	}
	return "OK", nil
}

func itoa(n int) string {
	return string(bytes.TrimSpace([]byte(json.Number(strings.TrimSpace(string(mustJSON(n)))).String())))
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func (f *fakeAndroidTouchAgent) DisplayInfo() (int, int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.w, f.h, f.rot
}

func (f *fakeAndroidTouchAgent) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func makeRawAndroidScreencap(w, h int, pixFmt uint32, header16 bool) []byte {
	hdrLen := 12
	if header16 {
		hdrLen = 16
	}
	buf := make([]byte, hdrLen+w*h*4)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(w))
	binary.LittleEndian.PutUint32(buf[4:8], uint32(h))
	binary.LittleEndian.PutUint32(buf[8:12], pixFmt)
	for i := 0; i < w*h; i++ {
		off := hdrLen + i*4
		buf[off+0] = 20
		buf[off+1] = 110
		buf[off+2] = 60
		buf[off+3] = 0 // intentionally 0 to verify RGBX forces alpha=255
		if pixFmt == 1 {
			buf[off+3] = 255
		}
	}
	return buf
}

func TestEmbeddedAndroidTouchAgentJARValid(t *testing.T) {
	if len(androidTouchAgentJAR) < 512 {
		t.Fatalf("embedded androidTouchAgentJAR unexpectedly small: %d bytes", len(androidTouchAgentJAR))
	}
	zr, err := zip.NewReader(bytes.NewReader(androidTouchAgentJAR), int64(len(androidTouchAgentJAR)))
	if err != nil {
		t.Fatalf("embedded JAR is not a valid zip: %v", err)
	}
	foundDex := false
	for _, f := range zr.File {
		if f.Name == "classes.dex" {
			foundDex = true
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open classes.dex: %v", err)
			}
			hdr := make([]byte, 8)
			_, err = io.ReadFull(rc, hdr)
			_ = rc.Close()
			if err != nil {
				t.Fatalf("read classes.dex header: %v", err)
			}
			if !bytes.HasPrefix(hdr, []byte("dex\n")) {
				t.Fatalf("invalid DEX magic: %q", hdr)
			}
		}
	}
	if !foundDex {
		t.Fatal("embedded gbx_touch_agent.jar missing classes.dex")
	}
}

func TestAndroidRawScreencapAndLandscapeRotation(t *testing.T) {
	// 1. 12-byte RGBA_8888, 16-byte RGBX_8888, and 16-byte BGRA_8888 decoding.
	raw12 := makeRawAndroidScreencap(64, 32, 1, false)
	img12, ok := decodeAndroidRawScreencap(raw12)
	if !ok || img12.Bounds().Dx() != 64 || img12.Bounds().Dy() != 32 {
		t.Fatalf("decode 12-byte raw screencap failed: ok=%v img=%v", ok, img12)
	}
	raw16RGBX := makeRawAndroidScreencap(48, 24, 2, true)
	img16, ok := decodeAndroidRawScreencap(raw16RGBX)
	if !ok || img16.Pix[3] != 255 {
		t.Fatalf("decode 16-byte RGBX failed or did not set alpha=255: ok=%v alpha=%d", ok, img16.Pix[3])
	}
	raw16BGRA := makeRawAndroidScreencap(16, 16, 5, true)
	imgBGRA, ok := decodeAndroidRawScreencap(raw16BGRA)
	if !ok || imgBGRA.Pix[0] != 60 || imgBGRA.Pix[2] != 20 {
		t.Fatalf("decode 16-byte BGRA did not swap R/B: ok=%v r=%d b=%d", ok, imgBGRA.Pix[0], imgBGRA.Pix[2])
	}
	if _, ok := decodeAndroidRawScreencap(makeTestPNGBytes(t, 16, 16)); ok {
		t.Fatal("PNG payload must not decode as raw screencap")
	}

	// 2. USB vs Wi-Fi serial classification.
	if !isFastRawScreencapSerial("R58M123456A") || !isFastRawScreencapSerial("emulator-5554") {
		t.Fatal("USB and emulator serials should enable raw screencap")
	}
	if isFastRawScreencapSerial("192.168.1.25:5555") || isFastRawScreencapSerial("adb-R58M-abc._adb-tls-connect._tcp") {
		t.Fatal("network/TLS adb serials should stay on compressed PNG screencap")
	}

	// 3. Landscape rotation parsing swaps portrait wm size into landscape dimensions.
	runner := &fakeMobileCmdRunner{
		handler: func(_ []byte, _ string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "wm size"):
				return []byte("Physical size: 1080x2400\n    SurfaceOrientation: 1\n"), nil, nil
			case strings.Contains(joined, "uiautomator dump"):
				return []byte(`<hierarchy><node class="android.webkit.WebView" bounds="[0,0][2400,1080]" clickable="false" enabled="true"/></hierarchy>`), nil, nil
			default:
				return nil, nil, nil
			}
		},
	}
	b := newDefaultMobileBackend(nil, nil)
	b.runner = runner
	w, h := b.getAndroidScreenSize(context.Background(), "/fake/adb", "R58M123")
	if w != 2400 || h != 1080 {
		t.Fatalf("expected landscape 2400x1080 after SurfaceOrientation: 1, got %dx%d", w, h)
	}

	// Sparse WebView/game canvas inspect reports landscape orientation + actionable visual-control hint.
	dev := MobileDevice{DeviceID: "R58M123", Platform: "android", Kind: "physical", Name: "Phone", State: "connected", Backend: "adb"}
	insp, err := b.inspectAndroid(context.Background(), dev, "/fake/adb", "", false, 150)
	if err != nil {
		t.Fatalf("inspectAndroid sparse canvas failed: %v", err)
	}
	if insp.Orientation != "landscape" || !strings.Contains(insp.Hint, "grid=true") {
		t.Fatalf("expected landscape orientation and grid=true canvas hint, got orientation=%q hint=%q", insp.Orientation, insp.Hint)
	}
}

func TestAndroidPersistentTouchAgentStatefulPrecisionWorkflow(t *testing.T) {
	rawLandscape := makeRawAndroidScreencap(640, 320, 1, true)
	fakeAgent := &fakeAndroidTouchAgent{w: 640, h: 320, rot: 1}
	var adbCalls []string
	runner := &fakeMobileCmdRunner{
		handler: func(_ []byte, _ string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			adbCalls = append(adbCalls, joined)
			if strings.HasSuffix(joined, "exec-out screencap") {
				return rawLandscape, nil, nil
			}
			return []byte("ok\n"), nil, nil
		},
	}

	b := newDefaultMobileBackend(nil, nil)
	b.runner = runner
	b.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) {
		return fakeAgent, nil
	}
	dev := MobileDevice{DeviceID: "USBPHONE1", Platform: "android", Kind: "physical", Name: "Phone", State: "connected", Backend: "adb"}
	caps := MobileCapabilities{ADBPath: "/fake/adb", AndroidTouchAgent: true}
	b.mu.Lock()
	b.cachedList = MobileListResult{Capabilities: caps, Devices: []MobileDevice{dev}}
	b.cachedListAt = time.Now()
	b.mu.Unlock()

	// 1. Capture raw USB landscape screenshot with grid + markers + guide line.
	shot, err := b.Screenshot(context.Background(), MobileScreenshotRequest{
		DeviceID: dev.DeviceID,
		Platform: "android",
		MaxDim:   320,
		Format:   "jpeg",
		Grid:     true,
		GridStep: 80,
		Markers:  []MobileMarker{{X: 120, Y: 80, Label: "CUE", Color: "yellow"}},
		Lines:    []MobileGuideLine{{FromX: 120, FromY: 80, ToX: 280, ToY: 40, Color: "cyan"}},
	})
	if err != nil {
		t.Fatalf("Screenshot with raw+grid+markers failed: %v", err)
	}
	if shot.Backend != "adb+raw" || shot.Orientation != "landscape" || !shot.Grid || shot.GridStep != 80 || shot.ScaleX != 2.0 || shot.MimeType != "image/jpeg" {
		t.Fatalf("unexpected raw landscape grid screenshot metadata: %+v", shot)
	}

	// 2. Stateful touch_down -> relative touch_move(dx, dy) in coord_space='image' -> screenshot_after shows active_touches!
	ix, iy := 100.0, 80.0
	downRes, err := b.Act(context.Background(), MobileActRequest{
		Action:     "touch_down",
		DeviceID:   dev.DeviceID,
		CoordSpace: "image",
		X:          &ix,
		Y:          &iy,
	})
	if err != nil || downRes.Method != "android_agent_touch_down" {
		t.Fatalf("touch_down failed: method=%q err=%v", downRes.Method, err)
	}

	dx, dy := 5.0, -3.0
	moveRes, err := b.Act(context.Background(), MobileActRequest{
		Action:           "touch_move",
		DeviceID:         dev.DeviceID,
		CoordSpace:       "image",
		DX:               &dx,
		DY:               &dy,
		WaitMs:           1,
		ScreenshotAfter:  true,
		ScreenshotGrid:   true,
		ScreenshotFormat: "jpeg",
		ScreenshotMaxDim: 320,
	})
	if err != nil || moveRes.Method != "android_agent_touch_move" {
		t.Fatalf("touch_move failed: method=%q err=%v", moveRes.Method, err)
	}
	// Image (100,80) * scale 2 = (200,160); + (5,-3)*2 = (210,154) device px.
	if moveRes.Detail["x"] != 210.0 || moveRes.Detail["y"] != 154.0 {
		t.Fatalf("expected moved coords (210, 154), got %+v", moveRes.Detail)
	}
	if moveRes.Screenshot == nil || len(moveRes.Screenshot.ActiveTouches) != 1 || moveRes.Screenshot.ActiveTouches[0].ImageX != 105.0 || moveRes.Screenshot.ActiveTouches[0].ImageY != 77.0 {
		t.Fatalf("expected active_touches on screenshot_after at image (105,77), got %+v", moveRes.Screenshot)
	}

	// 3. touch_up lifts pointer and clears active_touches.
	upRes, err := b.Act(context.Background(), MobileActRequest{Action: "touch_up", DeviceID: dev.DeviceID})
	if err != nil || upRes.Method != "android_agent_touch_up" {
		t.Fatalf("touch_up failed: method=%q err=%v", upRes.Method, err)
	}
	if len(b.snapshotActiveTouches(dev.DeviceID, nil)) != 0 {
		t.Fatal("active_touches must be empty after touch_up")
	}

	// 4. Multi-waypoint touch_path with hold_start_ms & hold_end_ms (pool power slider).
	pathRes, err := b.Act(context.Background(), MobileActRequest{
		Action:      "touch_path",
		DeviceID:    dev.DeviceID,
		CoordSpace:  "image",
		HoldStartMs: 40,
		HoldEndMs:   150,
		Points: []MobilePathPoint{
			{X: 30, Y: 40},
			{X: 30, Y: 90, DurationMs: 250},
			{X: 30, Y: 130, DurationMs: 200, HoldMs: 50},
		},
	})
	if err != nil || pathRes.Method != "android_agent_touch_path" {
		t.Fatalf("touch_path failed: method=%q err=%v", pathRes.Method, err)
	}

	// 5. Two-finger pinch + touch_cancel + swipe with hold_end_ms.
	pinchRes, err := b.Act(context.Background(), MobileActRequest{Action: "pinch", DeviceID: dev.DeviceID, Scale: 1.8, DurationMs: 200})
	if err != nil || pinchRes.Method != "android_agent_pinch" {
		t.Fatalf("pinch failed: method=%q err=%v", pinchRes.Method, err)
	}
	swipeRes, err := b.Act(context.Background(), MobileActRequest{Action: "swipe", DeviceID: dev.DeviceID, Direction: "down", DurationMs: 250, HoldEndMs: 120})
	if err != nil || swipeRes.Method != "android_agent_swipe" {
		t.Fatalf("swipe via agent failed: method=%q err=%v", swipeRes.Method, err)
	}
	cancelRes, err := b.Act(context.Background(), MobileActRequest{Action: "touch_cancel", DeviceID: dev.DeviceID})
	if err != nil || cancelRes.Method != "android_agent_touch_cancel" {
		t.Fatalf("touch_cancel failed: method=%q err=%v", cancelRes.Method, err)
	}

	// Verify agent received exact protocol commands.
	joinedCmds := strings.Join(fakeAgent.cmds, "\n")
	for _, want := range []string{
		"DOWN 0 200.0 160.0",
		"MOVE 0 210.0 154.0 0",
		"UP 0",
		"PATH 40 150 60.0,80.0,0,0 60.0,180.0,250,0 60.0,260.0,200,50",
		"PINCH ",
		"SWIPE ",
		"CANCEL",
	} {
		if !strings.Contains(joinedCmds, want) {
			t.Fatalf("expected agent command %q in:\n%s", want, joinedCmds)
		}
	}

	// 6. SecurityException / INJECT_EVENTS produces OEM developer-options tip.
	fakeAgent.cmdError = errors.New("SecurityException: Injecting to another application requires INJECT_EVENTS permission")
	if _, err := b.Act(context.Background(), MobileActRequest{Action: "tap", DeviceID: dev.DeviceID, CoordSpace: "image", X: &ix, Y: &iy}); err == nil || !strings.Contains(err.Error(), "USB debugging (Security settings)") {
		t.Fatalf("expected OEM SecurityException hint, got err=%v", err)
	}
	fakeAgent.cmdError = nil

	// 7. Close shuts down the persistent agent cleanly.
	if err := b.Close(); err != nil || !fakeAgent.closed {
		t.Fatalf("Close did not shut down fakeAgent: err=%v closed=%v", err, fakeAgent.closed)
	}

	// 8. When persistent agent cannot start, touch_down/move/up fall back cleanly to adb input motionevent.
	fb := newDefaultMobileBackend(nil, nil)
	fb.runner = runner
	fb.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) {
		return nil, errors.New("app_process unavailable")
	}
	fb.rememberShot(dev.DeviceID, mobileShotMeta{DeviceWidth: 640, DeviceHeight: 320, ImageWidth: 320, ImageHeight: 160, ScaleX: 2, ScaleY: 2})
	fbRes := MobileActResult{Action: "touch_down", Detail: map[string]any{}}
	if err := fb.actAndroid(context.Background(), dev, caps, MobileActRequest{Action: "touch_down", CoordSpace: "image", X: &ix, Y: &iy}, &fbRes); err != nil || fbRes.Method != "adb_motionevent_down" {
		t.Fatalf("expected adb_motionevent_down fallback, got method=%q err=%v", fbRes.Method, err)
	}
}

func makeRawAndroidScreencapFromRGBA(img *image.RGBA) []byte {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	buf := make([]byte, 16+w*h*4)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(w))
	binary.LittleEndian.PutUint32(buf[4:8], uint32(h))
	binary.LittleEndian.PutUint32(buf[8:12], 1) // RGBA_8888
	copy(buf[16:], img.Pix)
	return buf
}

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeColorBlobFrame(w, h int, redX, redY, blueX, blueY int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := color.RGBA{R: 30, G: 35, B: 45, A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, bg)
		}
	}
	fillRect := func(cx, cy, half int, c color.RGBA) {
		for y := cy - half; y <= cy+half; y++ {
			for x := cx - half; x <= cx+half; x++ {
				if x >= 0 && x < w && y >= 0 && y < h {
					img.SetRGBA(x, y, c)
				}
			}
		}
	}
	if redX >= 0 {
		fillRect(redX, redY, 10, color.RGBA{R: 255, G: 32, B: 32, A: 255})
	}
	if blueX >= 0 {
		fillRect(blueX, blueY, 8, color.RGBA{R: 32, G: 64, B: 255, A: 255})
	}
	return img
}

func TestMobileUniversalVisionGzipWaitAndAgentCJKType(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)

	// 1. parseAndroidCurrentApp across common dumpsys formats.
	for _, tc := range []struct {
		in   string
		want string
	}{
		{`  mCurrentFocus=Window{12345 u0 com.example.app/com.example.app.MainActivity}`, `com.example.app/com.example.app.MainActivity`},
		{`  mFocusedApp=ActivityRecord{abc u0 com.foo.bar/.DetailActivity t42}`, `com.foo.bar/.DetailActivity`},
		{`  topResumedActivity=ActivityRecord{def u0 org.demo.web/org.demo.web.WebActivity t9}`, `org.demo.web/org.demo.web.WebActivity`},
		{`  mCurrentFocus=null`, ``},
	} {
		if got := parseAndroidCurrentApp(tc.in); got != tc.want {
			t.Fatalf("parseAndroidCurrentApp(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// 2. Wi-Fi Android device uses adb+raw-gzip (RawWithGzip), inspects current_app,
	// probes find_colors accurately, and exports lossless full-res frame via save_temp.
	frameA := makeColorBlobFrame(640, 320, 120, 80, 480, 220)
	frameAGzip := gzipBytes(t, makeRawAndroidScreencapFromRGBA(frameA))
	wifiDev := MobileDevice{DeviceID: "192.168.1.25:5555", Platform: "android", Kind: "physical", Name: "WiFiPhone", State: "connected", Backend: "adb"}
	wifiCaps := MobileCapabilities{ADBPath: "/fake/adb", AndroidTouchAgent: true}

	var wifiCalls []string
	gzipBroken := false
	wifiRunner := &fakeMobileCmdRunner{
		handler: func(_ []byte, _ string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			wifiCalls = append(wifiCalls, joined)
			switch {
			case strings.Contains(joined, "screencap | gzip -1"):
				if gzipBroken {
					return nil, []byte("gzip: not found"), errors.New("exit 127")
				}
				return frameAGzip, nil, nil
			case strings.HasSuffix(joined, "exec-out screencap -p"):
				return makeTestPNGBytes(t, 640, 320), nil, nil
			case strings.Contains(joined, "dumpsys window displays"):
				return []byte("mCurrentFocus=Window{abc u0 com.demo.reader/com.demo.reader.ArticleActivity}\n"), nil, nil
			case strings.Contains(joined, "wm size"):
				return []byte("Physical size: 320x640\nSurfaceOrientation: 1\n"), nil, nil
			case strings.Contains(joined, "uiautomator dump"):
				return []byte(`<hierarchy><node class="android.widget.Button" text="Next" clickable="true" enabled="true" bounds="[10,10][120,60]"/></hierarchy>`), nil, nil
			default:
				return []byte("ok\n"), nil, nil
			}
		},
	}

	b := newDefaultMobileBackend(nil, nil)
	b.runner = wifiRunner
	b.mu.Lock()
	b.cachedList = MobileListResult{Capabilities: wifiCaps, Devices: []MobileDevice{wifiDev}}
	b.cachedListAt = time.Now()
	b.mu.Unlock()

	insp, err := b.inspectAndroid(context.Background(), wifiDev, "/fake/adb", "", false, 150)
	if err != nil {
		t.Fatalf("inspectAndroid failed: %v", err)
	}
	if insp.CurrentApp != "com.demo.reader/com.demo.reader.ArticleActivity" {
		t.Fatalf("expected current_app populated, got %q", insp.CurrentApp)
	}

	shot, err := b.Screenshot(context.Background(), MobileScreenshotRequest{
		DeviceID: wifiDev.DeviceID,
		Platform: "android",
		MaxDim:   320,
		Format:   "jpeg",
		Grid:     true,
		SaveTemp: true,
		FindColors: []MobileColorQuery{
			{Name: "red_badge", Hex: "#FF2020", Tolerance: 20, MinArea: 20},
			{Name: "blue_dot", Hex: "#2040FF", Tolerance: 20, MinArea: 20},
		},
	})
	if err != nil {
		t.Fatalf("Wi-Fi RawWithGzip screenshot failed: %v", err)
	}
	if shot.Backend != "adb+raw-gzip" {
		t.Fatalf("expected Wi-Fi backend adb+raw-gzip, got %q", shot.Backend)
	}
	if len(shot.ColorMatches) != 2 {
		t.Fatalf("expected 2 color matches, got %+v", shot.ColorMatches)
	}
	if math.Abs(shot.ColorMatches[0].X-120) > 1.5 || math.Abs(shot.ColorMatches[0].Y-80) > 1.5 ||
		math.Abs(shot.ColorMatches[0].ImageX-60) > 1.0 || math.Abs(shot.ColorMatches[0].ImageY-40) > 1.0 {
		t.Fatalf("unexpected red_badge match: %+v", shot.ColorMatches[0])
	}
	if math.Abs(shot.ColorMatches[1].X-480) > 1.5 || math.Abs(shot.ColorMatches[1].Y-220) > 1.5 {
		t.Fatalf("unexpected blue_dot match: %+v", shot.ColorMatches[1])
	}
	if shot.SavedPath == "" || !strings.HasPrefix(shot.SavedPath, filepath.Join(tmpHome, ".gbx", "cache", "mobile-frames")) {
		t.Fatalf("unexpected saved_path: %q", shot.SavedPath)
	}
	savedBytes, err := os.ReadFile(shot.SavedPath)
	if err != nil {
		t.Fatalf("read saved_path failed: %v", err)
	}
	savedImg, err := png.Decode(bytes.NewReader(savedBytes))
	if err != nil {
		t.Fatalf("decode saved lossless PNG failed: %v", err)
	}
	if savedImg.Bounds().Dx() != 640 || savedImg.Bounds().Dy() != 320 {
		t.Fatalf("saved_path must be full-resolution 640x320, got %v", savedImg.Bounds())
	}
	// Verify saved_path was captured cleanly BEFORE grid overlay (background pixel at (5,5) untouched).
	sr, sg, sb, _ := savedImg.At(5, 5).RGBA()
	if uint8(sr>>8) != 30 || uint8(sg>>8) != 35 || uint8(sb>>8) != 45 {
		t.Fatalf("saved_path appears modified by overlay at (5,5): rgb=(%d,%d,%d)", sr>>8, sg>>8, sb>>8)
	}

	// Verify cropped screenshot scopes default find_colors region to the crop.
	croppedShot, err := b.Screenshot(context.Background(), MobileScreenshotRequest{
		DeviceID: wifiDev.DeviceID,
		Platform: "android",
		Region:   &MobileRegion{X: 0, Y: 0, Width: 240, Height: 160},
		FindColors: []MobileColorQuery{
			{Name: "red_badge", Hex: "#FF2020"},
			{Name: "blue_dot", Hex: "#2040FF"},
		},
	})
	if err != nil {
		t.Fatalf("cropped find_colors screenshot failed: %v", err)
	}
	if len(croppedShot.ColorMatches) != 1 || croppedShot.ColorMatches[0].Name != "red_badge" {
		t.Fatalf("expected only red_badge inside crop region, got %+v", croppedShot.ColorMatches)
	}

	// Verify gzip failure falls back cleanly to adb PNG and remembers gzipScreencapBad.
	gzipBroken = true
	pngShot, err := b.Screenshot(context.Background(), MobileScreenshotRequest{DeviceID: wifiDev.DeviceID, Platform: "android"})
	if err != nil || pngShot.Backend != "adb" {
		t.Fatalf("expected fallback to adb PNG when gzip fails, got backend=%q err=%v", pngShot.Backend, err)
	}
	if !b.isGzipScreencapBad(wifiDev.DeviceID) {
		t.Fatal("expected gzipScreencapBad to be cached after gzip failure")
	}

	// 3. Visual frame-diff waiting: wait_for="change" and wait_for="stable" with screenshot_after reuse.
	frameSeq := 0
	frameSeqMu := sync.Mutex{}
	frameStatic1 := makeRawAndroidScreencapFromRGBA(makeColorBlobFrame(320, 160, 40, 40, -1, -1))
	frameStatic2 := makeRawAndroidScreencapFromRGBA(makeColorBlobFrame(320, 160, 200, 100, -1, -1))
	frameStatic3 := makeRawAndroidScreencapFromRGBA(makeColorBlobFrame(320, 160, 260, 120, -1, -1))
	waitFrames := [][]byte{
		// change test: base=1, poll1=1 (no change), poll2=2 (changed!)
		frameStatic1, frameStatic1, frameStatic2,
		// stable test: base=2, poll1=3 (changed), poll2=3, poll3=3, poll4=3 (stable!)
		frameStatic2, frameStatic3, frameStatic3, frameStatic3, frameStatic3,
	}
	usbDev := MobileDevice{DeviceID: "USBWAIT1", Platform: "android", Kind: "physical", Name: "USBPhone", State: "connected", Backend: "adb"}
	usbCaps := MobileCapabilities{ADBPath: "/fake/adb", AndroidTouchAgent: true}
	waitRunner := &fakeMobileCmdRunner{
		handler: func(_ []byte, _ string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			if strings.HasSuffix(joined, "exec-out screencap") {
				frameSeqMu.Lock()
				idx := frameSeq
				frameSeq++
				frameSeqMu.Unlock()
				if idx >= len(waitFrames) {
					idx = len(waitFrames) - 1
				}
				return waitFrames[idx], nil, nil
			}
			return []byte("ok\n"), nil, nil
		},
	}
	wb := newDefaultMobileBackend(nil, nil)
	wb.runner = waitRunner
	wb.mu.Lock()
	wb.cachedList = MobileListResult{Capabilities: usbCaps, Devices: []MobileDevice{usbDev}}
	wb.cachedListAt = time.Now()
	wb.mu.Unlock()

	changeRes, err := wb.Act(context.Background(), MobileActRequest{
		Action:    "wait",
		DeviceID:  usbDev.DeviceID,
		WaitFor:   "change",
		Threshold: 0.005,
		PollMs:    50,
		TimeoutMs: 2000,
	})
	if err != nil || changeRes.Method != "wait_visual_change" {
		t.Fatalf("wait_for=change failed: method=%q err=%v", changeRes.Method, err)
	}

	beforeStableCaptures := frameSeq
	stableRes, err := wb.Act(context.Background(), MobileActRequest{
		Action:           "wait",
		DeviceID:         usbDev.DeviceID,
		WaitFor:          "stable",
		Threshold:        0.005,
		StableMs:         100,
		PollMs:           50,
		TimeoutMs:        2000,
		ScreenshotAfter:  true,
		ScreenshotFormat: "jpeg",
		ScreenshotMaxDim: 320,
	})
	if err != nil || stableRes.Method != "wait_visual_stable" {
		t.Fatalf("wait_for=stable failed: method=%q err=%v", stableRes.Method, err)
	}
	if stableRes.Screenshot == nil || stableRes.Screenshot.Backend != "adb+raw" || stableRes.Screenshot.ImageBase64 == "" {
		t.Fatalf("expected screenshot_after reused from settled frame, got %+v", stableRes.Screenshot)
	}
	// Confirm screenshot_after reused the final wait frame with ZERO extra screencap calls.
	reportedFrames, _ := stableRes.Detail["frames"].(int)
	if frameSeq-beforeStableCaptures != reportedFrames {
		t.Fatalf("expected zero extra screencap for screenshot_after: actual=%d wait_frames=%d", frameSeq-beforeStableCaptures, reportedFrames)
	}

	// 4. GbxTouchAgent fast Clear (KEY_COMBO), ASCII TYPE_B64, and CJK/Emoji PASTE_B64.
	fakeAgent := &fakeAndroidTouchAgent{w: 1080, h: 2400, rot: 0}
	tb := newDefaultMobileBackend(nil, nil)
	tb.runner = waitRunner
	tb.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) {
		return fakeAgent, nil
	}
	tb.mu.Lock()
	tb.cachedList = MobileListResult{Capabilities: usbCaps, Devices: []MobileDevice{usbDev}}
	tb.cachedListAt = time.Now()
	tb.mu.Unlock()

	asciiRes, err := tb.Act(context.Background(), MobileActRequest{
		Action:   "type",
		DeviceID: usbDev.DeviceID,
		Clear:    true,
		Text:     "hello world",
	})
	if err != nil || asciiRes.Method != "android_agent_type" {
		t.Fatalf("expected android_agent_type, got method=%q err=%v", asciiRes.Method, err)
	}

	cjkText := "\u4f60\u597d\u4e16\u754c \U0001f3af"
	cjkRes, err := tb.Act(context.Background(), MobileActRequest{
		Action:   "type",
		DeviceID: usbDev.DeviceID,
		Text:     cjkText,
	})
	if err != nil || cjkRes.Method != "android_agent_paste" {
		t.Fatalf("expected android_agent_paste for CJK/Emoji, got method=%q err=%v", cjkRes.Method, err)
	}

	clearOnlyRes, err := tb.Act(context.Background(), MobileActRequest{
		Action:   "type",
		DeviceID: usbDev.DeviceID,
		Clear:    true,
	})
	if err != nil || clearOnlyRes.Method != "android_agent_clear" {
		t.Fatalf("expected android_agent_clear, got method=%q err=%v", clearOnlyRes.Method, err)
	}

	joinedAgentCmds := strings.Join(fakeAgent.cmds, "\n")
	for _, want := range []string{
		"KEY 123",
		"KEY_COMBO 12288 29",
		"KEY 67",
		"TYPE_B64 " + base64.StdEncoding.EncodeToString([]byte("hello world")),
		"PASTE_B64 " + base64.StdEncoding.EncodeToString([]byte(cjkText)),
	} {
		if !strings.Contains(joinedAgentCmds, want) {
			t.Fatalf("expected agent command %q in:\n%s", want, joinedAgentCmds)
		}
	}
}

func makeButtonAndCircleFrame(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := color.RGBA{R: 28, G: 36, B: 48, A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, bg)
		}
	}
	// Wide rectangular button centered at (150, 85).
	for y := 60; y <= 110; y++ {
		for x := 80; x <= 220; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 235, G: 235, B: 235, A: 255})
		}
	}
	// Circular icon/target centered at (450, 200), radius 24.
	for y := 170; y <= 230; y++ {
		for x := 420; x <= 480; x++ {
			dx, dy := x-450, y-200
			if dx*dx+dy*dy <= 24*24 {
				img.SetRGBA(x, y, color.RGBA{R: 255, G: 82, B: 64, A: 255})
			}
		}
	}
	return img
}

func TestAndroidCLIFirstCoreVisualRefsAndApksim(t *testing.T) {
	dev := MobileDevice{DeviceID: "R58M999", Platform: "android", Kind: "physical", Name: "Pixel", State: "connected", Backend: "adb"}
	capsWithCLI := MobileCapabilities{ADBPath: "/fake/adb", AndroidCLIPath: "/fake/android", AndroidTouchAgent: true}
	fakeAgent := &fakeAndroidTouchAgent{w: 640, h: 320, rot: 1}
	samplePNG := makeTestPNGBytes(t, 640, 320)

	var calls []string
	layoutIdleFailedOnce := false
	layoutHardFail := false
	strictResolve := false

	runner := &fakeMobileCmdRunner{
		handler: func(_ []byte, name string, args ...string) ([]byte, []byte, error) {
			joined := name + " " + strings.Join(args, " ")
			calls = append(calls, joined)
			switch {
			case name == "/fake/android" && len(args) >= 2 && args[0] == "info" && args[1] == "sdk":
				return []byte("/opt/android-sdk\n"), nil, nil
			case name == "/fake/android" && len(args) >= 1 && args[0] == "layout":
				if layoutHardFail {
					return nil, []byte("layout service unavailable"), errors.New("exit 1")
				}
				if !layoutIdleFailedOnce && !strings.Contains(joined, "--no-idle") {
					layoutIdleFailedOnce = true
					return nil, []byte("timed out waiting for idle"), errors.New("exit 1")
				}
				return []byte(`{
					"windows": [{
						"package": "com.example.shop",
						"nodes": [
							{"class": "android.widget.Button", "text": "Submit", "resource-id": "com.example.shop:id/btn_submit", "interactions": ["CLICKABLE"], "bounds": "[100,200][300,260]"},
							{"class": "android.widget.EditText", "text": "SuperSecret123", "resource-id": "com.example.shop:id/pass", "interactions": ["CLICKABLE", "FOCUSABLE", "PASSWORD"], "state": ["FOCUSED"], "bounds": "[100,100][500,160]"}
						]
					}]
				}`), nil, nil
			case name == "/fake/android" && len(args) >= 2 && args[0] == "input":
				return []byte(`{"results":[{"status":"OK"}]}`), nil, nil
			case name == "/fake/android" && len(args) >= 2 && args[0] == "screen" && args[1] == "capture":
				for _, a := range args {
					if strings.HasPrefix(a, "--output=") {
						outPath := strings.TrimPrefix(a, "--output=")
						if err := os.WriteFile(outPath, samplePNG, 0o644); err != nil {
							return nil, nil, err
						}
					}
				}
				return []byte("saved\n"), nil, nil
			case name == "/fake/android" && len(args) >= 2 && args[0] == "screen" && args[1] == "resolve":
				var expr string
				for _, a := range args {
					if strings.HasPrefix(a, "--string=") {
						expr = strings.TrimPrefix(a, "--string=")
					}
				}
				// Labels #1=(140, 90), #2=(480, 210); labels >2 do not exist.
				if strictResolve {
					for _, tok := range strings.Split(expr, "|") {
						if tok != "#1" && tok != "#2" {
							return nil, []byte("unknown label " + tok), errors.New("exit 1")
						}
					}
				}
				out := strings.ReplaceAll(expr, "#1", "140 90")
				out = strings.ReplaceAll(out, "#2", "480 210")
				return []byte(out + "\n"), nil, nil
			case name == "/fake/adb" && strings.Contains(joined, "uiautomator dump"):
				return []byte(`<hierarchy><node class="android.widget.Button" text="FallbackBtn" clickable="true" enabled="true" bounds="[10,10][110,60]"/></hierarchy>`), nil, nil
			case name == "/fake/adb" && strings.Contains(joined, "dumpsys window displays"):
				return []byte("mCurrentFocus=Window{1 u0 com.example.shop/.CheckoutActivity}\n"), nil, nil
			case name == "/fake/adb" && strings.HasSuffix(joined, "exec-out screencap"):
				return makeRawAndroidScreencapFromRGBA(makeButtonAndCircleFrame(640, 320)), nil, nil
			default:
				return []byte("ok\n"), nil, nil
			}
		},
	}

	b := newDefaultMobileBackend(nil, nil)
	b.runner = runner
	b.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) {
		return fakeAgent, nil
	}
	b.mu.Lock()
	b.cachedList = MobileListResult{Capabilities: capsWithCLI, Devices: []MobileDevice{dev}}
	b.cachedListAt = time.Now()
	b.mu.Unlock()

	// 1. resolveAndroidCLISDK caches `android info sdk`.
	if sdk := b.resolveAndroidCLISDK(context.Background(), "/fake/android"); sdk != "/opt/android-sdk" {
		t.Fatalf("resolveAndroidCLISDK = %q, want /opt/android-sdk", sdk)
	}

	// 2. Inspect uses `android layout --flat`, auto-retries with --no-idle, and redacts PASSWORD fields.
	insp, err := b.Inspect(context.Background(), MobileInspectRequest{DeviceID: dev.DeviceID, Platform: "android"})
	if err != nil {
		t.Fatalf("Inspect with Android CLI failed: %v", err)
	}
	if insp.Backend != "android-cli" || insp.NodeCount != 2 || insp.CurrentApp != "com.example.shop/.CheckoutActivity" {
		t.Fatalf("unexpected Android CLI inspect result: %+v", insp)
	}
	if insp.Nodes[0].Text != "Submit" || !insp.Nodes[0].Clickable || insp.Nodes[1].Text != "<redacted>" || !insp.Nodes[1].Secure {
		t.Fatalf("password redaction or node mapping failed: %+v", insp.Nodes)
	}

	// Verify transparent fallback to uiautomator when Android CLI layout errors.
	layoutHardFail = true
	fbInsp, err := b.Inspect(context.Background(), MobileInspectRequest{DeviceID: dev.DeviceID, Platform: "android"})
	if err != nil || fbInsp.Backend != "adb" || fbInsp.NodeCount != 1 || fbInsp.Nodes[0].Text != "FallbackBtn" {
		t.Fatalf("expected uiautomator fallback on CLI failure, got %+v err=%v", fbInsp, err)
	}
	layoutHardFail = false

	// 3. Semantic selector tap, scroll --until, ASCII type, CJK selector+PASTE_B64, and active-touch guardrail.
	tapSel, err := b.Act(context.Background(), MobileActRequest{Action: "tap", DeviceID: dev.DeviceID, Selector: "text=Submit"})
	if err != nil || tapSel.Backend != "android-cli" || tapSel.Method != "android_cli_input_tap" {
		t.Fatalf("selector tap failed: %+v err=%v", tapSel, err)
	}
	scrollRes, err := b.Act(context.Background(), MobileActRequest{Action: "swipe", DeviceID: dev.DeviceID, Direction: "down", UntilSelector: "text=Settings"})
	if err != nil || scrollRes.Method != "android_cli_input_scroll" {
		t.Fatalf("scroll until_selector failed: %+v err=%v", scrollRes, err)
	}
	asciiType, err := b.Act(context.Background(), MobileActRequest{Action: "type", DeviceID: dev.DeviceID, Selector: "id=email", Text: "alice@example.com", PressEnter: true})
	if err != nil || asciiType.Method != "android_cli_input_text" {
		t.Fatalf("ASCII selector type failed: %+v err=%v", asciiType, err)
	}
	cjkSelType, err := b.Act(context.Background(), MobileActRequest{Action: "type", DeviceID: dev.DeviceID, Selector: "id=note", Text: "\u4f60\u597d"})
	if err != nil || cjkSelType.Method != "android_agent_paste" {
		t.Fatalf("CJK selector type should focus via CLI then PASTE_B64 via agent, got %+v err=%v", cjkSelType, err)
	}

	// Active touch_down pointer blocks selector-based android input cleanly.
	tx, ty := 100.0, 100.0
	if _, err := b.Act(context.Background(), MobileActRequest{Action: "touch_down", DeviceID: dev.DeviceID, X: &tx, Y: &ty}); err != nil {
		t.Fatalf("touch_down failed: %v", err)
	}
	if _, err := b.Act(context.Background(), MobileActRequest{Action: "tap", DeviceID: dev.DeviceID, Selector: "text=Submit"}); err == nil || !strings.Contains(err.Error(), "touch_down pointers are active") {
		t.Fatalf("expected active-touch guard error, got %v", err)
	}
	if _, err := b.Act(context.Background(), MobileActRequest{Action: "touch_up", DeviceID: dev.DeviceID}); err != nil {
		t.Fatalf("touch_up failed: %v", err)
	}

	// 4. Android CLI CV capture (`detect_visual=true`) resolves v1/v2 (including binary-search strict mode)
	// and preserves existing e1 Accessibility ref while allowing mobile_act(ref="v2").
	strictResolve = true
	cvShot, err := b.Screenshot(context.Background(), MobileScreenshotRequest{
		DeviceID:     dev.DeviceID,
		Platform:     "android",
		DetectVisual: true,
		MaxDim:       320,
	})
	if err != nil {
		t.Fatalf("Android CLI detect_visual failed: %v", err)
	}
	if cvShot.Backend != "android-cli+cv" || len(cvShot.VisualElements) != 2 || cvShot.VisualElements[1].Ref != "v2" || cvShot.VisualElements[1].X != 480 || cvShot.VisualElements[1].Y != 210 {
		t.Fatalf("unexpected Android CLI CV result: %+v", cvShot)
	}
	if _, ok := b.lookupMobileRef(dev.DeviceID, "e1"); !ok {
		t.Fatal("detect_visual must preserve existing Accessibility e1 ref")
	}
	vTap, err := b.Act(context.Background(), MobileActRequest{Action: "tap", DeviceID: dev.DeviceID, Ref: "v2"})
	if err != nil || vTap.Detail["x"] != 480 || vTap.Detail["y"] != 210 {
		t.Fatalf("tap by visual ref v2 failed: %+v err=%v", vTap, err)
	}

	// 5. Pure-Go detect_visual fallback (no Android CLI) detects button & circle and filters by min_round.
	bNoCLI := newDefaultMobileBackend(nil, nil)
	bNoCLI.runner = runner
	bNoCLI.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) {
		return fakeAgent, nil
	}
	bNoCLI.mu.Lock()
	bNoCLI.cachedList = MobileListResult{
		Capabilities: MobileCapabilities{ADBPath: "/fake/adb", AndroidTouchAgent: true},
		Devices:      []MobileDevice{dev},
	}
	bNoCLI.cachedListAt = time.Now()
	bNoCLI.mu.Unlock()

	goShot, err := bNoCLI.Screenshot(context.Background(), MobileScreenshotRequest{
		DeviceID:     dev.DeviceID,
		Platform:     "android",
		DetectVisual: true,
		MinRound:     0.75,
	})
	if err != nil {
		t.Fatalf("pure-Go detect_visual failed: %v", err)
	}
	if len(goShot.VisualElements) != 1 || goShot.VisualElements[0].Ref != "v1" || math.Abs(goShot.VisualElements[0].X-450) > 3 || math.Abs(goShot.VisualElements[0].Y-200) > 3 {
		t.Fatalf("expected pure-Go min_round=0.75 to isolate circle at (450,200), got %+v", goShot.VisualElements)
	}

	// 6. apksim / droidsim compatibility: detects ro.droidsim=1, avoids sh -c / gzip / app_process.
	var droidCalls []string
	droidRunner := &fakeMobileCmdRunner{
		handler: func(_ []byte, name string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			droidCalls = append(droidCalls, joined)
			switch {
			case strings.Contains(joined, "devices -l"):
				return []byte("List of devices attached\n127.0.0.1:5585 device product:droidsim model:DroidSim\n"), nil, nil
			case strings.Contains(joined, "getprop ro.droidsim"):
				return []byte("1\n"), nil, nil
			case strings.HasSuffix(joined, "shell wm size"):
				return []byte("Physical size: 1080x2400\n"), nil, nil
			case strings.HasSuffix(joined, "exec-out screencap -p"):
				return samplePNG, nil, nil
			case strings.Contains(joined, "screencap | gzip"):
				return nil, []byte("not supported by droidsim adbd"), errors.New("exit 127")
			default:
				return []byte("ok\n"), nil, nil
			}
		},
	}
	db := newDefaultMobileBackend(nil, nil)
	db.runner = droidRunner
	agentStarted := false
	db.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) {
		agentStarted = true
		return fakeAgent, nil
	}
	devs := db.listAndroidDevices(context.Background(), "/fake/adb", "", false)
	if len(devs) != 1 || devs[0].Kind != "apksim" || devs[0].Backend != "adb+apksim" {
		t.Fatalf("expected apksim device classification, got %+v", devs)
	}
	w, h := db.getAndroidScreenSize(context.Background(), "/fake/adb", devs[0].DeviceID)
	if w != 1080 || h != 2400 {
		t.Fatalf("apksim getAndroidScreenSize = %dx%d, want 1080x2400", w, h)
	}
	if _, _, bName, err := db.captureAndroidFrame(context.Background(), "/fake/adb", devs[0].DeviceID); err != nil || bName != "adb" {
		t.Fatalf("apksim captureAndroidFrame should go directly to adb PNG without gzip pipeline, got backend=%q err=%v", bName, err)
	}
	db.mu.Lock()
	db.cachedList = MobileListResult{Capabilities: MobileCapabilities{ADBPath: "/fake/adb"}, Devices: devs}
	db.cachedListAt = time.Now()
	db.mu.Unlock()
	ax, ay := 200.0, 300.0
	apksimTap, err := db.Act(context.Background(), MobileActRequest{Action: "tap", DeviceID: devs[0].DeviceID, X: &ax, Y: &ay})
	if err != nil || apksimTap.Method != "adb_input_tap" || agentStarted {
		t.Fatalf("apksim tap must bypass app_process agent and use adb_input_tap: method=%q agentStarted=%v err=%v", apksimTap.Method, agentStarted, err)
	}
	for _, c := range droidCalls {
		if strings.Contains(c, "screencap | gzip") || strings.Contains(c, "dumpsys input") {
			t.Fatalf("apksim/droidsim must not invoke sh -c pipeline command: %q", c)
		}
	}
}

type mirroringCUABridge struct {
	mu     sync.Mutex
	frames [][]byte
	seq    int
	acts   []map[string]any
	win    cuaWindowInfo
}

func (m *mirroringCUABridge) Call(_ context.Context, op string, params map[string]any) (json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch op {
	case "list_windows":
		b, _ := json.Marshal(map[string]any{
			"accessibility":    true,
			"screen_recording": true,
			"windows":          []cuaWindowInfo{m.win},
		})
		return b, nil
	case "screenshot":
		idx := m.seq
		m.seq++
		if idx >= len(m.frames) {
			idx = len(m.frames) - 1
		}
		raw := m.frames[idx]
		b, _ := json.Marshal(map[string]any{
			"image_width":  320,
			"image_height": 160,
			"scale_x":      1.0,
			"scale_y":      1.0,
			"mime_type":    "image/png",
			"bytes":        len(raw),
			"image_base64": base64.StdEncoding.EncodeToString(raw),
		})
		return b, nil
	case "act":
		m.acts = append(m.acts, params)
		b, _ := json.Marshal(map[string]any{"action": params["action"], "method": "ok"})
		return b, nil
	default:
		return []byte(`{}`), nil
	}
}

func (m *mirroringCUABridge) Close() error { return nil }

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMobileMirroringPipelineTypeEdgeCasesAndTouchAgentStop(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)

	// 1. Physical iOS Mirroring fallback runs full finalizeScreenshotImage pipeline
	// (detect_visual, grid, find_colors, save_temp) AND visual wait_for="change".
	frame1 := encodePNG(t, makeButtonAndCircleFrame(640, 320))
	frame2 := encodePNG(t, makeColorBlobFrame(640, 320, 140, 90, -1, -1))
	mWin := cuaWindowInfo{
		WindowID:   7701,
		PID:        888,
		App:        "iPhone Mirroring",
		BundleName: "ScreenContinuity",
		BundleID:   "com.apple.ScreenContinuity",
		Title:      "iPhone Mirroring",
		IsOnScreen: true,
	}
	mWin.Bounds.X = 100
	mWin.Bounds.Y = 100
	mWin.Bounds.Width = 320
	mWin.Bounds.Height = 188

	mBridge := &mirroringCUABridge{
		frames: [][]byte{frame1, frame1, frame2},
		win:    mWin,
	}
	physDev := MobileDevice{
		DeviceID: "PHYS-MIRROR-1",
		Platform: "ios",
		Kind:     "physical",
		Name:     "My iPhone",
		State:    "connected",
		Backend:  "devicectl",
	}
	failDevicectlRunner := &fakeMobileCmdRunner{
		handler: func(_ []byte, _ string, _ ...string) ([]byte, []byte, error) {
			return nil, []byte("devicectl screenshot unsupported"), errors.New("exit 1")
		},
	}
	mb := newDefaultMobileBackend(mBridge, nil)
	mb.runner = failDevicectlRunner
	mb.mu.Lock()
	mb.cachedList = MobileListResult{Capabilities: MobileCapabilities{}, Devices: []MobileDevice{physDev}}
	mb.cachedListAt = time.Now()
	mb.mu.Unlock()

	mShot, err := mb.Screenshot(context.Background(), MobileScreenshotRequest{
		DeviceID:     physDev.DeviceID,
		Platform:     "ios",
		MaxDim:       320,
		Format:       "jpeg",
		Grid:         true,
		DetectVisual: true,
		MinRound:     0.75,
		SaveTemp:     true,
		FindColors:   []MobileColorQuery{{Name: "coral_circle", Hex: "#FF5240", Tolerance: 25, MinArea: 20}},
	})
	if err != nil {
		t.Fatalf("iOS Mirroring Screenshot failed: %v", err)
	}
	if mShot.Backend != "mirroring" || !mShot.Grid || mShot.MimeType != "image/jpeg" || mShot.SavedPath == "" {
		t.Fatalf("expected mirroring backend with grid+jpeg+save_temp, got %+v", mShot)
	}
	if len(mShot.VisualElements) != 1 || mShot.VisualElements[0].Ref != "v1" || len(mShot.ColorMatches) != 1 {
		t.Fatalf("expected detect_visual v1 and find_colors match on mirroring fallback, got visual=%+v colors=%+v", mShot.VisualElements, mShot.ColorMatches)
	}

	waitChange, err := mb.Act(context.Background(), MobileActRequest{
		Action:    "wait",
		DeviceID:  physDev.DeviceID,
		WaitFor:   "change",
		Threshold: 0.005,
		PollMs:    20,
		TimeoutMs: 1500,
	})
	if err != nil || waitChange.Method != "wait_visual_change" {
		t.Fatalf("expected visual wait_for=change to succeed via iOS Mirroring fallback, got method=%q err=%v", waitChange.Method, err)
	}

	// 2. iOS HostWindow enter-only type(ref="e2", text="", clear=false, press_enter=true)
	// must NOT call AX set_value with text="" (which would wipe existing field contents).
	dhWin := cuaWindowInfo{
		WindowID: 45038, PID: 1234, App: "Device Hub", BundleName: "DeviceHub", BundleID: "com.apple.dt.Devices",
		Title: "iPhone 18 Pro Max", IsOnScreen: true,
	}
	dhWin.Bounds.Width = 300
	dhWin.Bounds.Height = 600
	cuaBridge := &fakeMobileCUABridge{windows: []cuaWindowInfo{dhWin}}
	simBackend := newDefaultMobileBackend(cuaBridge, nil)
	simBackend.rememberDeviceSize("SIM-ENTER", 300, 600)
	simDev := MobileDevice{DeviceID: "SIM-ENTER", Platform: "ios", Kind: "simulator", Name: "iPhone 18 Pro Max", State: "booted", Backend: "simctl+devicehub"}
	if _, err := simBackend.inspectIOSSimulatorHost(context.Background(), simDev, MobileCapabilities{}, "", false, 150); err != nil {
		t.Fatalf("inspectIOSSimulatorHost: %v", err)
	}
	cuaBridge.params = nil
	enterOnlyRes := MobileActResult{Action: "type", Detail: map[string]any{}}
	if err := simBackend.actIOSHostWindow(context.Background(), simDev, MobileCapabilities{}, "", MobileActRequest{
		Action:     "type",
		Ref:        "e2",
		PressEnter: true,
	}, &enterOnlyRes); err != nil {
		t.Fatalf("actIOSHostWindow enter-only failed: %v", err)
	}
	if enterOnlyRes.Method != "host_window_enter" {
		t.Fatalf("expected host_window_enter for enter-only submit, got %q", enterOnlyRes.Method)
	}
	for _, p := range cuaBridge.params {
		if p["action"] == "set_value" {
			t.Fatalf("enter-only type without clear must not invoke destructive set_value: %+v", p)
		}
	}
	// Explicit clear=true with text="" IS allowed to use background ios_ax_set_value.
	clearAXRes := MobileActResult{Action: "type", Detail: map[string]any{}}
	if err := simBackend.actIOSHostWindow(context.Background(), simDev, MobileCapabilities{}, "", MobileActRequest{
		Action: "type",
		Ref:    "e2",
		Clear:  true,
	}, &clearAXRes); err != nil || clearAXRes.Method != "ios_ax_set_value" {
		t.Fatalf("expected ios_ax_set_value on explicit clear=true, got method=%q err=%v", clearAXRes.Method, err)
	}

	// 3. Android ADB fallback clear-only / enter-only Method reporting, plus IDB & WDA clear=true support.
	adbRunner := &fakeMobileCmdRunner{}
	ab := newDefaultMobileBackend(nil, nil)
	ab.runner = adbRunner
	ab.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) {
		return nil, errors.New("agent disabled")
	}
	androidDev := MobileDevice{DeviceID: "emulator-5554", Platform: "android", Kind: "emulator", State: "connected", Backend: "adb"}
	androidCaps := MobileCapabilities{ADBPath: "/fake/adb"}

	adbClearRes := MobileActResult{Action: "type", Detail: map[string]any{}}
	if err := ab.actAndroid(context.Background(), androidDev, androidCaps, MobileActRequest{Action: "type", Clear: true}, &adbClearRes); err != nil || adbClearRes.Method != "adb_clear" {
		t.Fatalf("expected adb_clear, got method=%q err=%v", adbClearRes.Method, err)
	}
	adbEnterRes := MobileActResult{Action: "type", Detail: map[string]any{}}
	if err := ab.actAndroid(context.Background(), androidDev, androidCaps, MobileActRequest{Action: "type", PressEnter: true}, &adbEnterRes); err != nil || adbEnterRes.Method != "adb_keyevent_enter" {
		t.Fatalf("expected adb_keyevent_enter, got method=%q err=%v", adbEnterRes.Method, err)
	}

	idbClearRes := MobileActResult{Action: "type", Detail: map[string]any{}}
	if err := ab.actIDB(context.Background(), MobileDevice{DeviceID: "SIM-1", Platform: "ios", Kind: "simulator"}, MobileCapabilities{}, "/fake/idb", MobileActRequest{
		Action: "type",
		Clear:  true,
	}, &idbClearRes); err != nil || idbClearRes.Method != "idb_clear" {
		t.Fatalf("expected idb_clear, got method=%q err=%v", idbClearRes.Method, err)
	}

	var wdaKeysPayload []string
	wdaClearSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/session" {
			_, _ = w.Write([]byte(`{"sessionId":"s1"}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/wda/keys") {
			var body struct {
				Value []string `json:"value"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			wdaKeysPayload = body.Value
		}
		_, _ = w.Write([]byte(`{"value":null}`))
	}))
	defer wdaClearSrv.Close()
	wdaClearRes := MobileActResult{Action: "type", Detail: map[string]any{}}
	if err := ab.actWDA(context.Background(), physDev, MobileCapabilities{WDAURL: wdaClearSrv.URL}, MobileActRequest{
		Action: "type",
		Clear:  true,
	}, &wdaClearRes); err != nil || wdaClearRes.Method != "wda_clear" || len(wdaKeysPayload) < 16 || wdaKeysPayload[0] != "\b" {
		t.Fatalf("expected wda_clear with backspace sequence, got method=%q len=%d err=%v", wdaClearRes.Method, len(wdaKeysPayload), err)
	}

	// 4. execAndroidTouchClient stdout flood on startup timeout / cancellation does not deadlock or race.
	if FileSystemSupportsPosixScript() {
		fakeADB := filepath.Join(t.TempDir(), "fake-adb.sh")
		script := "#!/bin/sh\nexec yes \"W/art: noisy OEM warning line before READY\"\n"
		if err := os.WriteFile(fakeADB, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		deployRunner := &fakeMobileCmdRunner{
			handler: func(_ []byte, _ string, _ ...string) ([]byte, []byte, error) {
				return []byte("READY\n"), nil, nil
			},
		}
		ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
		defer cancel()
		doneCh := make(chan error, 1)
		go func() {
			_, sErr := startExecAndroidTouchClient(ctx, deployRunner, fakeADB, "SERIAL1")
			doneCh <- sErr
		}()
		select {
		case sErr := <-doneCh:
			if sErr == nil {
				t.Fatal("expected context deadline error from noisy fake adb")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("startExecAndroidTouchClient deadlocked on flooded stdout pipe during Close")
		}
	}
}

func FileSystemSupportsPosixScript() bool {
	_, err := os.Stat("/bin/sh")
	return err == nil
}

func TestEnrichDeveloperPathReadsPathsDAndShims(t *testing.T) {
	if FileSystemSupportsPosixScript() {
		tmp := t.TempDir()
		goBin := filepath.Join(tmp, "custom-go", "bin")
		miseShims := filepath.Join(tmp, ".local", "share", "mise", "shims")
		if err := os.MkdirAll(goBin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(miseShims, 0o755); err != nil {
			t.Fatal(err)
		}
		pathsFile := filepath.Join(tmp, "paths")
		pathsDir := filepath.Join(tmp, "paths.d")
		if err := os.MkdirAll(pathsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pathsFile, []byte("/usr/bin\n/bin\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pathsDir, "go"), []byte(goBin+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		t.Setenv("HOME", tmp)
		extra := readEtcPathsDirs(pathsFile, pathsDir)
		got := enrichDeveloperPathWithDirs("/usr/bin:/bin", extra)
		if !strings.Contains(got, goBin) {
			t.Fatalf("expected paths.d go dir %q in enriched PATH %q", goBin, got)
		}
		if !strings.Contains(got, miseShims) {
			t.Fatalf("expected mise shims dir %q in enriched PATH %q", miseShims, got)
		}
	}
}
