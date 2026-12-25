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
	"runtime"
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
	wb.findADB = func(string) string { return "/fake/adb" }
	wb.findAndroidCLI = func() string { return "" }
	wb.findAndroidEmulator = func() string { return "" }
	firstInsp, err := wb.inspectAndroid(context.Background(), dev, "/fake/adb", "", false, 150)
	if err != nil || firstInsp.NodeCount != 1 {
		t.Fatalf("initial inspect failed: %+v %v", firstInsp, err)
	}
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
	b.storeDeviceListCache("android", MobileListResult{Capabilities: caps, Devices: []MobileDevice{dev}}, time.Now())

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
	b.storeDeviceListCache("android", MobileListResult{Capabilities: wifiCaps, Devices: []MobileDevice{wifiDev}}, time.Now())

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
	wb.storeDeviceListCache("android", MobileListResult{Capabilities: usbCaps, Devices: []MobileDevice{usbDev}}, time.Now())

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
	tb.storeDeviceListCache("android", MobileListResult{Capabilities: usbCaps, Devices: []MobileDevice{usbDev}}, time.Now())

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
	b.storeDeviceListCache("android", MobileListResult{Capabilities: capsWithCLI, Devices: []MobileDevice{dev}}, time.Now())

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
	bNoCLI.storeDeviceListCache("android", MobileListResult{
		Capabilities: MobileCapabilities{ADBPath: "/fake/adb", AndroidTouchAgent: true},
		Devices:      []MobileDevice{dev},
	}, time.Now())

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
	db.storeDeviceListCache("android", MobileListResult{Capabilities: MobileCapabilities{ADBPath: "/fake/adb"}, Devices: devs}, time.Now())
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
	mb.storeDeviceListCache("ios", MobileListResult{Capabilities: MobileCapabilities{}, Devices: []MobileDevice{physDev}}, time.Now())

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

func TestMobileDeviceCachePlatformSplitSlidingTTLAndInvalidation(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	curTime := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var (
		mu              sync.Mutex
		adbDevicesCalls int
		xcrunCalls      int
		xcodeSelCalls   int
		findXcrunCalls  int
		findIDBCalls    int
		androidOnline   = true
		failTapOffline  = false
		failShotOffline = false
		failInspOffline = false
	)
	samplePNG := makeTestPNGBytes(t, 120, 240)
	mirrorWin := cuaWindowInfo{
		WindowID:   9001,
		PID:        777,
		App:        "iPhone Mirroring",
		BundleName: "ScreenContinuity",
		BundleID:   "com.apple.ScreenContinuity",
		Title:      "iPhone Mirroring",
		IsOnScreen: true,
	}
	cuaBridge := &fakeMobileCUABridge{windows: []cuaWindowInfo{mirrorWin}}

	runner := &fakeMobileCmdRunner{
		handler: func(_ []byte, name string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			mu.Lock()
			switch {
			case name == "/fake/adb" && joined == "devices -l":
				adbDevicesCalls++
				online := androidOnline
				mu.Unlock()
				if !online {
					return []byte("List of devices attached\n"), nil, nil
				}
				return []byte("List of devices attached\nR58M123456A            device usb:1-1 product:dm3q model:SM_G991U device:dm3q transport_id:1\n"), nil, nil
			case name == "/fake/xcrun":
				xcrunCalls++
				mu.Unlock()
				if strings.HasPrefix(joined, "simctl list devices") {
					return []byte(`{"devices":{"com.apple.CoreSimulator.SimRuntime.iOS-26-0":[{"udid":"SIM-BOOTED-1","name":"iPhone 17","state":"Booted","isAvailable":true}]}}`), nil, nil
				}
				if strings.HasPrefix(joined, "devicectl list devices") {
					return []byte(`{"result":{"devices":[]}}`), nil, nil
				}
				return []byte("ok\n"), nil, nil
			case strings.HasSuffix(name, "xcode-select"):
				xcodeSelCalls++
				mu.Unlock()
				return []byte("/Applications/Xcode.app/Contents/Developer\n"), nil, nil
			case name == "/fake/adb" && strings.Contains(joined, "input tap"):
				offline := failTapOffline
				mu.Unlock()
				if offline {
					return nil, []byte("error: device 'R58M123456A' not found"), errors.New("exit status 1")
				}
				return []byte("ok\n"), nil, nil
			case name == "/fake/adb" && strings.Contains(joined, "screencap"):
				offline := failShotOffline
				mu.Unlock()
				if offline {
					return nil, []byte("adb: device offline"), errors.New("exit status 1")
				}
				if strings.HasSuffix(joined, "exec-out screencap -p") {
					return samplePNG, nil, nil
				}
				return nil, []byte("unsupported"), errors.New("exit status 1")
			case name == "/fake/adb" && strings.Contains(joined, "uiautomator dump"):
				offline := failInspOffline
				mu.Unlock()
				if offline {
					return nil, []byte("error: device offline"), errors.New("exit status 1")
				}
				return []byte(`<hierarchy><node class="android.widget.Button" text="OK" clickable="true" enabled="true" bounds="[10,10][110,60]"/></hierarchy>`), nil, nil
			default:
				mu.Unlock()
				return []byte("ok\n"), nil, nil
			}
		},
	}

	b := newDefaultMobileBackend(cuaBridge, nil)
	b.runner = runner
	b.now = curTime
	b.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) {
		return nil, errors.New("agent disabled for cache test")
	}
	b.findADB = func(string) string { return "/fake/adb" }
	b.findAndroidCLI = func() string { return "" }
	b.findAndroidEmulator = func() string { return "" }
	b.findXcrun = func() string {
		mu.Lock()
		findXcrunCalls++
		mu.Unlock()
		return "/fake/xcrun"
	}
	b.findIDB = func() string {
		mu.Lock()
		findIDBCalls++
		mu.Unlock()
		return "/fake/idb"
	}

	assertZeroIOSAndSwift := func(step string) {
		t.Helper()
		mu.Lock()
		xc, xsel, fxc, fidb := xcrunCalls, xcodeSelCalls, findXcrunCalls, findIDBCalls
		mu.Unlock()
		cuaBridge.mu.Lock()
		cuaCalls := append([]string(nil), cuaBridge.calls...)
		cuaBridge.mu.Unlock()
		if xc != 0 || xsel != 0 || fxc != 0 || fidb != 0 || len(cuaCalls) != 0 {
			t.Fatalf("%s: expected ZERO iOS/Swift calls, got xcrun=%d xcode-select=%d findXcrun=%d findIDB=%d cua=%v",
				step, xc, xsel, fxc, fidb, cuaCalls)
		}
	}

	// 1. platform="android" never invokes Swift list_windows, xcrun, xcode-select, or idb,
	//    and populates androidCache + deviceCache.
	listed, err := b.ListDevices(context.Background(), MobileListRequest{Platform: "android"})
	if err != nil {
		t.Fatalf("ListDevices(android): %v", err)
	}
	if len(listed.Devices) != 1 || listed.Devices[0].DeviceID != "R58M123456A" {
		t.Fatalf("unexpected android devices: %+v", listed.Devices)
	}
	if adbDevicesCalls != 1 {
		t.Fatalf("expected 1 adb devices call, got %d", adbDevicesCalls)
	}
	assertZeroIOSAndSwift("ListDevices(platform=android)")

	// 2. Repeated platform="android" calls (with or without device_id) hit cache (0% miss, 0 Swift/xcrun).
	tx, ty := 100.0, 200.0
	for i := 0; i < 3; i++ {
		if _, err := b.Act(context.Background(), MobileActRequest{
			Action:   "tap",
			Platform: "android",
			X:        &tx,
			Y:        &ty,
		}); err != nil {
			t.Fatalf("cached platform=android tap #%d failed: %v", i, err)
		}
	}
	if _, err := b.Act(context.Background(), MobileActRequest{
		Action:   "tap",
		DeviceID: "R58M123456A",
		Platform: "android",
		X:        &tx,
		Y:        &ty,
	}); err != nil {
		t.Fatalf("cached device_id+platform tap failed: %v", err)
	}
	if adbDevicesCalls != 1 {
		t.Fatalf("expected platform=android calls to hit cache (adb devices=1), got %d", adbDevicesCalls)
	}
	assertZeroIOSAndSwift("cached platform=android acts")

	// 3. Sliding 60s TTL on device_id -> MobileDevice renews on successful use:
	//    +40s (hit, renews) -> +40s (80s total > 60s, STILL hit!) -> +61s idle (expires -> Android-only refresh!).
	advance(40 * time.Second)
	if _, err := b.Act(context.Background(), MobileActRequest{
		Action:   "tap",
		DeviceID: "R58M123456A", // platform intentionally omitted
		X:        &tx,
		Y:        &ty,
	}); err != nil {
		t.Fatalf("tap at +40s failed: %v", err)
	}
	if adbDevicesCalls != 1 {
		t.Fatalf("expected cache hit at +40s, got adbDevicesCalls=%d", adbDevicesCalls)
	}

	advance(40 * time.Second) // 80s since initial list, 40s since last successful use
	if _, err := b.Act(context.Background(), MobileActRequest{
		Action:   "tap",
		DeviceID: "R58M123456A",
		X:        &tx,
		Y:        &ty,
	}); err != nil {
		t.Fatalf("tap at +80s (40s since last use) failed: %v", err)
	}
	if adbDevicesCalls != 1 {
		t.Fatalf("expected sliding TTL hit at +80s, got adbDevicesCalls=%d", adbDevicesCalls)
	}
	assertZeroIOSAndSwift("sliding TTL hits")

	// Expire sliding TTL with 61s of inactivity; known Android device_id must refresh Android ONLY (no xcrun).
	advance(61 * time.Second)
	if _, err := b.Act(context.Background(), MobileActRequest{
		Action:   "tap",
		DeviceID: "R58M123456A", // platform intentionally omitted
		X:        &tx,
		Y:        &ty,
	}); err != nil {
		t.Fatalf("tap after 61s idle expiry failed: %v", err)
	}
	if adbDevicesCalls != 2 {
		t.Fatalf("expected Android refresh after 61s idle (adbDevicesCalls=2), got %d", adbDevicesCalls)
	}
	assertZeroIOSAndSwift("expired known Android device_id refresh")

	// 4. Non-offline error (missing UI ref) must NOT invalidate device cache.
	if _, err := b.Act(context.Background(), MobileActRequest{
		Action:   "tap",
		DeviceID: "R58M123456A",
		Ref:      "e999",
	}); err == nil {
		t.Fatal("expected error for unknown ref e999")
	}
	if _, err := b.Act(context.Background(), MobileActRequest{
		Action:   "tap",
		DeviceID: "R58M123456A",
		X:        &tx,
		Y:        &ty,
	}); err != nil {
		t.Fatalf("tap after ref error failed: %v", err)
	}
	if adbDevicesCalls != 2 {
		t.Fatalf("missing ref error must NOT invalidate cache (adbDevicesCalls=2), got %d", adbDevicesCalls)
	}

	// 5. Offline/not-found errors on Act / Screenshot / Inspect invalidate Android cache and
	//    next resolve refreshes Android ONLY (zero xcrun/Swift).
	mu.Lock()
	failTapOffline = true
	mu.Unlock()
	if _, err := b.Act(context.Background(), MobileActRequest{
		Action:   "tap",
		DeviceID: "R58M123456A",
		X:        &tx,
		Y:        &ty,
	}); err == nil {
		t.Fatal("expected offline error on tap")
	}
	mu.Lock()
	failTapOffline = false
	mu.Unlock()
	if _, err := b.Act(context.Background(), MobileActRequest{
		Action:   "tap",
		DeviceID: "R58M123456A",
		X:        &tx,
		Y:        &ty,
	}); err != nil {
		t.Fatalf("tap after recovery failed: %v", err)
	}
	if adbDevicesCalls != 3 {
		t.Fatalf("expected offline tap error to invalidate cache and re-probe Android (adbDevicesCalls=3), got %d", adbDevicesCalls)
	}
	assertZeroIOSAndSwift("offline tap invalidation re-probe")

	// Screenshot offline invalidation
	mu.Lock()
	failShotOffline = true
	mu.Unlock()
	if _, err := b.Screenshot(context.Background(), MobileScreenshotRequest{DeviceID: "R58M123456A"}); err == nil {
		t.Fatal("expected offline error on screenshot")
	}
	mu.Lock()
	failShotOffline = false
	mu.Unlock()
	if _, err := b.Screenshot(context.Background(), MobileScreenshotRequest{DeviceID: "R58M123456A"}); err != nil {
		t.Fatalf("screenshot after recovery failed: %v", err)
	}
	if adbDevicesCalls != 4 {
		t.Fatalf("expected offline screenshot error to invalidate cache (adbDevicesCalls=4), got %d", adbDevicesCalls)
	}
	assertZeroIOSAndSwift("offline screenshot invalidation re-probe")

	// Inspect offline invalidation
	mu.Lock()
	failInspOffline = true
	mu.Unlock()
	if _, err := b.Inspect(context.Background(), MobileInspectRequest{DeviceID: "R58M123456A"}); err == nil {
		t.Fatal("expected offline error on inspect")
	}
	mu.Lock()
	failInspOffline = false
	mu.Unlock()
	if _, err := b.Inspect(context.Background(), MobileInspectRequest{DeviceID: "R58M123456A"}); err != nil {
		t.Fatalf("inspect after recovery failed: %v", err)
	}
	if adbDevicesCalls != 5 {
		t.Fatalf("expected offline inspect error to invalidate cache (adbDevicesCalls=5), got %d", adbDevicesCalls)
	}
	assertZeroIOSAndSwift("offline inspect invalidation re-probe")

	// 6. Platform split independence: platform="ios" probes iOS/Swift (on darwin) without touching Android cache,
	//    and explicit ListDevices(platform="android") evicts disappeared Android devices without touching iOS cache.
	iosListed, err := b.ListDevices(context.Background(), MobileListRequest{Platform: "ios"})
	if err != nil {
		t.Fatalf("ListDevices(ios): %v", err)
	}
	if len(iosListed.Devices) != 1 || iosListed.Devices[0].DeviceID != "SIM-BOOTED-1" {
		t.Fatalf("unexpected ios devices: %+v", iosListed.Devices)
	}
	if adbDevicesCalls != 5 {
		t.Fatalf("ListDevices(ios) must not call adb devices (want 5, got %d)", adbDevicesCalls)
	}
	if xcrunCalls == 0 {
		t.Fatal("ListDevices(ios) should invoke xcrun")
	}
	if runtime.GOOS == "darwin" {
		cuaBridge.mu.Lock()
		gotListWin := len(cuaBridge.calls) > 0 && cuaBridge.calls[0] == "list_windows"
		cuaBridge.mu.Unlock()
		if !gotListWin {
			t.Fatal("ListDevices(ios) on darwin should probe ScreenContinuity via list_windows")
		}
	}

	// Disconnect Android and run explicit mobile_list_devices(platform="android") refresh.
	mu.Lock()
	androidOnline = false
	xcrunBeforeAndroidRefresh := xcrunCalls
	mu.Unlock()
	refreshed, err := b.ListDevices(context.Background(), MobileListRequest{Platform: "android"})
	if err != nil {
		t.Fatalf("ListDevices(android) after disconnect: %v", err)
	}
	if len(refreshed.Devices) != 0 {
		t.Fatalf("expected 0 android devices after disconnect, got %+v", refreshed.Devices)
	}
	if xcrunCalls != xcrunBeforeAndroidRefresh {
		t.Fatal("explicit android refresh must not touch xcrun")
	}
	// Android device must be evicted from deviceCache while iOS simulator stays cached!
	if _, _, ok := b.resolveDeviceFromCache("R58M123456A", "", curTime()); ok {
		t.Fatal("expected disconnected Android device evicted from cache by explicit ListDevices")
	}
	if dev, _, ok := b.resolveDeviceFromCache("SIM-BOOTED-1", "", curTime()); !ok || dev.DeviceID != "SIM-BOOTED-1" {
		t.Fatalf("expected iOS device to remain cached independently of Android refresh, got ok=%v dev=%+v", ok, dev)
	}

	// 7. isMobileDeviceOfflineError accuracy (true positives vs false positives).
	for _, errText := range []string{
		"adb shell input tap failed: exit status 1 (error: device 'R58M123' not found)",
		"adb screencap failed: exit status 1 (adb: device offline)",
		"adb uiautomator dump failed: exit status 1 (error: no devices/emulators found)",
		"adb shell input tap failed: exit status 1 (error: device unauthorized.)",
		"adb screencap failed: exit status 1 (error: closed)",
		"xcrun simctl io SIM-1 screenshot failed: exit status 149 (Unable to lookup in current state: Shutdown)",
		"simctl launch SIM-1 com.app failed: exit status 149 (Invalid device: SIM-1)",
		"xcrun devicectl screenshot failed: exit status 1 (The device could not be found)",
		"xcrun devicectl launch failed: exit status 1 (Unable to find device PHYS-1)",
	} {
		if !isMobileDeviceOfflineError(errors.New(errText)) {
			t.Fatalf("expected isMobileDeviceOfflineError=true for %q", errText)
		}
	}
	for _, err := range []error{
		nil,
		context.Canceled,
		context.DeadlineExceeded,
		errors.New(`mobile ref "e9" not found for device emulator-5554; call mobile_inspect first`),
		errors.New("SecurityException: Injecting to another application requires INJECT_EVENTS permission"),
		errors.New(`timed out waiting for "LoadedToast" to be present after 5000ms`),
	} {
		if isMobileDeviceOfflineError(err) {
			t.Fatalf("expected isMobileDeviceOfflineError=false for %v", err)
		}
	}
}

func TestMobileActPostActionWaitMs(t *testing.T) {
	samplePNG := makeTestPNGBytes(t, 120, 240)
	dev := MobileDevice{DeviceID: "WAITDEV1", Platform: "android", Kind: "physical", Name: "Pixel", State: "connected", Backend: "adb"}
	caps := MobileCapabilities{ADBPath: "/fake/adb"}

	var failTap bool
	runner := &fakeMobileCmdRunner{
		handler: func(_ []byte, _ string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "input tap"):
				if failTap {
					return nil, []byte("tap error"), errors.New("exit status 1")
				}
				return []byte("ok\n"), nil, nil
			case strings.HasSuffix(joined, "exec-out screencap -p"):
				return samplePNG, nil, nil
			case strings.Contains(joined, "uiautomator dump"):
				return []byte(`<hierarchy><node class="android.widget.Button" text="Go" clickable="true" enabled="true" bounds="[10,10][110,60]"/></hierarchy>`), nil, nil
			default:
				return []byte("ok\n"), nil, nil
			}
		},
	}

	// 1. Real wall-clock sleep: tap with wait_ms=80 (NO inspect_after, NO screenshot_after)
	//    actually sleeps and reports detail.waited_ms=80.
	bReal := newDefaultMobileBackend(nil, nil)
	bReal.runner = runner
	bReal.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) {
		return nil, errors.New("agent disabled")
	}
	bReal.storeDeviceListCache("android", MobileListResult{Capabilities: caps, Devices: []MobileDevice{dev}}, time.Now())

	tx, ty := 50.0, 60.0
	started := time.Now()
	tapRes, err := bReal.Act(context.Background(), MobileActRequest{
		Action:   "tap",
		DeviceID: dev.DeviceID,
		Platform: "android",
		X:        &tx,
		Y:        &ty,
		WaitMs:   80,
	})
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("tap with wait_ms=80 failed: %v", err)
	}
	if elapsed < 65*time.Millisecond {
		t.Fatalf("expected tap(wait_ms=80) to actually sleep >= 65ms, returned in %v", elapsed)
	}
	if tapRes.Detail["waited_ms"] != 80 {
		t.Fatalf("expected detail.waited_ms=80, got %+v", tapRes.Detail)
	}

	// 2. Context cancellation interrupts post-action wait_ms promptly.
	cancelCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	cancelStart := time.Now()
	_, err = bReal.Act(cancelCtx, MobileActRequest{
		Action:   "tap",
		DeviceID: dev.DeviceID,
		Platform: "android",
		X:        &tx,
		Y:        &ty,
		WaitMs:   5000,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded when cancelled during wait_ms, got %v", err)
	}
	if time.Since(cancelStart) > 500*time.Millisecond {
		t.Fatalf("post-action wait_ms did not abort promptly on ctx.Done(): took %v", time.Since(cancelStart))
	}

	// 3. Deterministic duration checks with spy sleepFn (clamp up to 10000ms, default 80ms/200ms settle,
	//    single sleep with screenshot_after, no double sleep on action="wait", no sleep on error).
	var slept []time.Duration
	b := newDefaultMobileBackend(nil, nil)
	b.runner = runner
	b.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) {
		return nil, errors.New("agent disabled")
	}
	b.sleepFn = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}
	b.storeDeviceListCache("android", MobileListResult{Capabilities: caps, Devices: []MobileDevice{dev}}, time.Now())

	// 3a. wait_ms=4500 (above old 3000ms clamp) is honored in full and reported as waited_ms=4500.
	slept = nil
	res4500, err := b.Act(context.Background(), MobileActRequest{
		Action:   "tap",
		DeviceID: dev.DeviceID,
		X:        &tx,
		Y:        &ty,
		WaitMs:   4500,
	})
	if err != nil {
		t.Fatalf("tap(wait_ms=4500) failed: %v", err)
	}
	if len(slept) != 1 || slept[0] != 4500*time.Millisecond || res4500.Detail["waited_ms"] != 4500 {
		t.Fatalf("expected single 4500ms sleep + waited_ms=4500, got slept=%v detail=%+v", slept, res4500.Detail)
	}

	// 3b. wait_ms=25000 clamps to 10000ms and reports waited_ms=10000.
	slept = nil
	resClamp, err := b.Act(context.Background(), MobileActRequest{
		Action:   "tap",
		DeviceID: dev.DeviceID,
		X:        &tx,
		Y:        &ty,
		WaitMs:   25000,
	})
	if err != nil {
		t.Fatalf("tap(wait_ms=25000) failed: %v", err)
	}
	if len(slept) != 1 || slept[0] != 10000*time.Millisecond || resClamp.Detail["waited_ms"] != 10000 {
		t.Fatalf("expected clamped 10000ms sleep + waited_ms=10000, got slept=%v detail=%+v", slept, resClamp.Detail)
	}

	// 3c. wait_ms=250 with screenshot_after=true sleeps ONCE for 250ms (no extra 200ms settle).
	slept = nil
	resShotWait, err := b.Act(context.Background(), MobileActRequest{
		Action:          "tap",
		DeviceID:        dev.DeviceID,
		X:               &tx,
		Y:               &ty,
		WaitMs:          250,
		ScreenshotAfter: true,
	})
	if err != nil {
		t.Fatalf("tap(wait_ms=250, screenshot_after=true) failed: %v", err)
	}
	if len(slept) != 1 || slept[0] != 250*time.Millisecond || resShotWait.Detail["waited_ms"] != 250 || resShotWait.Screenshot == nil {
		t.Fatalf("expected single 250ms sleep + waited_ms=250 + screenshot, got slept=%v detail=%+v shot=%v", slept, resShotWait.Detail, resShotWait.Screenshot != nil)
	}

	// 3d. wait_ms=0 without inspect_after/screenshot_after does NOT sleep.
	slept = nil
	resNoWait, err := b.Act(context.Background(), MobileActRequest{
		Action:   "tap",
		DeviceID: dev.DeviceID,
		X:        &tx,
		Y:        &ty,
	})
	if err != nil {
		t.Fatalf("tap(wait_ms=0) failed: %v", err)
	}
	if len(slept) != 0 {
		t.Fatalf("expected 0 sleeps when wait_ms<=0 and no post-capture, got %v", slept)
	}
	if _, hasWaited := resNoWait.Detail["waited_ms"]; hasWaited {
		t.Fatalf("unexpected waited_ms when wait_ms=0: %+v", resNoWait.Detail)
	}

	// 3e. Default settle delay preserved ONLY when wait_ms <= 0 and inspect_after/screenshot_after:
	//     200ms for tap, 80ms for touch_down / touch_move.
	slept = nil
	if _, err := b.Act(context.Background(), MobileActRequest{
		Action:          "tap",
		DeviceID:        dev.DeviceID,
		X:               &tx,
		Y:               &ty,
		ScreenshotAfter: true,
	}); err != nil {
		t.Fatalf("tap(screenshot_after=true) failed: %v", err)
	}
	if len(slept) != 1 || slept[0] != 200*time.Millisecond {
		t.Fatalf("expected default 200ms settle for tap + screenshot_after, got %v", slept)
	}

	slept = nil
	if _, err := b.Act(context.Background(), MobileActRequest{
		Action:          "touch_down",
		DeviceID:        dev.DeviceID,
		X:               &tx,
		Y:               &ty,
		ScreenshotAfter: true,
	}); err != nil {
		t.Fatalf("touch_down(screenshot_after=true) failed: %v", err)
	}
	if len(slept) != 1 || slept[0] != 80*time.Millisecond {
		t.Fatalf("expected default 80ms settle for touch_down + screenshot_after, got %v", slept)
	}

	slept = nil
	if _, err := b.Act(context.Background(), MobileActRequest{
		Action:       "touch_move",
		DeviceID:     dev.DeviceID,
		X:            &tx,
		Y:            &ty,
		InspectAfter: true,
	}); err != nil {
		t.Fatalf("touch_move(inspect_after=true) failed: %v", err)
	}
	if len(slept) != 1 || slept[0] != 80*time.Millisecond {
		t.Fatalf("expected default 80ms settle for touch_move + inspect_after, got %v", slept)
	}

	// 3f. action="wait" with wait_ms=300 and screenshot_after=true sleeps ONCE (no double sleep).
	slept = nil
	waitShotRes, err := b.Act(context.Background(), MobileActRequest{
		Action:          "wait",
		DeviceID:        dev.DeviceID,
		WaitMs:          300,
		ScreenshotAfter: true,
	})
	if err != nil {
		t.Fatalf("wait(wait_ms=300, screenshot_after=true) failed: %v", err)
	}
	if len(slept) != 1 || slept[0] != 300*time.Millisecond || waitShotRes.Detail["waited_ms"] != 300 || waitShotRes.Screenshot == nil {
		t.Fatalf("expected single 300ms sleep for action=wait + screenshot_after, got slept=%v detail=%+v", slept, waitShotRes.Detail)
	}

	// 3g. Failed action with wait_ms does NOT sleep.
	slept = nil
	failTap = true
	if _, err := b.Act(context.Background(), MobileActRequest{
		Action:   "tap",
		DeviceID: dev.DeviceID,
		X:        &tx,
		Y:        &ty,
		WaitMs:   5000,
	}); err == nil {
		t.Fatal("expected tap error when failTap=true")
	}
	failTap = false
	if len(slept) != 0 {
		t.Fatalf("expected 0 sleeps when action fails, got %v", slept)
	}
}

// fakeOCRCUA implements CUABackend for host OCR (op="ocr_image") tests.
type fakeOCRCUA struct {
	mu      sync.Mutex
	calls   []map[string]any
	sizes   [][2]int
	respond func(call, w, h int) map[string]any
	err     error
}

func (f *fakeOCRCUA) Call(_ context.Context, op string, params map[string]any) (json.RawMessage, error) {
	if op != "ocr_image" {
		return []byte(`{}`), nil
	}
	w, h := 0, 0
	if s, ok := params["image_base64"].(string); ok {
		if raw, err := base64.StdEncoding.DecodeString(s); err == nil {
			if cfg, _, err := image.DecodeConfig(bytes.NewReader(raw)); err == nil {
				w, h = cfg.Width, cfg.Height
			}
		}
	}
	f.mu.Lock()
	idx := len(f.calls)
	f.calls = append(f.calls, params)
	f.sizes = append(f.sizes, [2]int{w, h})
	respond, ferr := f.respond, f.err
	f.mu.Unlock()
	if ferr != nil {
		return nil, ferr
	}
	b, _ := json.Marshal(respond(idx, w, h))
	return b, nil
}

func (f *fakeOCRCUA) Close() error { return nil }

func (f *fakeOCRCUA) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func ocrItem(text string, conf float64, x, y, w, h float64) map[string]any {
	return map[string]any{"text": text, "confidence": conf, "box": []float64{x, y, w, h}}
}

func solidRawFrame(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = 240, 240, 240, 255
	}
	return makeRawAndroidScreencapFromRGBA(img)
}

func newOCRTestBackend(t *testing.T, cua CUABackend) (*defaultMobileBackend, MobileDevice, *fakeAndroidTouchAgent) {
	t.Helper()
	frame := solidRawFrame(400, 800)
	runner := &fakeMobileCmdRunner{
		handler: func(_ []byte, _ string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.HasSuffix(joined, "exec-out screencap"):
				return frame, nil, nil
			case strings.Contains(joined, "uiautomator dump"):
				return []byte(`<hierarchy><node class="android.webkit.WebView" bounds="[0,0][400,800]" clickable="false" enabled="true"/></hierarchy>`), nil, nil
			default:
				return []byte("ok\n"), nil, nil
			}
		},
	}
	agent := &fakeAndroidTouchAgent{w: 400, h: 800}
	b := newDefaultMobileBackend(cua, nil)
	b.runner = runner
	b.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) { return agent, nil }
	b.sleepFn = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	dev := MobileDevice{DeviceID: "OCRPHONE1", Platform: "android", Kind: "physical", Name: "Pixel", State: "connected", Backend: "adb"}
	b.storeDeviceListCache("android", MobileListResult{Capabilities: MobileCapabilities{ADBPath: "/fake/adb", AndroidTouchAgent: true}, Devices: []MobileDevice{dev}}, time.Now())
	return b, dev, agent
}

func TestMobileHostOCRScreenshotInspectTapAndWait(t *testing.T) {
	cjk := "\u6237\u578b\u8bc4\u6d4b" // OCR target text (unicode-escaped; no CJK literals in internal/)
	cua := &fakeOCRCUA{respond: func(_, w, h int) map[string]any {
		return map[string]any{"engine": "apple_vision", "width": w, "height": h, "items": []map[string]any{
			ocrItem("Settings", 0.97, 20, 100, 120, 40),
			ocrItem(cjk, 0.93, 200, 300, 100, 30),
			ocrItem("  ", 0.5, 0, 0, 10, 10), // blank text is dropped
		}}
	}}
	b, dev, agent := newOCRTestBackend(t, cua)
	ctx := context.Background()

	// 1. mobile_screenshot(ocr=true) returns t1..tN in reading order with device + image boxes, default languages.
	shot, err := b.Screenshot(ctx, MobileScreenshotRequest{DeviceID: dev.DeviceID, OCR: true, MaxDim: 400})
	if err != nil {
		t.Fatalf("Screenshot(ocr=true): %v", err)
	}
	if shot.OCREngine != "apple_vision" || shot.OCRError != "" || len(shot.OCRElements) != 2 {
		t.Fatalf("unexpected OCR result: engine=%q err=%q elems=%+v", shot.OCREngine, shot.OCRError, shot.OCRElements)
	}
	t1, t2 := shot.OCRElements[0], shot.OCRElements[1]
	if t1.Ref != "t1" || t1.Text != "Settings" || t1.X != 80 || t1.Y != 120 || t1.Box != [4]float64{20, 100, 120, 40} {
		t.Fatalf("unexpected t1: %+v", t1)
	}
	if t2.Ref != "t2" || t2.Text != cjk || t2.ImageX != 125 || t2.ImageY != 157.5 {
		t.Fatalf("unexpected t2 (scale 2 image coords expected): %+v", t2)
	}
	if sz := cua.sizes[0]; sz != [2]int{400, 800} {
		t.Fatalf("OCR must run on the full-resolution clean frame, sent %v", sz)
	}
	if langs, _ := cua.calls[0]["languages"].([]string); len(langs) != 2 || langs[0] != "zh-Hans" || langs[1] != "en-US" || cua.calls[0]["fast"] != false {
		t.Fatalf("unexpected OCR params: %+v", cua.calls[0])
	}

	// t2 ref is registered for mobile_act(ref="t2") and coexists with other refs.
	tapRef, err := b.Act(ctx, MobileActRequest{Action: "tap", DeviceID: dev.DeviceID, Ref: "t2"})
	if err != nil || tapRef.Detail["x"] != 250 || tapRef.Detail["y"] != 315 {
		t.Fatalf("tap(ref=t2) failed: %+v err=%v", tapRef.Detail, err)
	}

	// 2. Region-restricted OCR crops the frame and offsets boxes back into device pixels; custom languages.
	regionShot, err := b.Screenshot(ctx, MobileScreenshotRequest{
		DeviceID:     dev.DeviceID,
		OCR:          true,
		OCRLanguages: []string{"en-US"},
		Region:       &MobileRegion{X: 100, Y: 50, Width: 200, Height: 100},
	})
	if err != nil {
		t.Fatalf("region OCR screenshot: %v", err)
	}
	if sz := cua.sizes[len(cua.sizes)-1]; sz != [2]int{200, 100} {
		t.Fatalf("region OCR must send the 200x100 crop, sent %v", sz)
	}
	if regionShot.OCRElements[0].Box[0] != 120 || regionShot.OCRElements[0].Box[1] != 150 {
		t.Fatalf("region OCR boxes must be offset by region origin: %+v", regionShot.OCRElements[0])
	}
	if langs, _ := cua.calls[len(cua.calls)-1]["languages"].([]string); len(langs) != 1 || langs[0] != "en-US" {
		t.Fatalf("custom OCR languages not forwarded: %+v", cua.calls[len(cua.calls)-1]["languages"])
	}

	// 3. tap(ocr_text=...) locates text (case/whitespace-insensitive) and taps its center.
	agent.mu.Lock()
	agent.cmds = nil
	agent.mu.Unlock()
	tapOCR, err := b.Act(ctx, MobileActRequest{Action: "tap", DeviceID: dev.DeviceID, OCRText: " settings "})
	if err != nil {
		t.Fatalf("tap(ocr_text) failed: %v", err)
	}
	match, _ := tapOCR.Detail["ocr_match"].(map[string]any)
	if tapOCR.Detail["x"] != 80 || tapOCR.Detail["y"] != 120 || match["text"] != "Settings" {
		t.Fatalf("unexpected tap(ocr_text) detail: %+v", tapOCR.Detail)
	}
	agent.mu.Lock()
	gotTap := strings.Join(agent.cmds, "\n")
	agent.mu.Unlock()
	if !strings.Contains(gotTap, "TAP 80.0 120.0") {
		t.Fatalf("expected agent TAP at OCR center, got %q", gotTap)
	}
	if tapCJK, err := b.Act(ctx, MobileActRequest{Action: "tap", DeviceID: dev.DeviceID, OCRText: "\u6237\u578b"}); err != nil || tapCJK.Detail["x"] != 250 {
		t.Fatalf("tap(ocr_text=CJK substring) failed: %+v err=%v", tapCJK.Detail, err)
	}

	// type(ocr_text) taps the recognized field first, then types.
	agent.mu.Lock()
	agent.cmds = nil
	agent.mu.Unlock()
	typeOCR, err := b.Act(ctx, MobileActRequest{Action: "type", DeviceID: dev.DeviceID, OCRText: "Settings", Text: "abc"})
	if err != nil || typeOCR.Detail["focus_tap"] == nil {
		t.Fatalf("type(ocr_text) failed: %+v err=%v", typeOCR.Detail, err)
	}
	agent.mu.Lock()
	typeCmds := append([]string(nil), agent.cmds...)
	agent.mu.Unlock()
	if len(typeCmds) < 2 || !strings.HasPrefix(typeCmds[0], "TAP 80.0 120.0") || !strings.HasPrefix(typeCmds[len(typeCmds)-1], "TYPE_B64 ") {
		t.Fatalf("expected focus TAP then TYPE_B64, got %v", typeCmds)
	}

	// Not found / invalid combinations produce actionable errors.
	if _, err := b.Act(ctx, MobileActRequest{Action: "tap", DeviceID: dev.DeviceID, OCRText: "Nonexistent"}); err == nil || !strings.Contains(err.Error(), "not found") || !strings.Contains(err.Error(), "Settings") {
		t.Fatalf("expected ocr_text not-found error listing recognized texts, got %v", err)
	}
	if _, err := b.Act(ctx, MobileActRequest{Action: "tap", DeviceID: dev.DeviceID, OCRText: "Settings", Ref: "e1"}); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("expected ocr_text+ref conflict error, got %v", err)
	}
	if _, err := b.Act(ctx, MobileActRequest{Action: "swipe", DeviceID: dev.DeviceID, OCRText: "Settings"}); err == nil || !strings.Contains(err.Error(), "only supported") {
		t.Fatalf("expected ocr_text unsupported-action error, got %v", err)
	}

	// 4. mobile_inspect(ocr_fallback=true) on a sparse tree returns ocr_elements + t refs.
	insp, err := b.Inspect(ctx, MobileInspectRequest{DeviceID: dev.DeviceID, OCRFallback: true})
	if err != nil {
		t.Fatalf("Inspect(ocr_fallback): %v", err)
	}
	if len(insp.OCRElements) != 2 || insp.OCREngine != "apple_vision" || !strings.Contains(insp.Hint, "ocr_elements") {
		t.Fatalf("expected OCR fallback elements on sparse tree, got %+v hint=%q", insp.OCRElements, insp.Hint)
	}
	if _, ok := b.lookupMobileRef(dev.DeviceID, "t1"); !ok {
		t.Fatal("ocr_fallback must register t1 ref")
	}
	before := cua.callCount()
	if _, err := b.Inspect(ctx, MobileInspectRequest{DeviceID: dev.DeviceID}); err != nil || cua.callCount() != before {
		t.Fatalf("OCR must not run without ocr_fallback (calls %d -> %d, err=%v)", before, cua.callCount(), err)
	}

	// 5. wait(wait_for_ocr) polls until text appears, then reuses the final frame for screenshot_after.
	seq := 0
	cua.mu.Lock()
	cua.respond = func(_, w, h int) map[string]any {
		seq++
		items := []map[string]any{ocrItem("Loading", 0.9, 10, 10, 80, 20)}
		if seq >= 3 {
			items = append(items, ocrItem("Loaded OK", 0.95, 50, 400, 150, 30))
		}
		return map[string]any{"engine": "apple_vision", "width": w, "height": h, "items": items}
	}
	cua.mu.Unlock()
	waitRes, err := b.Act(ctx, MobileActRequest{Action: "wait", DeviceID: dev.DeviceID, WaitForOCR: "loaded", TimeoutMs: 5000, ScreenshotAfter: true})
	if err != nil || waitRes.Method != "wait_ocr" || waitRes.Detail["frames"] != 3 || waitRes.Screenshot == nil {
		t.Fatalf("wait_for_ocr failed: method=%q detail=%+v shot=%v err=%v", waitRes.Method, waitRes.Detail, waitRes.Screenshot != nil, err)
	}
	if entry, ok := b.lookupMobileRef(dev.DeviceID, "t2"); !ok || entry.CenterX != 125 {
		t.Fatalf("wait_for_ocr must register final-frame t refs, got ok=%v entry=%+v", ok, entry)
	}
	goneRes, err := b.Act(ctx, MobileActRequest{Action: "wait", DeviceID: dev.DeviceID, WaitForOCR: "Spinner", WaitUntil: "gone", TimeoutMs: 1000})
	if err != nil || goneRes.Method != "wait_ocr" {
		t.Fatalf("wait_for_ocr gone failed: %+v err=%v", goneRes, err)
	}
	if _, err := b.Act(ctx, MobileActRequest{Action: "wait", DeviceID: dev.DeviceID, WaitForOCR: "x", WaitFor: "stable"}); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected mutually exclusive wait modes error, got %v", err)
	}
	if _, err := b.Act(ctx, MobileActRequest{Action: "tap", DeviceID: dev.DeviceID, WaitForOCR: "x"}); err == nil {
		t.Fatal("wait_for_ocr on non-wait action must error")
	}

	// wait_for_ocr times out with recognized-text summary; OCR failures abort after 3 consecutive errors.
	if _, err := b.Act(ctx, MobileActRequest{Action: "wait", DeviceID: dev.DeviceID, WaitForOCR: "Never", TimeoutMs: 200, PollMs: 50}); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected wait_for_ocr timeout, got %v", err)
	}
	cua.mu.Lock()
	cua.err = errors.New("vision unavailable")
	cua.mu.Unlock()
	if _, err := b.Act(ctx, MobileActRequest{Action: "wait", DeviceID: dev.DeviceID, WaitForOCR: "x", TimeoutMs: 30000}); err == nil || !strings.Contains(err.Error(), "3 consecutive") {
		t.Fatalf("expected fail-fast after consecutive OCR failures, got %v", err)
	}
	// OCR errors never fail mobile_screenshot; they are reported via ocr_error.
	if errShot, err := b.Screenshot(ctx, MobileScreenshotRequest{DeviceID: dev.DeviceID, OCR: true}); err != nil || !strings.Contains(errShot.OCRError, "vision unavailable") || errShot.ImageBase64 == "" {
		t.Fatalf("expected screenshot with ocr_error, got err=%v ocr_error=%q", err, errShot.OCRError)
	}

	// 6. Without a desktop helper, OCR features report a clear unavailability error.
	nb, ndev, _ := newOCRTestBackend(t, nil)
	if s, err := nb.Screenshot(ctx, MobileScreenshotRequest{DeviceID: ndev.DeviceID, OCR: true}); err != nil || !strings.Contains(s.OCRError, "ocr_image") {
		t.Fatalf("expected ocr_error without helper, got err=%v ocr_error=%q", err, s.OCRError)
	}
	if _, err := nb.Act(ctx, MobileActRequest{Action: "tap", DeviceID: ndev.DeviceID, OCRText: "x"}); err == nil || !strings.Contains(err.Error(), "ocr_image") {
		t.Fatalf("expected tap(ocr_text) unavailability error, got %v", err)
	}
}

func TestMobileHostOCRScalesHelperCoordinates(t *testing.T) {
	// Helper reporting boxes on a half-size coordinate system must be scaled back to device pixels.
	cua := &fakeOCRCUA{respond: func(_, w, h int) map[string]any {
		return map[string]any{"engine": "apple_vision", "width": w / 2, "height": h / 2, "items": []map[string]any{
			ocrItem("OK", 0.99, 10, 20, 30, 10),
		}}
	}}
	b, _, _ := newOCRTestBackend(t, cua)
	img := image.NewRGBA(image.Rect(0, 0, 400, 800))
	elems, engine, err := b.runHostOCR(context.Background(), img, nil, nil)
	if err != nil || engine != "apple_vision" || len(elems) != 1 {
		t.Fatalf("runHostOCR: elems=%+v engine=%q err=%v", elems, engine, err)
	}
	if elems[0].Box != [4]float64{20, 40, 60, 20} || elems[0].X != 50 || elems[0].Y != 50 {
		t.Fatalf("expected 2x scaled box, got %+v", elems[0])
	}
}

func TestMobileSparseCanvasDetectionAndUIAutomatorFallback(t *testing.T) {
	// 1. Android CLI layout: anonymous filler boxes (no class/role/text/interactions) are dropped.
	layout := []byte(`{"windows":[{"package":"com.tencent.mm","nodes":[
		{"bounds":"[0,0][1080,200]"},{"bounds":"[0,200][1080,400]"},{"bounds":"[0,400][1080,600]"},
		{"bounds":"[0,600][1080,800]"},{"bounds":"[0,800][1080,1000]"}
	]}]}`)
	nodes, pkg, _, _, _, err := parseAndroidCLILayoutJSON(layout, "", false, 150)
	if err != nil || len(nodes) != 0 || pkg != "com.tencent.mm" {
		t.Fatalf("expected filler nodes dropped, got nodes=%+v pkg=%q err=%v", nodes, pkg, err)
	}

	// 2. isSparseCanvasNodes decides on meaningful nodes.
	for _, tc := range []struct {
		name  string
		nodes []MobileNode
		want  bool
	}{
		{"empty", nil, true},
		{"single webview", []MobileNode{{Role: "WebView"}}, true},
		{"unlabeled buttons", []MobileNode{{Role: "Button"}, {Role: "ImageView"}}, true},
		{"two labeled controls", []MobileNode{{Role: "Button", Text: "Submit"}, {Role: "EditText", Editable: true}}, false},
		{"two labels drowned in filler", []MobileNode{{Text: "A"}, {Text: "B"}, {Role: "ImageView"}, {Role: "ImageView"}, {Role: "ImageView"}}, true},
		{"rich tree", []MobileNode{{Text: "A"}, {Text: "B"}, {Text: "C"}, {Role: "ImageView"}, {Role: "ImageView"}}, false},
		{"id-only clickable icons", []MobileNode{{ResourceID: "a:id/x", Clickable: true}, {ResourceID: "a:id/y", Clickable: true}, {ResourceID: "a:id/z", Clickable: true}}, false},
	} {
		if got := isSparseCanvasNodes(tc.nodes); got != tc.want {
			t.Fatalf("isSparseCanvasNodes(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	// 3. Sparse android-cli layout falls back to a richer uiautomator tree (one snapshot recorded).
	richXML := []byte(`<hierarchy>
		<node class="android.widget.TextView" text="Layouts" bounds="[0,100][500,200]" clickable="false" enabled="true"/>
		<node class="android.widget.Button" text="Next" clickable="true" enabled="true" bounds="[0,300][500,400]"/>
		<node class="android.widget.TextView" text="Price" bounds="[0,500][500,600]" clickable="false" enabled="true"/>
	</hierarchy>`)
	uiDumps := 0
	runner := &fakeMobileCmdRunner{
		handler: func(_ []byte, name string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case name == "/fake/android" && len(args) > 0 && args[0] == "layout":
				return layout, nil, nil
			case strings.Contains(joined, "uiautomator dump"):
				uiDumps++
				return richXML, nil, nil
			case strings.Contains(joined, "dumpsys window displays"):
				return []byte("mCurrentFocus=Window{1 u0 com.tencent.mm/.plugin.appbrand.ui.AppBrandUI00}\n"), nil, nil
			default:
				return []byte("ok\n"), nil, nil
			}
		},
	}
	b := newDefaultMobileBackend(nil, nil)
	b.runner = runner
	dev := MobileDevice{DeviceID: "R58MSPARSE", Platform: "android", Kind: "physical", Name: "S21", State: "connected", Backend: "adb"}
	b.storeDeviceListCache("android", MobileListResult{Capabilities: MobileCapabilities{ADBPath: "/fake/adb", AndroidCLIPath: "/fake/android"}, Devices: []MobileDevice{dev}}, time.Now())
	b.androidCLISDKChecked, b.androidCLISDKFor = true, "/fake/android"

	insp, err := b.Inspect(context.Background(), MobileInspectRequest{DeviceID: dev.DeviceID})
	if err != nil {
		t.Fatalf("Inspect sparse fallback: %v", err)
	}
	if insp.Backend != "adb" || insp.NodeCount != 3 || uiDumps != 1 || insp.Snapshot == 0 {
		t.Fatalf("expected uiautomator fallback with 3 nodes, got backend=%q nodes=%d dumps=%d snap=%d", insp.Backend, insp.NodeCount, uiDumps, insp.Snapshot)
	}
	if entry, ok := b.lookupMobileRef(dev.DeviceID, "e2"); !ok || entry.CenterY != 350 {
		t.Fatalf("snapshot refs must match returned uiautomator nodes, got ok=%v entry=%+v", ok, entry)
	}
	b.mu.Lock()
	snaps := len(b.snapshots[dev.DeviceID])
	b.mu.Unlock()
	if snaps != 1 {
		t.Fatalf("expected exactly one recorded snapshot, got %d", snaps)
	}
}

func TestAndroidCLIVisualLabelResolutionBoundedAndClean(t *testing.T) {
	if n := firstInvalidAndroidCLILabel("error: unknown label #7", 60); n != 7 {
		t.Fatalf("firstInvalidAndroidCLILabel unambiguous = %d, want 7", n)
	}
	if n := firstInvalidAndroidCLILabel("cannot resolve #1|#2|#3|#4", 60); n != 0 {
		t.Fatalf("firstInvalidAndroidCLILabel must treat echoed queries as ambiguous, got %d", n)
	}
	sizes := androidCLIProbeSizes(1, 60, 8)
	if len(sizes) != 8 || sizes[len(sizes)-1] != 60 || sizes[0] < 1 {
		t.Fatalf("unexpected probe sizes: %v", sizes)
	}
	for i := 1; i < len(sizes); i++ {
		if sizes[i] <= sizes[i-1] {
			t.Fatalf("probe sizes must be strictly ascending: %v", sizes)
		}
	}
	if got := androidCLIProbeSizes(3, 5, 8); len(got) != 3 || got[0] != 3 || got[2] != 5 {
		t.Fatalf("small span must probe every size: %v", got)
	}

	// Ambiguous diagnostics: bounded parallel probing (no serial binary search) finds exactly 13 labels.
	const labelCount = 13
	var mu sync.Mutex
	resolveCalls := 0
	runner := &fakeMobileCmdRunner{
		handler: func(_ []byte, _ string, args ...string) ([]byte, []byte, error) {
			var expr string
			for _, a := range args {
				if strings.HasPrefix(a, "--string=") {
					expr = strings.TrimPrefix(a, "--string=")
				}
			}
			mu.Lock()
			resolveCalls++
			mu.Unlock()
			toks := strings.Split(expr, "|")
			if len(toks) > labelCount {
				return nil, []byte("cannot resolve " + expr), errors.New("exit 1")
			}
			out := make([]string, len(toks))
			for i := range toks {
				out[i] = itoa(100+i) + " " + itoa(200+i)
			}
			return []byte(strings.Join(out, "|") + "\n"), nil, nil
		},
	}
	b := newDefaultMobileBackend(nil, nil)
	b.runner = runner
	elems := b.resolveAndroidCLIVisualLabels(context.Background(), "/fake/android", "/tmp/x.png", 60)
	if len(elems) != labelCount || elems[12].Ref != "v13" || elems[12].X != 112 || elems[12].Y != 212 {
		t.Fatalf("expected %d aligned labels, got %+v", labelCount, elems)
	}
	if resolveCalls > 1+3*8 {
		t.Fatalf("label resolution must be bounded, got %d resolve calls", resolveCalls)
	}

	// Unambiguous diagnostics: exactly 2 resolve calls.
	resolveCalls = 0
	runner.handler = func(_ []byte, _ string, args ...string) ([]byte, []byte, error) {
		var expr string
		for _, a := range args {
			if strings.HasPrefix(a, "--string=") {
				expr = strings.TrimPrefix(a, "--string=")
			}
		}
		mu.Lock()
		resolveCalls++
		mu.Unlock()
		toks := strings.Split(expr, "|")
		if len(toks) > 5 {
			return nil, []byte("unknown label #6"), errors.New("exit 1")
		}
		out := make([]string, len(toks))
		for i := range toks {
			out[i] = itoa(10*(i+1)) + " " + itoa(20*(i+1))
		}
		return []byte(strings.Join(out, "|")), nil, nil
	}
	elems = b.resolveAndroidCLIVisualLabels(context.Background(), "/fake/android", "/tmp/x.png", 60)
	if len(elems) != 5 || resolveCalls != 2 {
		t.Fatalf("expected 5 labels in 2 calls, got %d labels in %d calls", len(elems), resolveCalls)
	}

	// Screenshot(detect_visual) via Android CLI: find_colors runs on the clean frame (never on CLI's drawn
	// boxes), handles are re-drawn as v1..vN, and center-only labels gain real boxes.
	clean := image.NewRGBA(image.Rect(0, 0, 640, 320))
	for i := 0; i < len(clean.Pix); i += 4 {
		clean.Pix[i], clean.Pix[i+1], clean.Pix[i+2], clean.Pix[i+3] = 28, 36, 48, 255
	}
	for y := 60; y <= 110; y++ {
		for x := 80; x <= 220; x++ {
			clean.SetRGBA(x, y, color.RGBA{R: 235, G: 235, B: 235, A: 255})
		}
	}
	annotated := image.NewRGBA(clean.Bounds())
	copy(annotated.Pix, clean.Pix)
	for y := 0; y < 40; y++ { // CLI-drawn red "#1" badge that must never be matched by find_colors
		for x := 0; x < 120; x++ {
			annotated.SetRGBA(x, y, color.RGBA{R: 255, G: 32, B: 32, A: 255})
		}
	}
	var annotatedPNG bytes.Buffer
	_ = png.Encode(&annotatedPNG, annotated)
	cvRunner := &fakeMobileCmdRunner{
		handler: func(_ []byte, name string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case name == "/fake/android" && len(args) >= 2 && args[0] == "screen" && args[1] == "capture":
				for _, a := range args {
					if strings.HasPrefix(a, "--output=") {
						_ = os.WriteFile(strings.TrimPrefix(a, "--output="), annotatedPNG.Bytes(), 0o644)
					}
				}
				return []byte("saved\n"), nil, nil
			case name == "/fake/android" && len(args) >= 2 && args[0] == "screen" && args[1] == "resolve":
				return []byte("150 85\n"), nil, nil
			case strings.HasSuffix(joined, "exec-out screencap"):
				return makeRawAndroidScreencapFromRGBA(clean), nil, nil
			default:
				return []byte("ok\n"), nil, nil
			}
		},
	}
	cb := newDefaultMobileBackend(nil, nil)
	cb.runner = cvRunner
	dev := MobileDevice{DeviceID: "R58MCV", Platform: "android", Kind: "physical", Name: "Pixel", State: "connected", Backend: "adb"}
	cb.storeDeviceListCache("android", MobileListResult{Capabilities: MobileCapabilities{ADBPath: "/fake/adb", AndroidCLIPath: "/fake/android"}, Devices: []MobileDevice{dev}}, time.Now())
	shot, err := cb.Screenshot(context.Background(), MobileScreenshotRequest{
		DeviceID:     dev.DeviceID,
		DetectVisual: true,
		MaxDim:       640,
		FindColors:   []MobileColorQuery{{Name: "red", Hex: "#FF2020", Tolerance: 20, MinArea: 20}},
	})
	if err != nil {
		t.Fatalf("CLI detect_visual screenshot: %v", err)
	}
	if shot.Backend != "android-cli+cv" || len(shot.VisualElements) != 1 || shot.VisualElements[0].Ref != "v1" {
		t.Fatalf("unexpected CLI CV result: %+v", shot)
	}
	if bx := shot.VisualElements[0].Box; bx[2] <= 0 || bx[3] <= 0 || bx[2] > 200 || math.Abs(bx[0]-80) > 12 {
		t.Fatalf("expected refined non-zero box around the button, got %v", bx)
	}
	if len(shot.ColorMatches) != 0 {
		t.Fatalf("find_colors must run on the clean frame (no red badge), got %+v", shot.ColorMatches)
	}
}

func TestMobileStrictArgsSwipeVariantsPercentAndTypeXY(t *testing.T) {
	// 1. Strict decoding with targeted alias hints.
	var act MobileActRequest
	for raw, want := range map[string]string{
		`{"action":"swipe","end_x":1,"end_y":2}`:          `did you mean "to_x"`,
		`{"action":"long_press","duration":500}`:          `did you mean "duration_ms"`,
		`{"action":"tap","serial":"abc"}`:                 `did you mean "device_id"`,
		`{"action":"tap","bogus_field":1}`:                `unknown field "bogus_field"`,
		`{"action":"tap","points":[{"x":1,"y":2,"z":3}]}`: `unknown field "z"`,
		`{"action":"tap"} {"x":1}`:                        `trailing`,
	} {
		err := decodeStrictMobileArgs(json.RawMessage(raw), &act, mobileActFieldHints)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("decodeStrictMobileArgs(%s) = %v, want %q", raw, err, want)
		}
	}
	var shotReq MobileScreenshotRequest
	if err := decodeStrictMobileArgs(json.RawMessage(`{"ocr_fallback":true}`), &shotReq, mobileScreenshotFieldHints); err == nil || !strings.Contains(err.Error(), `"ocr"`) {
		t.Fatalf("expected screenshot ocr_fallback -> ocr hint, got %v", err)
	}
	var inspReq MobileInspectRequest
	if err := decodeStrictMobileArgs(json.RawMessage(`{"device_id":"x","ocr_fallback":true,"ocr_languages":["en-US"]}`), &inspReq, mobileInspectFieldHints); err != nil || !inspReq.OCRFallback {
		t.Fatalf("valid inspect args rejected: %v", err)
	}
	if err := decodeStrictMobileArgs(nil, &inspReq, mobileInspectFieldHints); err != nil {
		t.Fatalf("empty args must be accepted: %v", err)
	}
	for action, want := range map[string]string{"click": "tap", "scroll": "swipe", "hotkey": "key", "teleport": "expected one of"} {
		if err := validateMobileActAction(action); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("validateMobileActAction(%q) = %v, want %q", action, err, want)
		}
	}
	for _, a := range validMobileActActions {
		if err := validateMobileActAction(strings.ToUpper(a)); err != nil {
			t.Fatalf("valid action %q rejected: %v", a, err)
		}
	}
	srv := &Server{mobile: newDefaultMobileBackend(nil, nil)}
	if _, err := srv.toolMobileAct(context.Background(), json.RawMessage(`{"action":"swipe","x":1,"y":2,"end_x":3,"end_y":4}`)); err == nil || !strings.Contains(err.Error(), "to_x") {
		t.Fatalf("toolMobileAct must reject end_x with to_x hint, got %v", err)
	}
	if _, err := srv.toolMobileAct(context.Background(), json.RawMessage(`{"action":"click","x":1,"y":2}`)); err == nil || !strings.Contains(err.Error(), "tap") {
		t.Fatalf("toolMobileAct must reject action=click with tap hint, got %v", err)
	}
	if _, err := srv.toolMobileInspect(context.Background(), json.RawMessage(`{"window_id":1}`)); err == nil || !strings.Contains(err.Error(), "window_id") {
		t.Fatalf("toolMobileInspect must reject unknown fields, got %v", err)
	}
	if _, err := srv.toolMobileListDevices(context.Background(), json.RawMessage(`{"udid":"x"}`)); err == nil || !strings.Contains(err.Error(), "device_id") {
		t.Fatalf("toolMobileListDevices must reject unknown fields, got %v", err)
	}

	// 2. Swipe variants + uniform percent scale + fraction.
	b := newDefaultMobileBackend(nil, nil)
	dev := MobileDevice{DeviceID: "SWIPE1", Platform: "android", Kind: "physical", State: "connected", Backend: "adb"}
	caps := MobileCapabilities{}
	b.rememberDeviceSize(dev.DeviceID, 1000, 2000)
	f := func(v float64) *float64 { return &v }
	ctx := context.Background()
	for _, tc := range []struct {
		name           string
		req            MobileActRequest
		fx, fy, tx, ty float64
	}{
		{"x/y + dx/dy device", MobileActRequest{X: f(100), Y: f(200), DX: f(50), DY: f(-100)}, 100, 200, 150, 100},
		{"x/y + direction", MobileActRequest{X: f(500), Y: f(1500), Direction: "up", Distance: 0.25}, 500, 1500, 500, 1000},
		{"x/y + direction clamped", MobileActRequest{X: f(500), Y: f(100), Direction: "up", Distance: 0.5}, 500, 100, 500, 1},
		{"x/y + direction right", MobileActRequest{X: f(100), Y: f(100), Direction: "right", Distance: 0.3}, 100, 100, 400, 100},
		{"centered direction", MobileActRequest{Direction: "down", Distance: 0.5}, 500, 500, 500, 1500},
		{"percent mixed scale is uniform", MobileActRequest{CoordSpace: "percent", FromX: f(0.5), FromY: f(0.5), ToX: f(50), ToY: f(50)}, 5, 10, 500, 1000},
		{"percent all <= 1 is fractional", MobileActRequest{CoordSpace: "percent", FromX: f(0.5), FromY: f(0.9), ToX: f(0.5), ToY: f(0.1)}, 500, 1800, 500, 200},
		{"percent x/y + dx/dy", MobileActRequest{CoordSpace: "percent", X: f(50), Y: f(70), DX: f(0), DY: f(-40)}, 500, 1400, 500, 600},
		{"fraction", MobileActRequest{CoordSpace: "fraction", FromX: f(0.5), FromY: f(0.5), ToX: f(0.5), ToY: f(0.25)}, 500, 1000, 500, 500},
	} {
		fx, fy, tx, ty, err := b.resolveSwipePoints(ctx, dev, caps, tc.req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if math.Abs(fx-tc.fx) > 0.01 || math.Abs(fy-tc.fy) > 0.01 || math.Abs(tx-tc.tx) > 0.01 || math.Abs(ty-tc.ty) > 0.01 {
			t.Fatalf("%s: got (%v,%v)->(%v,%v), want (%v,%v)->(%v,%v)", tc.name, fx, fy, tx, ty, tc.fx, tc.fy, tc.tx, tc.ty)
		}
	}
	for name, req := range map[string]MobileActRequest{
		"fraction out of range": {CoordSpace: "fraction", FromX: f(50), FromY: f(0.5), ToX: f(0.5), ToY: f(0.2)},
		"partial endpoints":     {FromX: f(1), FromY: f(2)},
		"x without y":           {X: f(1), Direction: "up"},
		"nothing":               {},
		"zero dx/dy":            {X: f(10), Y: f(10), DX: f(0), DY: f(0)},
	} {
		if _, _, _, _, err := b.resolveSwipePoints(ctx, dev, caps, req); err == nil {
			t.Fatalf("%s: expected error", name)
		}
	}
	if d := mobilePercentDivisor(MobileActRequest{Points: []MobilePathPoint{{X: 0.5, Y: 0.5}, {X: 50, Y: 50}}}); d != 100 {
		t.Fatalf("touch_path percent scale must be uniform across points, got divisor %v", d)
	}
	if x, y, _, err := b.resolveMobilePoint(ctx, dev, caps, MobileActRequest{CoordSpace: "fraction"}, f(0.25), f(0.75)); err != nil || x != 250 || y != 1500 {
		t.Fatalf("fraction tap = (%v,%v) err=%v", x, y, err)
	}
	if dx, dy, err := b.resolveMobileDelta(ctx, dev, caps, MobileActRequest{CoordSpace: "fraction"}, -0.1, 0.2); err != nil || dx != -100 || dy != 400 {
		t.Fatalf("fraction delta = (%v,%v) err=%v", dx, dy, err)
	}

	// 3. swipe(x, y, dx, dy) end-to-end through the Android agent, and type(x, y) focus-tap + 120ms settle.
	agent := &fakeAndroidTouchAgent{w: 1000, h: 2000}
	ab := newDefaultMobileBackend(nil, nil)
	ab.runner = &fakeMobileCmdRunner{}
	ab.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) { return agent, nil }
	var slept []time.Duration
	ab.sleepFn = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}
	adev := MobileDevice{DeviceID: "USBSWIPE", Platform: "android", Kind: "physical", State: "connected", Backend: "adb"}
	ab.storeDeviceListCache("android", MobileListResult{Capabilities: MobileCapabilities{ADBPath: "/fake/adb", AndroidTouchAgent: true}, Devices: []MobileDevice{adev}}, time.Now())
	ab.rememberDeviceSize(adev.DeviceID, 1000, 2000)
	swipeRes, err := ab.Act(ctx, MobileActRequest{Action: "swipe", DeviceID: adev.DeviceID, X: f(500), Y: f(1500), DX: f(0), DY: f(-600), DurationMs: 200})
	if err != nil || swipeRes.Method != "android_agent_swipe" {
		t.Fatalf("swipe(x,y,dx,dy) failed: %+v err=%v", swipeRes, err)
	}
	typeRes, err := ab.Act(ctx, MobileActRequest{Action: "type", DeviceID: adev.DeviceID, X: f(300), Y: f(400), Text: "hello"})
	if err != nil || typeRes.Method != "android_agent_type" {
		t.Fatalf("type(x,y) failed: %+v err=%v", typeRes, err)
	}
	focus, _ := typeRes.Detail["focus_tap"].(map[string]any)
	if focus["x"] != 300 || focus["y"] != 400 || focus["method"] != "android_agent_tap" {
		t.Fatalf("expected focus_tap detail at (300,400), got %+v", typeRes.Detail)
	}
	if len(slept) != 1 || slept[0] != 120*time.Millisecond {
		t.Fatalf("expected single 120ms settle after focus tap, got %v", slept)
	}
	agent.mu.Lock()
	cmds := strings.Join(agent.cmds, "\n")
	agent.mu.Unlock()
	for _, want := range []string{"SWIPE 500.0 1500.0 500.0 900.0 200", "TAP 300.0 400.0 25", "TYPE_B64 " + base64.StdEncoding.EncodeToString([]byte("hello"))} {
		if !strings.Contains(cmds, want) {
			t.Fatalf("expected agent command %q in:\n%s", want, cmds)
		}
	}
	if strings.Index(cmds, "TAP 300.0 400.0") > strings.Index(cmds, "TYPE_B64") {
		t.Fatalf("focus tap must precede typing:\n%s", cmds)
	}
}

func TestMobileSchemaMatchesStrictDecoders(t *testing.T) {
	srv, err := New(Config{
		ComputerUseOnly: true,
		LockWorkspaces:  true,
		CUABackend:      &recordingCUABackend{},
	})
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	byName := make(map[string]ToolDef, len(srv.tools))
	for _, td := range srv.tools {
		byName[td.Name] = td
	}
	checks := []struct {
		name  string
		hints map[string]string
		newT  func() any
	}{
		{"mobile_list_devices", mobileCommonFieldHints, func() any { return new(MobileListRequest) }},
		{"mobile_inspect", mobileInspectFieldHints, func() any { return new(MobileInspectRequest) }},
		{"mobile_screenshot", mobileScreenshotFieldHints, func() any { return new(MobileScreenshotRequest) }},
		{"mobile_act", mobileActFieldHints, func() any { return new(MobileActRequest) }},
	}
	for _, tc := range checks {
		td, ok := byName[tc.name]
		if !ok {
			t.Fatalf("missing tool %s", tc.name)
		}
		sample := map[string]any{}
		for prop, schema := range td.InputSchema.Properties {
			switch schema.Type {
			case "string":
				sample[prop] = "x"
			case "integer":
				sample[prop] = 1
			case "number":
				sample[prop] = 0.5
			case "boolean":
				sample[prop] = true
			case "array":
				if schema.Items != nil && schema.Items.Type == "object" {
					item := map[string]any{}
					for ip, isch := range schema.Items.Properties {
						switch isch.Type {
						case "string":
							item[ip] = "#FF0000"
						case "integer":
							item[ip] = 1
						case "number":
							item[ip] = 0.5
						case "object":
							item[ip] = map[string]any{"x": 10, "y": 20, "width": 30, "height": 40, "coord_space": "percent"}
						}
					}
					sample[prop] = []map[string]any{item}
				} else {
					sample[prop] = []string{"en-US"}
				}
			case "object":
				sample[prop] = map[string]any{"x": 10, "y": 20, "width": 30, "height": 40, "coord_space": "percent"}
			}
		}
		raw, err := json.Marshal(sample)
		if err != nil {
			t.Fatal(err)
		}
		if err := decodeStrictMobileArgs(raw, tc.newT(), tc.hints); err != nil {
			t.Errorf("mobile schema-vs-decoder mismatch on %s: %v", tc.name, err)
		}
	}
}

func TestBatch3MobileOptimizationsAndResilience(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	// 1. [M-P0-3] Omitted platform + omitted device_id sliding renewal across >60s active loop,
	//    followed by natural expiry after 61s of idle inactivity.
	curNow := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		curNow = curNow.Add(d)
		nowMu.Unlock()
	}

	var adbListCalls int
	dev := MobileDevice{DeviceID: "USBPHONE3", Platform: "android", Kind: "physical", Name: "Galaxy", State: "connected", Backend: "adb"}
	rawPortrait := makeRawAndroidScreencapFromRGBA(makeColorBlobFrame(400, 800, 100, 200, 300, 600))
	rawFailCount := 0
	rawAlwaysFail := false

	runner := &fakeMobileCmdRunner{
		handler: func(_ []byte, name string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "devices -l"):
				adbListCalls++
				return []byte("List of devices attached\nUSBPHONE3 device product:p model:SM_G991U device:o1q\n"), nil, nil
			case strings.Contains(joined, "wm size"):
				return []byte("Physical size: 400x800\n"), nil, nil
			case strings.HasSuffix(joined, "exec-out screencap"):
				if rawAlwaysFail {
					rawFailCount++
					return []byte("short"), nil, errors.New("broken pipe")
				}
				return rawPortrait, nil, nil
			case strings.Contains(joined, "screencap | gzip -1"):
				return gzipBytes(t, rawPortrait), nil, nil
			case strings.HasSuffix(joined, "exec-out screencap -p"):
				return makeTestPNGBytes(t, 400, 800), nil, nil
			case strings.Contains(joined, "ADB_INPUT_B64"):
				return []byte("Broadcasting: Intent { act=ADB_INPUT_B64 }\nBroadcast completed: result=-1\n"), nil, nil
			case strings.Contains(joined, "ADB_CLEAR_TEXT"):
				return []byte("Broadcast completed: result=-1\n"), nil, nil
			case strings.Contains(joined, "svc power stayon"):
				return []byte(""), nil, nil
			case strings.Contains(joined, "dumpsys power"):
				return []byte("Display Power: state=ON\nmWakefulness=Awake\n---GBX---\nshowing=false\n---GBX---\nmCurrentFocus=Window{1 u0 com.tencent.mm/com.tencent.mm.plugin.appbrand.ui.AppBrandUI00}\n---GBX---\n2\n"), nil, nil
			case strings.Contains(joined, "uiautomator dump"):
				return []byte(`<hierarchy><node class="android.widget.Button" text="First" clickable="true" enabled="true" bounds="[10,10][110,60]"/></hierarchy>`), nil, nil
			default:
				return []byte("ok\n"), nil, nil
			}
		},
	}

	b := newDefaultMobileBackend(nil, nil)
	b.now = getNow
	b.sleepFn = func(_ context.Context, d time.Duration) error {
		advance(d)
		return nil
	}
	b.findADB = func(string) string { return "/fake/adb" }
	b.findAndroidCLI = func() string { return "" }
	b.findAndroidEmulator = func() string { return "" }
	b.findXcrun = func() string { return "" }
	b.findIDB = func() string { return "" }
	b.runner = runner

	agentGen := 0
	var activeAgent *fakeAndroidTouchAgent
	b.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) {
		agentGen++
		ag := &fakeAndroidTouchAgent{w: 400, h: 800, rot: 0}
		if agentGen == 1 {
			// First agent instance will fail on its 2nd non-DISPLAY command to test automatic 1x reconnect retry.
			activeAgent = ag
		} else {
			activeAgent = ag
		}
		return ag, nil
	}

	// Seed both caches via initial omitted-platform call.
	tx, ty := 50.0, 50.0
	act1, err := b.Act(ctx, MobileActRequest{
		Action:     "tap",
		CoordSpace: "percent",
		X:          &tx,
		Y:          &ty,
		WaitMs:     350,
	})
	if err != nil {
		t.Fatalf("initial omitted-platform tap failed: %v", err)
	}
	// [M-P0-2] Top-level WaitedMs and detail.waited_ms must both be populated.
	if act1.WaitedMs != 350 || act1.Detail["waited_ms"] != 350 {
		t.Fatalf("expected top-level WaitedMs=350 and detail.waited_ms=350, got %+v", act1)
	}
	if adbListCalls != 1 {
		t.Fatalf("expected 1 initial adb devices probe, got %d", adbListCalls)
	}

	// Step forward 35s + 35s + 35s = 105s (>60s TTL) with omitted platform AND omitted device_id:
	// sliding renewal must keep single-device caches warm with 0 extra adb devices calls!
	for step := 0; step < 3; step++ {
		advance(35 * time.Second)
		if _, err := b.Act(ctx, MobileActRequest{Action: "key", Key: "wakeup"}); err != nil {
			t.Fatalf("wakeup key at active step %d failed: %v", step, err)
		}
	}
	if adbListCalls != 1 {
		t.Fatalf("expected 0 periodic refresh spikes during active omitted-platform loop, got adbListCalls=%d", adbListCalls)
	}

	// Now sit idle for 61s -> sliding cache must expire and re-probe once.
	advance(61 * time.Second)
	keepAwake := true
	stRes, err := b.Act(ctx, MobileActRequest{Action: "status", KeepAwake: &keepAwake})
	if err != nil {
		t.Fatalf("action='status' failed: %v", err)
	}
	if adbListCalls != 2 {
		t.Fatalf("expected idle expiry after 61s to re-probe once (2), got %d", adbListCalls)
	}
	if stRes.Method != "adb_status" || stRes.Detail["screen_on"] != true || stRes.Detail["keyguard_locked"] != false ||
		stRes.Detail["stay_awake"] != true || stRes.Detail["current_app"] != "com.tencent.mm/com.tencent.mm.plugin.appbrand.ui.AppBrandUI00" ||
		stRes.Detail["width"] != 400 || stRes.Detail["height"] != 800 || stRes.Detail["orientation"] != "portrait" {
		t.Fatalf("unexpected status telemetry: %+v", stRes)
	}

	// 2. [M-P1-1] type with method='ime' uses ADB_INPUT_B64 + ADB_CLEAR_TEXT (zero clipboard Toast).
	imeRes, err := b.Act(ctx, MobileActRequest{
		Action: "type",
		Text:   "\u6237\u578b\u8bc4\u6d4b",
		Method: "ime",
		Clear:  true,
	})
	if err != nil || imeRes.Method != "adb_keyboard_b64" {
		t.Fatalf("expected method='ime' -> adb_keyboard_b64, got res=%+v err=%v", imeRes, err)
	}

	// 3. [M-P1-2] mobile_screenshot(include_image=false, sample_points=[percent], region={percent}, output_path=...)
	//    returns sampled RGB points + saved_mime_type/saved_width/saved_height with ZERO base64 image payload!
	includeImg := false
	outPath := filepath.Join(tmpDir, "probe-frame.png")
	probeShot, err := b.Screenshot(ctx, MobileScreenshotRequest{
		IncludeImage: &includeImg,
		OutputPath:   outPath,
		Format:       "jpeg",
		SaveFormat:   "png",
		Region:       &MobileRegion{X: 0, Y: 0, Width: 50, Height: 50, CoordSpace: "percent"},
		SamplePoints: []MobileSamplePoint{
			{Name: "blob_a", X: 25, Y: 25, CoordSpace: "percent"},
			{Name: "blob_b", X: 75, Y: 75, CoordSpace: "percent"},
		},
	})
	if err != nil {
		t.Fatalf("include_image=false screenshot probe failed: %v", err)
	}
	if probeShot.ImageBase64 != "" || probeShot.Bytes != 0 {
		t.Fatalf("expected zero encoded image bytes when include_image=false, got bytes=%d b64_len=%d", probeShot.Bytes, len(probeShot.ImageBase64))
	}
	if probeShot.SavedPath != outPath || probeShot.SavedMimeType != "image/png" || probeShot.SavedWidth != 400 || probeShot.SavedHeight != 800 || probeShot.SaveError != "" {
		t.Fatalf("unexpected saved metadata: %+v", probeShot)
	}
	if len(probeShot.SampledPoints) != 2 || probeShot.SampledPoints[0].Hex != "#FF2020" || probeShot.SampledPoints[1].Hex != "#2040FF" {
		t.Fatalf("unexpected sampled_points: %+v", probeShot.SampledPoints)
	}

	// 4. [M-P1-4] GbxTouchAgent transient disconnect retries once automatically, and rawScreencapBad
	//    trips only after 3 consecutive transient errors and recovers after 60s cooldown.
	activeAgent.mu.Lock()
	activeAgent.cmdError = errors.New("EOF")
	activeAgent.mu.Unlock()
	prevGen := agentGen
	tapAfterDrop, err := b.Act(ctx, MobileActRequest{Action: "tap", X: &tx, Y: &ty})
	if err != nil || tapAfterDrop.Method != "android_agent_tap" || agentGen != prevGen+1 {
		t.Fatalf("expected 1x automatic GbxTouchAgent reconnect retry, got method=%q gen=%d->%d err=%v", tapAfterDrop.Method, prevGen, agentGen, err)
	}

	rawAlwaysFail = true
	// Strike 1 & Strike 2: fall back to gzip on that frame, but rawScreencapBad is NOT tripped yet.
	for s := 1; s <= 2; s++ {
		if _, err := b.Screenshot(ctx, MobileScreenshotRequest{IncludeImage: &includeImg}); err != nil {
			t.Fatalf("strike %d screenshot failed: %v", s, err)
		}
		if b.isRawScreencapBad(dev.DeviceID) {
			t.Fatalf("rawScreencapBad should not trip before 3 strikes (tripped at strike %d)", s)
		}
	}
	// Strike 3 trips the 60s cooldown.
	if _, err := b.Screenshot(ctx, MobileScreenshotRequest{IncludeImage: &includeImg}); err != nil {
		t.Fatalf("strike 3 screenshot failed: %v", err)
	}
	if !b.isRawScreencapBad(dev.DeviceID) {
		t.Fatal("expected rawScreencapBad to trip on 3rd consecutive failure")
	}
	// After 61s cooldown, raw screencap recovers automatically!
	rawAlwaysFail = false
	advance(61 * time.Second)
	if b.isRawScreencapBad(dev.DeviceID) {
		t.Fatal("expected rawScreencapBad cooldown to expire after 61s")
	}
	recShot, err := b.Screenshot(ctx, MobileScreenshotRequest{IncludeImage: &includeImg})
	if err != nil || recShot.Backend != "adb+raw" {
		t.Fatalf("expected recovery back to adb+raw after cooldown, got backend=%q err=%v", recShot.Backend, err)
	}

	// 5. [M-P1-3] wait_for='settle' does NOT false-positive while screen is still unchanged on slow network,
	//    then settles once localized change appears and stabilizes; 3 consecutive capture errors fast-fail.
	f1 := makeRawAndroidScreencapFromRGBA(makeColorBlobFrame(400, 800, 100, 200, -1, -1))
	f2Img := makeColorBlobFrame(400, 800, 100, 200, -1, -1)
	for y := 660; y < 692; y++ {
		for x := 260; x < 340; x++ {
			f2Img.SetRGBA(x, y, color.RGBA{R: 32, G: 128, B: 255, A: 255})
		}
	}
	f2 := makeRawAndroidScreencapFromRGBA(f2Img) // localized 80x32 (0.8% screen) UI chip appears while mean_diff < 0.008!
	seq := [][]byte{f1, f1, f1, f1, f2, f2, f2, f2}
	seqIdx := 0
	failCaptures := false
	b.runner = &fakeMobileCmdRunner{
		handler: func(stdin []byte, name string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			if strings.HasSuffix(joined, "exec-out screencap") {
				if failCaptures && seqIdx > 0 {
					return nil, nil, errors.New("transient usb read error")
				}
				idx := seqIdx
				if idx >= len(seq) {
					idx = len(seq) - 1
				}
				seqIdx++
				return seq[idx], nil, nil
			}
			if failCaptures && seqIdx > 0 && (strings.Contains(joined, "screencap | gzip") || strings.Contains(joined, "screencap -p")) {
				return nil, nil, errors.New("transient usb read error")
			}
			return runner.Run(ctx, stdin, name, args...)
		},
	}
	settleRes, err := b.Act(ctx, MobileActRequest{
		Action:    "wait",
		DeviceID:  dev.DeviceID,
		Platform:  "android",
		WaitFor:   "settle",
		PollMs:    200,
		StableMs:  400,
		TimeoutMs: 5000,
	})
	if err != nil {
		t.Fatalf("wait_for='settle' failed: %v", err)
	}
	if settleRes.Method != "wait_visual_settle" || settleRes.Changed == nil || !*settleRes.Changed || settleRes.Settled == nil || !*settleRes.Settled {
		t.Fatalf("expected wait_visual_settle with Changed=true & Settled=true, got %+v", settleRes)
	}
	if settleRes.Detail["phase"] != "settle" {
		t.Fatalf("expected detail.phase='settle', got %+v", settleRes.Detail)
	}
	if _, ok := settleRes.Detail["changed_ratio"]; !ok {
		t.Fatalf("expected detail.changed_ratio present, got %+v", settleRes.Detail)
	}
	if frames, _ := settleRes.Detail["frames"].(int); frames < 6 {
		t.Fatalf("expected settle to wait past initial static frames (>=6), got frames=%v (%+v)", settleRes.Detail["frames"], settleRes.Detail)
	}

	seqIdx = 0
	failCaptures = true
	if _, err := b.Act(ctx, MobileActRequest{
		Action:    "wait",
		DeviceID:  dev.DeviceID,
		Platform:  "android",
		WaitFor:   "stable",
		PollMs:    100,
		TimeoutMs: 10000,
	}); err == nil || !strings.Contains(err.Error(), "consecutive capture failures") {
		t.Fatalf("expected fast-fail after 3 consecutive capture failures, got %v", err)
	}
	failCaptures = false
	b.runner = runner

	// 6. [M-P2-2] storeMobileSnapshot preserves v* and t* handles across Inspect, lookupMobileRef resolves
	//    newest snapshot deterministically, and live GbxTouchAgent DISPLAY updates rotated dimensions.
	b.mergeVisualRefs(dev.DeviceID, "android", []MobileVisualElement{{Ref: "v1", X: 88, Y: 99, Box: [4]float64{78, 89, 20, 20}}})
	b.mergeOCRRefs(dev.DeviceID, "android", []MobileOCRElement{{Ref: "t1", Text: "Unit", X: 140, Y: 260, Box: [4]float64{120, 250, 40, 20}}})
	s1 := b.storeMobileSnapshot(dev.DeviceID, "android", []MobileNode{{Ref: "e1", Box: [4]float64{10, 10, 40, 40}}, {Ref: "e2", Box: [4]float64{10, 80, 40, 40}}}, nil, 0)
	s2 := b.storeMobileSnapshot(dev.DeviceID, "android", []MobileNode{{Ref: "e1", Box: [4]float64{200, 300, 40, 40}}}, nil, 0)
	if s2 <= s1 {
		t.Fatalf("expected increasing snapshot IDs, got %d -> %d", s1, s2)
	}
	if _, ok := b.lookupMobileRef(dev.DeviceID, "v1"); !ok {
		t.Fatal("expected v1 visual ref to survive storeMobileSnapshot (mobile_inspect)")
	}
	if _, ok := b.lookupMobileRef(dev.DeviceID, "t1"); !ok {
		t.Fatal("expected t1 OCR ref to survive storeMobileSnapshot (mobile_inspect)")
	}
	// Remove e2 from latestRefs to exercise multi-snapshot fallback ordering; add an older snapshot with different e2.
	s3 := b.storeMobileSnapshot(dev.DeviceID, "android", []MobileNode{{Ref: "e2", Box: [4]float64{300, 500, 20, 20}}}, nil, 0)
	_ = b.storeMobileSnapshot(dev.DeviceID, "android", []MobileNode{{Ref: "e9", Box: [4]float64{0, 0, 10, 10}}}, nil, 0)
	for i := 0; i < 20; i++ {
		e2Entry, ok := b.lookupMobileRef(dev.DeviceID, "e2")
		if !ok || e2Entry.CenterX != 310 {
			t.Fatalf("expected newest snapshot s%d e2 (centerX=310) deterministically, got ok=%v entry=%+v", s3, ok, e2Entry)
		}
	}

	// Simulate device rotating to landscape 800x400 on live GbxTouchAgent: percent tap immediately uses 800x400!
	activeAgent.mu.Lock()
	activeAgent.w, activeAgent.h, activeAgent.rot = 800, 400, 1
	activeAgent.mu.Unlock()
	px, py := 50.0, 25.0
	rotTap, err := b.Act(ctx, MobileActRequest{Action: "tap", DeviceID: dev.DeviceID, CoordSpace: "percent", X: &px, Y: &py})
	if err != nil || rotTap.Detail["x"] != 400 || rotTap.Detail["y"] != 100 {
		t.Fatalf("expected live DISPLAY rotation refresh to tap (400, 100) on 800x400 landscape, got %+v err=%v", rotTap, err)
	}
}

func TestBatch3MobileKeepAwakeAutoIMECoordSpaceAndPollAlignment(t *testing.T) {
	ctx := context.Background()
	rawFrame := makeRawAndroidScreencapFromRGBA(makeColorBlobFrame(400, 800, 100, 200, 300, 600))
	usbDev := MobileDevice{DeviceID: "USBBAKE1", Platform: "android", Kind: "physical", Name: "Pixel", State: "connected", Backend: "adb"}
	wifiDev := MobileDevice{DeviceID: "192.168.1.42:5555", Platform: "android", Kind: "physical", Name: "WiFi", State: "connected", Backend: "adb"}
	iosDev := MobileDevice{DeviceID: "IOS-STAT-1", Platform: "ios", Kind: "simulator", Name: "iPhone", State: "booted", Backend: "simctl"}

	var (
		mu             sync.Mutex
		stayonModes    []string
		imeBroadcasts  int
		imeActive      = true
		failKey123     = false
		captureAdvance time.Duration
	)
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	runner := &fakeMobileCmdRunner{
		handler: func(_ []byte, _ string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "svc power stayon"):
				mu.Lock()
				stayonModes = append(stayonModes, args[len(args)-1])
				mu.Unlock()
				return []byte(""), nil, nil
			case strings.Contains(joined, "ADB_INPUT_B64"):
				mu.Lock()
				imeBroadcasts++
				active := imeActive
				mu.Unlock()
				if active {
					return []byte("Broadcast completed: result=-1\n"), nil, nil
				}
				return []byte("Broadcast completed: result=0\n"), nil, nil
			case strings.Contains(joined, "input keyevent 123"):
				mu.Lock()
				fail := failKey123
				mu.Unlock()
				if fail {
					return nil, []byte("shell error: input service crashed"), errors.New("exit status 1")
				}
				return []byte("ok\n"), nil, nil
			case strings.HasSuffix(joined, "exec-out screencap"):
				mu.Lock()
				adv := captureAdvance
				mu.Unlock()
				if adv > 0 {
					advance(adv)
				}
				return rawFrame, nil, nil
			default:
				return []byte("ok\n"), nil, nil
			}
		},
	}

	agent := &fakeAndroidTouchAgent{w: 400, h: 800, rot: 0}
	var slept []time.Duration
	b := newDefaultMobileBackend(nil, nil)
	b.runner = runner
	b.now = getNow
	b.sleepFn = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		advance(d)
		return nil
	}
	b.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) { return agent, nil }
	b.storeDeviceListCache("android", MobileListResult{
		Capabilities: MobileCapabilities{ADBPath: "/fake/adb", AndroidTouchAgent: true},
		Devices:      []MobileDevice{usbDev, wifiDev},
	}, getNow())
	b.storeDeviceListCache("ios", MobileListResult{
		Capabilities: MobileCapabilities{SimctlAvailable: true},
		Devices:      []MobileDevice{iosDev},
	}, getNow())
	b.rememberDeviceSize(iosDev.DeviceID, 390, 844)

	// 1. action="keep_awake" (USB default=true -> usb, enable=false -> false, Wi-Fi -> true, iOS -> error).
	kaOn, err := b.Act(ctx, MobileActRequest{Action: "keep_awake", DeviceID: usbDev.DeviceID})
	if err != nil || kaOn.Method != "adb_svc_power_stayon" || kaOn.Detail["stay_awake"] != true || kaOn.Detail["stay_on_mode"] != "usb" {
		t.Fatalf("keep_awake default on USB failed: %+v err=%v", kaOn, err)
	}
	enFalse := false
	kaOff, err := b.Act(ctx, MobileActRequest{Action: "keep_awake", DeviceID: usbDev.DeviceID, Enable: &enFalse})
	if err != nil || kaOff.Detail["stay_awake"] != false || kaOff.Detail["stay_on_mode"] != "false" {
		t.Fatalf("keep_awake enable=false failed: %+v err=%v", kaOff, err)
	}
	kaWifi, err := b.Act(ctx, MobileActRequest{Action: "keep_awake", DeviceID: wifiDev.DeviceID})
	if err != nil || kaWifi.Detail["stay_on_mode"] != "true" {
		t.Fatalf("keep_awake on Wi-Fi serial expected stay_on_mode='true', got %+v err=%v", kaWifi, err)
	}
	if _, err := b.Act(ctx, MobileActRequest{Action: "keep_awake", DeviceID: iosDev.DeviceID}); err == nil || !strings.Contains(err.Error(), "Android-only") {
		t.Fatalf("expected Android-only error for iOS keep_awake, got %v", err)
	}
	if got := strings.Join(stayonModes, ","); got != "usb,false,true" {
		t.Fatalf("unexpected svc power stayon modes: %q", got)
	}

	// iOS action="status" reports online + width/height/orientation/elapsed_ms.
	iosStat, err := b.Act(ctx, MobileActRequest{Action: "status", DeviceID: iosDev.DeviceID})
	if err != nil || iosStat.Method != "ios_status" || iosStat.Detail["online"] != true || iosStat.Detail["width"] != 390 || iosStat.Detail["height"] != 844 || iosStat.Detail["orientation"] != "portrait" {
		t.Fatalf("unexpected iOS status: %+v err=%v", iosStat, err)
	}

	// 2. method="auto" prefers zero-Toast ADBKeyboard when active, caches unavailability when absent,
	//    method="paste" bypasses IME, method="keystrokes" rejects non-ASCII, and clear=true surfaces ADB errors.
	cjk := "\u4f60\u597d"
	autoIME, err := b.Act(ctx, MobileActRequest{Action: "type", DeviceID: usbDev.DeviceID, Text: cjk})
	if err != nil || autoIME.Method != "adb_keyboard_b64" {
		t.Fatalf("expected method='auto' with active ADBKeyboard -> adb_keyboard_b64, got %+v err=%v", autoIME, err)
	}
	pasteExplicit, err := b.Act(ctx, MobileActRequest{Action: "type", DeviceID: usbDev.DeviceID, Text: cjk, Method: "paste"})
	if err != nil || pasteExplicit.Method != "android_agent_paste" {
		t.Fatalf("expected method='paste' -> android_agent_paste, got %+v err=%v", pasteExplicit, err)
	}
	if _, err := b.Act(ctx, MobileActRequest{Action: "type", DeviceID: usbDev.DeviceID, Text: cjk, Method: "keystrokes"}); err == nil {
		t.Fatal("expected method='keystrokes' to reject non-ASCII")
	}

	mu.Lock()
	imeActive = false
	imeBroadcasts = 0
	mu.Unlock()
	// First call on wifiDev probes ADBKeyboard -> result=0 -> caches false -> falls back to PASTE_B64.
	autoFallback1, err := b.Act(ctx, MobileActRequest{Action: "type", DeviceID: wifiDev.DeviceID, Text: cjk})
	if err != nil || autoFallback1.Method != "android_agent_paste" {
		t.Fatalf("expected fallback to android_agent_paste when ADBKeyboard inactive, got %+v err=%v", autoFallback1, err)
	}
	autoFallback2, err := b.Act(ctx, MobileActRequest{Action: "type", DeviceID: wifiDev.DeviceID, Text: cjk})
	if err != nil || autoFallback2.Method != "android_agent_paste" {
		t.Fatalf("second fallback failed: %+v err=%v", autoFallback2, err)
	}
	mu.Lock()
	bc := imeBroadcasts
	mu.Unlock()
	if bc != 1 {
		t.Fatalf("expected unavailable ADBKeyboard cached after 1 probe, got %d broadcasts", bc)
	}

	// clear=true ADB fallback surfaces errors from keyevent 123 instead of swallowing them.
	bNoAgent := newDefaultMobileBackend(nil, nil)
	bNoAgent.runner = runner
	bNoAgent.now = getNow
	bNoAgent.androidAgentFactory = func(_ context.Context, _, _ string) (androidTouchClient, error) {
		return nil, errors.New("agent unavailable")
	}
	bNoAgent.storeDeviceListCache("android", MobileListResult{
		Capabilities: MobileCapabilities{ADBPath: "/fake/adb"},
		Devices:      []MobileDevice{usbDev},
	}, getNow())
	mu.Lock()
	failKey123 = true
	mu.Unlock()
	if _, err := bNoAgent.Act(ctx, MobileActRequest{Action: "type", DeviceID: usbDev.DeviceID, Clear: true}); err == nil || !strings.Contains(err.Error(), "input service crashed") {
		t.Fatalf("expected clear=true ADB keyevent 123 error to propagate, got %v", err)
	}
	mu.Lock()
	failKey123 = false
	mu.Unlock()

	// 3. mobile_screenshot top-level coord_space='percent' propagates to sample_points, region, and find_colors,
	//    and toolMobileScreenshot with include_image=false emits ZERO MCP image blocks.
	srv := &Server{mobile: b}
	rawToolArgs := json.RawMessage(`{"device_id":"USBBAKE1","include_image":false,"coord_space":"percent","sample_points":[{"name":"red","x":25,"y":25}],"find_colors":[{"name":"red_blob","hex":"#FF2020","tolerance":20,"min_area":20,"region":{"x":0,"y":0,"width":50,"height":50}}]}`)
	toolOut, err := srv.toolMobileScreenshot(ctx, rawToolArgs)
	if err != nil {
		t.Fatalf("toolMobileScreenshot(include_image=false, coord_space=percent) failed: %v", err)
	}
	if len(toolOut.Images) != 0 {
		t.Fatalf("expected 0 MCP image blocks when include_image=false, got %d", len(toolOut.Images))
	}
	var parsedShot MobileScreenshotResult
	if err := json.Unmarshal([]byte(toolOut.Text), &parsedShot); err != nil {
		t.Fatalf("unmarshal screenshot JSON: %v", err)
	}
	if len(parsedShot.SampledPoints) != 1 || parsedShot.SampledPoints[0].Hex != "#FF2020" || len(parsedShot.ColorMatches) != 1 {
		t.Fatalf("top-level coord_space='percent' did not propagate to sample_points/find_colors: %+v", parsedShot)
	}

	// Invalid output_path (relative / traversal) is rejected up front; runtime write failures on save_temp report save_error (never swallowed).
	incFalse := false
	if _, err := b.Screenshot(ctx, MobileScreenshotRequest{
		DeviceID:     usbDev.DeviceID,
		IncludeImage: &incFalse,
		OutputPath:   "relative/frame.png",
	}); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("expected relative output_path validation error, got %v", err)
	}
	badHome := t.TempDir()
	t.Setenv("HOME", badHome)
	t.Setenv("USERPROFILE", badHome)
	t.Setenv("XDG_CACHE_HOME", badHome)
	if err := os.MkdirAll(filepath.Join(badHome, ".gbx", "cache"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badHome, ".gbx", "cache", "mobile-frames"), []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badHome, "mobile-frames"), []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	saveErrShot, err := b.Screenshot(ctx, MobileScreenshotRequest{
		DeviceID:     usbDev.DeviceID,
		IncludeImage: &incFalse,
		SaveTemp:     true,
	})
	if err != nil {
		t.Fatalf("screenshot with unwritable save_temp dir should report save_error without failing capture: %v", err)
	}
	if saveErrShot.SaveError == "" || saveErrShot.SavedPath != "" {
		t.Fatalf("expected non-empty save_error and empty saved_path, got %+v", saveErrShot)
	}

	// 4. Start-aligned visual wait polling: a 250ms capture with poll_ms=200 sleeps 0ms between frames.
	mu.Lock()
	captureAdvance = 250 * time.Millisecond
	mu.Unlock()
	slept = nil
	stableRes, err := b.Act(ctx, MobileActRequest{
		Action:    "wait",
		DeviceID:  usbDev.DeviceID,
		WaitFor:   "stable",
		PollMs:    200,
		StableMs:  400,
		TimeoutMs: 5000,
	})
	if err != nil || stableRes.Method != "wait_visual_stable" {
		t.Fatalf("start-aligned visual wait failed: %+v err=%v", stableRes, err)
	}
	if len(slept) != 0 {
		t.Fatalf("expected 0 extra sleep when capture (250ms) exceeds poll_ms (200ms), got slept=%v", slept)
	}

	// 5. Cancelled context must NEVER increment/trip rawScreencapBad or gzipScreencapBad.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	for i := 0; i < 5; i++ {
		b.recordRawScreencapFailure(canceledCtx, "CTXDEV1", errors.New("canceled"), nil)
		b.recordGzipScreencapFailure(canceledCtx, "CTXDEV1", errors.New("canceled"), nil)
	}
	if b.isRawScreencapBad("CTXDEV1") || b.isGzipScreencapBad("CTXDEV1") {
		t.Fatal("cancelled context must never trip screencap circuit breaker")
	}
}
