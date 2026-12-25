package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MobileBackend executes native Android (adb) and iOS (simctl/devicectl/idb/WDA/Simulator host)
// device inspection, screenshot capture, and UI actions. Tests inject a mock implementation.
type MobileBackend interface {
	ListDevices(ctx context.Context, req MobileListRequest) (MobileListResult, error)
	Inspect(ctx context.Context, req MobileInspectRequest) (MobileInspectResult, error)
	Screenshot(ctx context.Context, req MobileScreenshotRequest) (MobileScreenshotResult, error)
	Act(ctx context.Context, req MobileActRequest) (MobileActResult, error)
	Close() error
}

type MobileListRequest struct {
	Platform       string `json:"platform,omitempty"` // "all" | "android" | "ios"
	IncludeOffline bool   `json:"include_offline,omitempty"`
	WDAURL         string `json:"wda_url,omitempty"`
}

type MobileCapabilities struct {
	ADBPath               string `json:"adb_path,omitempty"`
	AndroidCLIPath        string `json:"android_cli_path,omitempty"`
	AndroidTouchAgent     bool   `json:"android_touch_agent,omitempty"`
	EmulatorPath          string `json:"emulator_path,omitempty"`
	SimctlAvailable       bool   `json:"simctl_available"`
	DevicectlAvailable    bool   `json:"devicectl_available"`
	IDBAvailable          bool   `json:"idb_available"`
	SimulatorHostApp      string `json:"simulator_host_app,omitempty"`
	IPhoneMirroringActive bool   `json:"iphone_mirroring_active,omitempty"`
	WDAURL                string `json:"wda_url,omitempty"`
}

type MobileDevice struct {
	DeviceID  string `json:"device_id"`
	Platform  string `json:"platform"` // "android" | "ios"
	Kind      string `json:"kind"`     // "physical" | "emulator" | "apksim" | "simulator" | "avd"
	Name      string `json:"name"`
	Model     string `json:"model,omitempty"`
	OSVersion string `json:"os_version,omitempty"`
	State     string `json:"state"`   // "connected" | "booted" | "offline" | "shutdown" | "unauthorized"
	Backend   string `json:"backend"` // "adb" | "adb+apksim" | "android-cli" | "simctl+devicehub" | "simctl+simulator" | "simctl+idb" | "wda" | "devicectl" | "devicectl+mirroring"
}

type MobileListResult struct {
	Capabilities MobileCapabilities `json:"capabilities"`
	Devices      []MobileDevice     `json:"devices"`
}

type MobileInspectRequest struct {
	DeviceID        string   `json:"device_id,omitempty"`
	Platform        string   `json:"platform,omitempty"`
	Query           string   `json:"query,omitempty"`
	InteractiveOnly bool     `json:"interactive_only,omitempty"`
	MaxNodes        int      `json:"max_nodes,omitempty"`
	OCRFallback     bool     `json:"ocr_fallback,omitempty"`  // run host OCR (t1..tN) when the Accessibility tree is sparse/empty
	OCRLanguages    []string `json:"ocr_languages,omitempty"` // default ["zh-Hans","en-US"]
	WDAURL          string   `json:"wda_url,omitempty"`
}

type MobileNode struct {
	Ref         string     `json:"ref"`
	Role        string     `json:"role"`
	ResourceID  string     `json:"resource_id,omitempty"`
	Text        string     `json:"text,omitempty"`
	Description string     `json:"description,omitempty"`
	Value       string     `json:"value,omitempty"`
	Placeholder string     `json:"placeholder,omitempty"`
	Clickable   bool       `json:"clickable,omitempty"`
	Editable    bool       `json:"editable,omitempty"`
	Scrollable  bool       `json:"scrollable,omitempty"`
	Checked     *bool      `json:"checked,omitempty"`
	Focused     bool       `json:"focused,omitempty"`
	Disabled    bool       `json:"disabled,omitempty"`
	Secure      bool       `json:"secure,omitempty"`
	Box         [4]float64 `json:"box"` // [x, y, width, height] in device coordinates
	Depth       int        `json:"depth"`
}

type MobileInspectResult struct {
	Snapshot     int                `json:"snapshot"`
	DeviceID     string             `json:"device_id"`
	Platform     string             `json:"platform"`
	Backend      string             `json:"backend"`
	CurrentApp   string             `json:"current_app,omitempty"`
	DeviceWidth  int                `json:"device_width,omitempty"`
	DeviceHeight int                `json:"device_height,omitempty"`
	Orientation  string             `json:"orientation,omitempty"`
	NodeCount    int                `json:"node_count"`
	Truncated    bool               `json:"truncated"`
	Hint         string             `json:"hint,omitempty"`
	Nodes        []MobileNode       `json:"nodes"`
	OCRElements  []MobileOCRElement `json:"ocr_elements,omitempty"`
	OCREngine    string             `json:"ocr_engine,omitempty"`
	OCRError     string             `json:"ocr_error,omitempty"`
}

type MobileRegion struct {
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	Width      float64 `json:"width"`
	Height     float64 `json:"height"`
	CoordSpace string  `json:"coord_space,omitempty"` // "device" (default) | "percent" | "fraction"
}

type MobileScreenshotRequest struct {
	DeviceID        string              `json:"device_id,omitempty"`
	Platform        string              `json:"platform,omitempty"`
	MaxDim          int                 `json:"max_dim,omitempty"`
	Format          string              `json:"format,omitempty"` // "png" | "jpeg"
	Region          *MobileRegion       `json:"region,omitempty"`
	Annotate        bool                `json:"annotate,omitempty"`
	DetectVisual    bool                `json:"detect_visual,omitempty"`
	MinRound        float64             `json:"min_round,omitempty"`
	InteractiveOnly *bool               `json:"interactive_only,omitempty"`
	Query           string              `json:"query,omitempty"`
	Grid            bool                `json:"grid,omitempty"`
	GridStep        int                 `json:"grid_step,omitempty"`
	Markers         []MobileMarker      `json:"markers,omitempty"`
	Lines           []MobileGuideLine   `json:"lines,omitempty"`
	FindColors      []MobileColorQuery  `json:"find_colors,omitempty"`
	CoordSpace      string              `json:"coord_space,omitempty"` // default coord_space ("device" | "percent" | "fraction") for region, find_colors[].region, and sample_points
	SamplePoints    []MobileSamplePoint `json:"sample_points,omitempty"`
	IncludeImage    *bool               `json:"include_image,omitempty"` // default true; false skips image base64 block
	SaveTemp        bool                `json:"save_temp,omitempty"`
	OutputPath      string              `json:"output_path,omitempty"`
	SaveFormat      string              `json:"save_format,omitempty"` // "png" (default) | "jpeg"
	ShowTouches     *bool               `json:"show_touches,omitempty"`
	OCR             bool                `json:"ocr,omitempty"`           // run host-native OCR and register t1..tN refs
	OCRLanguages    []string            `json:"ocr_languages,omitempty"` // default ["zh-Hans","en-US"]
	WDAURL          string              `json:"wda_url,omitempty"`
}

type MobileScreenshotResult struct {
	DeviceID       string                   `json:"device_id"`
	Platform       string                   `json:"platform"`
	Backend        string                   `json:"backend"`
	DeviceWidth    int                      `json:"device_width"`
	DeviceHeight   int                      `json:"device_height"`
	Orientation    string                   `json:"orientation,omitempty"`
	CropX          int                      `json:"crop_x,omitempty"`
	CropY          int                      `json:"crop_y,omitempty"`
	ImageWidth     int                      `json:"image_width"`
	ImageHeight    int                      `json:"image_height"`
	ScaleX         float64                  `json:"scale_x"`
	ScaleY         float64                  `json:"scale_y"`
	MimeType       string                   `json:"mime_type"`
	Bytes          int                      `json:"bytes"`
	Grid           bool                     `json:"grid,omitempty"`
	GridStep       int                      `json:"grid_step,omitempty"`
	ActiveTouches  []MobileActiveTouch      `json:"active_touches,omitempty"`
	ColorMatches   []MobileColorMatch       `json:"color_matches,omitempty"`
	SampledPoints  []MobileSampledPoint     `json:"sampled_points,omitempty"`
	VisualElements []MobileVisualElement    `json:"visual_elements,omitempty"`
	SavedPath      string                   `json:"saved_path,omitempty"`
	SavedMimeType  string                   `json:"saved_mime_type,omitempty"`
	SavedWidth     int                      `json:"saved_width,omitempty"`
	SavedHeight    int                      `json:"saved_height,omitempty"`
	SaveError      string                   `json:"save_error,omitempty"`
	Annotated      bool                     `json:"annotated,omitempty"`
	Snapshot       int                      `json:"snapshot,omitempty"`
	AnnotatedCount int                      `json:"annotated_count,omitempty"`
	Elements       []MobileAnnotatedElement `json:"elements,omitempty"`
	OCRElements    []MobileOCRElement       `json:"ocr_elements,omitempty"`
	OCREngine      string                   `json:"ocr_engine,omitempty"`
	OCRError       string                   `json:"ocr_error,omitempty"`
	ImageBase64    string                   `json:"image_base64,omitempty"`
}

type MobilePathPoint struct {
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	DurationMs int     `json:"duration_ms,omitempty"`
	HoldMs     int     `json:"hold_ms,omitempty"`
}

type MobileActRequest struct {
	Action           string            `json:"action"`
	DeviceID         string            `json:"device_id,omitempty"`
	Platform         string            `json:"platform,omitempty"`
	Ref              string            `json:"ref,omitempty"`
	Selector         string            `json:"selector,omitempty"`       // Android CLI selector e.g. "text=Submit" or "id=btn,clickable=true"
	UntilSelector    string            `json:"until_selector,omitempty"` // Android CLI scroll-until target selector for action="swipe"
	Match            string            `json:"match,omitempty"`          // "single" (default) | "first" for Android CLI selectors
	CoordSpace       string            `json:"coord_space,omitempty"`    // "device" | "image" | "percent" | "fraction"
	X                *float64          `json:"x,omitempty"`
	Y                *float64          `json:"y,omitempty"`
	DX               *float64          `json:"dx,omitempty"`
	DY               *float64          `json:"dy,omitempty"`
	PointerID        int               `json:"pointer_id,omitempty"`
	AllPointers      bool              `json:"all_pointers,omitempty"`
	FromX            *float64          `json:"from_x,omitempty"`
	FromY            *float64          `json:"from_y,omitempty"`
	ToX              *float64          `json:"to_x,omitempty"`
	ToY              *float64          `json:"to_y,omitempty"`
	Points           []MobilePathPoint `json:"points,omitempty"`
	Direction        string            `json:"direction,omitempty"` // "up" | "down" | "left" | "right"
	Distance         float64           `json:"distance,omitempty"`  // 0.1..0.9 for directional swipe / pinch
	Scale            float64           `json:"scale,omitempty"`     // >1 zoom in, <1 zoom out for pinch
	DurationMs       int               `json:"duration_ms,omitempty"`
	HoldStartMs      int               `json:"hold_start_ms,omitempty"`
	HoldEndMs        int               `json:"hold_end_ms,omitempty"`
	Text             string            `json:"text,omitempty"`
	Method           string            `json:"method,omitempty"` // "auto" | "paste" | "keystrokes" | "ime"
	Clear            bool              `json:"clear,omitempty"`
	PressEnter       bool              `json:"press_enter,omitempty"`
	Key              string            `json:"key,omitempty"`
	KeepAwake        *bool             `json:"keep_awake,omitempty"` // action="status": enable/disable Stay Awake
	Enable           *bool             `json:"enable,omitempty"`     // action="keep_awake": true (default) enables, false disables Stay Awake
	App              string            `json:"app,omitempty"`
	URL              string            `json:"url,omitempty"`
	WaitMs           int               `json:"wait_ms,omitempty"`
	WaitFor          string            `json:"wait_for,omitempty"` // "stable" | "change" | "settle"
	WaitForQuery     string            `json:"wait_for_query,omitempty"`
	WaitForOCR       string            `json:"wait_for_ocr,omitempty"`  // action="wait": poll host OCR until text is present/gone
	OCRText          string            `json:"ocr_text,omitempty"`      // tap/double_tap/long_press/touch_down/type target located by host OCR
	OCRLanguages     []string          `json:"ocr_languages,omitempty"` // default ["zh-Hans","en-US"]
	WaitUntil        string            `json:"wait_until,omitempty"`    // "present" | "gone"
	Region           *MobileRegion     `json:"region,omitempty"`        // optional crop for wait_for="stable"|"change"|"settle"
	Threshold        float64           `json:"threshold,omitempty"`     // normalized RGB diff threshold (default 0.008)
	StableMs         int               `json:"stable_ms,omitempty"`     // required continuous stability window for wait_for="stable"|"settle"
	PollMs           int               `json:"poll_ms,omitempty"`       // polling interval for visual wait (default 200)
	TimeoutMs        int               `json:"timeout_ms,omitempty"`
	InspectAfter     bool              `json:"inspect_after,omitempty"`
	ScreenshotAfter  bool              `json:"screenshot_after,omitempty"`
	ScreenshotGrid   bool              `json:"screenshot_grid,omitempty"`
	ScreenshotFormat string            `json:"screenshot_format,omitempty"`
	ScreenshotMaxDim int               `json:"screenshot_max_dim,omitempty"`
	WDAURL           string            `json:"wda_url,omitempty"`
}

type MobileActResult struct {
	Action     string                  `json:"action"`
	DeviceID   string                  `json:"device_id"`
	Platform   string                  `json:"platform"`
	Backend    string                  `json:"backend"`
	Method     string                  `json:"method,omitempty"`
	WaitedMs   int                     `json:"waited_ms,omitempty"`
	Changed    *bool                   `json:"changed,omitempty"`
	Settled    *bool                   `json:"settled,omitempty"`
	Detail     map[string]any          `json:"detail,omitempty"`
	Inspect    *MobileInspectResult    `json:"inspect,omitempty"`
	Screenshot *MobileScreenshotResult `json:"screenshot,omitempty"`
}

type mobileRefEntry struct {
	DeviceID     string
	Platform     string
	Box          [4]float64
	CenterX      float64
	CenterY      float64
	Secure       bool
	Editable     bool
	AXRef        string
	HostWindowID int
}

type mobileShotMeta struct {
	DeviceWidth  int
	DeviceHeight int
	CropX        int
	CropY        int
	ImageWidth   int
	ImageHeight  int
	ScaleX       float64
	ScaleY       float64
}

type mobileHostRect struct {
	WindowID int
	PID      int
	App      string
	BundleID string
	X        float64
	Y        float64
	Width    float64
	Height   float64
}

// mobileCmdRunner allows tests to mock CLI calls cleanly without spawning OS binaries.
type mobileCmdRunner interface {
	Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, []byte, error)
}

type osMobileCmdRunner struct{}

func (osMobileCmdRunner) Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = commandEnv()
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

const (
	mobilePlatformCacheTTL    = 60 * time.Second
	mobileDeviceCacheTTL      = 60 * time.Second
	mobileScreencapMaxStrikes = 3
	mobileScreencapCooldown   = 60 * time.Second
)

type screencapCircuitState struct {
	strikes       int
	disabledUntil time.Time
}

type androidAgentBackoffState struct {
	failures int
	retryAt  time.Time
}

type mobilePlatformCache struct {
	caps      MobileCapabilities
	devices   []MobileDevice
	updatedAt time.Time
}

type mobileCachedDevice struct {
	device   MobileDevice
	caps     MobileCapabilities
	lastUsed time.Time
}

type defaultMobileBackend struct {
	cua                 CUABackend
	allowMacApp         func(appName, bundleName, bundleID string) bool
	backgroundOnly      bool
	runner              mobileCmdRunner
	httpClient          *http.Client
	androidAgentFactory func(ctx context.Context, adbPath, serial string) (androidTouchClient, error)

	// Optional hooks for deterministic unit tests (default to real system functions when nil).
	now                 func() time.Time
	sleepFn             func(ctx context.Context, d time.Duration) error
	findADB             func(preferredSDK string) string
	findAndroidCLI      func() string
	findAndroidEmulator func() string
	findXcrun           func() string
	findIDB             func() string

	mu                   sync.Mutex
	snapshotSeq          int
	snapshots            map[string]map[int]map[string]mobileRefEntry // deviceID -> snapID -> ref -> entry
	latestRefs           map[string]map[string]mobileRefEntry         // deviceID -> ref -> entry
	lastShots            map[string]mobileShotMeta                    // deviceID -> last screenshot meta
	deviceSizes          map[string][2]int                            // deviceID -> [w, h]
	wdaSessionID         map[string]string                            // baseURL -> cached WDA session ID
	androidAgents        map[string]androidTouchClient                // serial -> live GbxTouchAgent
	androidAgentFailed   map[string]androidAgentBackoffState          // serial -> exponential startup backoff
	activeTouches        map[string]map[int][2]float64                // serial -> pointerID -> [x, y] in device px
	rawScreencapBad      map[string]screencapCircuitState             // serial -> 3-strike 60s cooldown state
	gzipScreencapBad     map[string]screencapCircuitState             // serial -> 3-strike 60s cooldown state
	droidsimSerials      map[string]bool                              // serial -> getprop ro.droidsim == 1
	adbKeyboardState     map[string]bool                              // serial -> ADBKeyboard broadcast receiver active
	androidCLISDKChecked bool
	androidCLISDKFor     string
	androidCLISDK        string
	simHostOnce          sync.Once
	simHostApp           string
	androidCache         mobilePlatformCache
	iosCache             mobilePlatformCache
	deviceCache          map[string]mobileCachedDevice // lowercase device_id -> entry (60s sliding TTL)
	knownPlats           map[string]string             // lowercase device_id -> "android" | "ios"
}

func newDefaultMobileBackend(cua CUABackend, allowMacApp func(appName, bundleName, bundleID string) bool) *defaultMobileBackend {
	return &defaultMobileBackend{
		cua:         cua,
		allowMacApp: allowMacApp,
		runner:      osMobileCmdRunner{},
		httpClient: &http.Client{
			Timeout: 8 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 3 {
					return errors.New("stopped after 3 WDA redirects")
				}
				if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
					return fmt.Errorf("refusing cross-host WDA redirect to %s", req.URL.Host)
				}
				return nil
			},
		},
		snapshots:          map[string]map[int]map[string]mobileRefEntry{},
		latestRefs:         map[string]map[string]mobileRefEntry{},
		lastShots:          map[string]mobileShotMeta{},
		deviceSizes:        map[string][2]int{},
		wdaSessionID:       map[string]string{},
		androidAgents:      map[string]androidTouchClient{},
		androidAgentFailed: map[string]androidAgentBackoffState{},
		activeTouches:      map[string]map[int][2]float64{},
		rawScreencapBad:    map[string]screencapCircuitState{},
		gzipScreencapBad:   map[string]screencapCircuitState{},
		droidsimSerials:    map[string]bool{},
		adbKeyboardState:   map[string]bool{},
		deviceCache:        map[string]mobileCachedDevice{},
		knownPlats:         map[string]string{},
	}
}

func (b *defaultMobileBackend) nowTime() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

func (b *defaultMobileBackend) sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if b.sleepFn != nil {
		return b.sleepFn(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (b *defaultMobileBackend) lookupAndroidCLIPath() string {
	if b.findAndroidCLI != nil {
		return b.findAndroidCLI()
	}
	return findAndroidCLIPath()
}

func (b *defaultMobileBackend) lookupADBPath(preferredSDK string) string {
	if b.findADB != nil {
		return b.findADB(preferredSDK)
	}
	return findADBPathWithPreferredSDK(preferredSDK)
}

func (b *defaultMobileBackend) lookupAndroidEmulatorPath() string {
	if b.findAndroidEmulator != nil {
		return b.findAndroidEmulator()
	}
	return findAndroidEmulatorPath()
}

func (b *defaultMobileBackend) lookupXcrunPath() string {
	if b.findXcrun != nil {
		return b.findXcrun()
	}
	return findXcrunPath()
}

func (b *defaultMobileBackend) lookupIDBPath() string {
	if b.findIDB != nil {
		return b.findIDB()
	}
	return findIDBPath()
}

func (b *defaultMobileBackend) Close() error {
	b.mu.Lock()
	agents := make([]androidTouchClient, 0, len(b.androidAgents))
	for serial, agent := range b.androidAgents {
		if agent != nil {
			agents = append(agents, agent)
		}
		delete(b.androidAgents, serial)
	}
	b.activeTouches = map[string]map[int][2]float64{}
	b.mu.Unlock()

	for _, a := range agents {
		_ = a.Close()
	}
	return nil
}

func mobileOrientation(w, h int) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	if w > h {
		return "landscape"
	}
	return "portrait"
}

func androidAgentBackoffDuration(failures int) time.Duration {
	switch {
	case failures <= 1:
		return 5 * time.Second
	case failures == 2:
		return 15 * time.Second
	default:
		return androidAgentRetryWindow
	}
}

func (b *defaultMobileBackend) getAndroidTouchClient(ctx context.Context, adbPath, serial string) (androidTouchClient, error) {
	now := b.nowTime()
	b.mu.Lock()
	if existing := b.androidAgents[serial]; existing != nil {
		b.mu.Unlock()
		return existing, nil
	}
	if st, ok := b.androidAgentFailed[serial]; ok && !st.retryAt.IsZero() && now.Before(st.retryAt) {
		b.mu.Unlock()
		return nil, errors.New("android touch agent temporarily unavailable; using adb input fallback")
	}
	factory := b.androidAgentFactory
	b.mu.Unlock()

	var (
		client androidTouchClient
		err    error
	)
	if factory != nil {
		client, err = factory(ctx, adbPath, serial)
	} else {
		client, err = startExecAndroidTouchClient(ctx, b.runner, adbPath, serial)
	}
	if err != nil {
		if ctx == nil || ctx.Err() == nil {
			failNow := b.nowTime()
			b.mu.Lock()
			st := b.androidAgentFailed[serial]
			st.failures++
			st.retryAt = failNow.Add(androidAgentBackoffDuration(st.failures))
			b.androidAgentFailed[serial] = st
			b.mu.Unlock()
		}
		return nil, err
	}

	b.mu.Lock()
	if prev := b.androidAgents[serial]; prev != nil {
		b.mu.Unlock()
		_ = client.Close()
		return prev, nil
	}
	b.androidAgents[serial] = client
	delete(b.androidAgentFailed, serial)
	b.mu.Unlock()

	if w, h, _ := client.DisplayInfo(); w > 0 && h > 0 {
		b.rememberDeviceSize(serial, w, h)
	}
	return client, nil
}

func (b *defaultMobileBackend) getLiveAndroidTouchClient(serial string) androidTouchClient {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.androidAgents[serial]
}

func (b *defaultMobileBackend) dropAndroidTouchClient(serial string, expected androidTouchClient) {
	b.mu.Lock()
	cur := b.androidAgents[serial]
	if cur != nil && (expected == nil || cur == expected) {
		delete(b.androidAgents, serial)
		delete(b.activeTouches, serial)
	} else {
		cur = nil
	}
	b.mu.Unlock()
	if cur != nil {
		_ = cur.Close()
	}
}

func (b *defaultMobileBackend) setActiveTouch(serial string, pointerID int, x, y float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.activeTouches == nil {
		b.activeTouches = map[string]map[int][2]float64{}
	}
	m := b.activeTouches[serial]
	if m == nil {
		m = map[int][2]float64{}
		b.activeTouches[serial] = m
	}
	m[pointerID] = [2]float64{x, y}
}

func (b *defaultMobileBackend) getActiveTouch(serial string, pointerID int) (float64, float64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.activeTouches[serial]
	if m == nil {
		return 0, 0, false
	}
	pt, ok := m[pointerID]
	return pt[0], pt[1], ok
}

func (b *defaultMobileBackend) clearActiveTouch(serial string, pointerID int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if m := b.activeTouches[serial]; m != nil {
		delete(m, pointerID)
		if len(m) == 0 {
			delete(b.activeTouches, serial)
		}
	}
}

func (b *defaultMobileBackend) clearAllActiveTouches(serial string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.activeTouches, serial)
}

func (b *defaultMobileBackend) snapshotActiveTouches(serial string, meta *mobileShotMeta) []MobileActiveTouch {
	b.mu.Lock()
	m := b.activeTouches[serial]
	if len(m) == 0 {
		b.mu.Unlock()
		return nil
	}
	ids := make([]int, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	out := make([]MobileActiveTouch, 0, len(ids))
	for _, id := range ids {
		pt := m[id]
		t := MobileActiveTouch{
			PointerID: id,
			X:         math.Round(pt[0]*10) / 10,
			Y:         math.Round(pt[1]*10) / 10,
		}
		if meta != nil && meta.ScaleX > 0 && meta.ScaleY > 0 {
			t.ImageX = math.Round(((pt[0]-float64(meta.CropX))/meta.ScaleX)*10) / 10
			t.ImageY = math.Round(((pt[1]-float64(meta.CropY))/meta.ScaleY)*10) / 10
		}
		out = append(out, t)
	}
	b.mu.Unlock()
	return out
}

// ── Binary & Capability Discovery ────────────────────────────────────────────

func findMobileBinary(name string, extraCandidates []string) string {
	exeName := name
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(exeName), ".exe") {
		exeName += ".exe"
	}
	if p, err := exec.LookPath(exeName); err == nil && p != "" {
		return p
	}
	for _, c := range extraCandidates {
		if c == "" {
			continue
		}
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}

func androidSDKRoots() []string {
	var roots []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" {
			roots = append(roots, p)
		}
	}
	add(os.Getenv("ANDROID_HOME"))
	add(os.Getenv("ANDROID_SDK_ROOT"))
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, "Library", "Android", "sdk"))
		add(filepath.Join(home, "Developer", "Sdk", "Android", "sdk"))
		add(filepath.Join(home, "Android", "Sdk"))
		add(filepath.Join(home, "AppData", "Local", "Android", "Sdk"))
	}
	return roots
}

func findADBPath() string {
	bin := "adb"
	if runtime.GOOS == "windows" {
		bin = "adb.exe"
	}
	var candidates []string
	for _, root := range androidSDKRoots() {
		candidates = append(candidates, filepath.Join(root, "platform-tools", bin))
	}
	if runtime.GOOS == "darwin" {
		candidates = append(candidates, "/opt/homebrew/bin/adb", "/usr/local/bin/adb")
	}
	return findMobileBinary("adb", candidates)
}

func findAndroidEmulatorPath() string {
	bin := "emulator"
	if runtime.GOOS == "windows" {
		bin = "emulator.exe"
	}
	var candidates []string
	for _, root := range androidSDKRoots() {
		candidates = append(candidates, filepath.Join(root, "emulator", bin))
	}
	return findMobileBinary("emulator", candidates)
}

func findXcrunPath() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	return findMobileBinary("xcrun", []string{"/usr/bin/xcrun"})
}

func findIDBPath() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	var candidates []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", "idb"))
	}
	candidates = append(candidates, "/opt/homebrew/bin/idb", "/usr/local/bin/idb")
	return findMobileBinary("idb", candidates)
}

func findSimulatorHostApp(ctx context.Context, runner mobileCmdRunner) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	var candidates []string
	if out, _, err := runner.Run(ctx, nil, "/usr/bin/xcode-select", "-p"); err == nil {
		devDir := strings.TrimSpace(string(out))
		if devDir != "" {
			// Xcode 27+ DeviceHub.app lives at Xcode.app/Contents/Applications/DeviceHub.app.
			candidates = append(candidates,
				filepath.Join(filepath.Dir(devDir), "Applications", "DeviceHub.app"),
				filepath.Join(devDir, "Applications", "Simulator.app"),
			)
		}
	}
	candidates = append(candidates,
		"/Applications/Xcode.app/Contents/Applications/DeviceHub.app",
		"/Applications/Xcode.app/Contents/Developer/Applications/Simulator.app",
	)
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			return p
		}
	}
	return ""
}

func isLoopbackWDAHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func parseCleanWDAURL(raw string) (*url.URL, string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, "", nil
	}
	if strings.ContainsAny(trimmed, "?#\r\n\t ") {
		return nil, "", fmt.Errorf("invalid wda_url %q: query strings, fragments, and whitespace are not permitted", raw)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, "", fmt.Errorf("invalid wda_url %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, "", fmt.Errorf("invalid wda_url scheme %q (expected http or https)", u.Scheme)
	}
	if u.User != nil {
		return nil, "", errors.New("invalid wda_url: user credentials are not permitted")
	}
	if u.Host == "" || u.Hostname() == "" {
		return nil, "", fmt.Errorf("invalid wda_url %q: missing host", raw)
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == ".." {
			return nil, "", errors.New("invalid wda_url: path traversal is not permitted")
		}
	}
	clean := (&url.URL{
		Scheme: scheme,
		Host:   u.Host,
		Path:   strings.TrimRight(u.Path, "/"),
	}).String()
	return u, strings.TrimRight(clean, "/"), nil
}

// sanitizeWDAURL validates WDA base URLs. Explicit tool-call wda_url arguments
// are restricted to loopback (127.0.0.1 / localhost / ::1) or the exact origin
// configured by the user in GBX_WDA_URL so prompt injection cannot pivot WDA
// HTTP calls into arbitrary internal or external SSRF probes.
func sanitizeWDAURL(explicit string) (string, error) {
	expTrimmed := strings.TrimSpace(explicit)
	envTrimmed := strings.TrimSpace(os.Getenv("GBX_WDA_URL"))
	if expTrimmed == "" {
		if envTrimmed == "" {
			return "", nil
		}
		_, cleanEnv, err := parseCleanWDAURL(envTrimmed)
		if err != nil {
			return "", err
		}
		return cleanEnv, nil
	}

	u, cleanExplicit, err := parseCleanWDAURL(expTrimmed)
	if err != nil {
		return "", err
	}
	if isLoopbackWDAHost(u.Hostname()) {
		return cleanExplicit, nil
	}
	if envTrimmed != "" {
		if envU, _, envErr := parseCleanWDAURL(envTrimmed); envErr == nil &&
			strings.EqualFold(u.Scheme, envU.Scheme) &&
			strings.EqualFold(u.Host, envU.Host) {
			return cleanExplicit, nil
		}
	}
	return "", fmt.Errorf("wda_url host %q is not allowed; tool-supplied wda_url must target loopback (127.0.0.1 / localhost / ::1) or match GBX_WDA_URL", u.Hostname())
}

func (b *defaultMobileBackend) probeWDA(ctx context.Context, baseURL string) bool {
	if baseURL == "" {
		return false
	}
	reqCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL+"/status", nil)
	if err != nil {
		return false
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func (b *defaultMobileBackend) simulatorHostApp(ctx context.Context) string {
	b.simHostOnce.Do(func() {
		b.simHostApp = findSimulatorHostApp(ctx, b.runner)
	})
	return b.simHostApp
}

// ── Device Discovery ─────────────────────────────────────────────────────────

func (b *defaultMobileBackend) ListDevices(ctx context.Context, req MobileListRequest) (MobileListResult, error) {
	platformFilter := strings.ToLower(strings.TrimSpace(req.Platform))
	if platformFilter == "" {
		platformFilter = "all"
	}
	includeAndroid := platformFilter == "all" || platformFilter == "android"
	includeIOS := platformFilter == "all" || platformFilter == "ios"

	var wdaURL string
	if rawWDA := strings.TrimSpace(req.WDAURL); rawWDA != "" {
		var wdaErr error
		wdaURL, wdaErr = sanitizeWDAURL(rawWDA)
		if wdaErr != nil {
			return MobileListResult{}, wdaErr
		}
	} else if includeIOS {
		wdaURL, _ = sanitizeWDAURL("")
	}

	var (
		caps  MobileCapabilities
		xcrun string
	)
	if includeAndroid {
		androidCLIPath := b.lookupAndroidCLIPath()
		preferredSDK := b.resolveAndroidCLISDK(ctx, androidCLIPath)
		adbPath := b.lookupADBPath(preferredSDK)
		caps.ADBPath = adbPath
		caps.AndroidCLIPath = androidCLIPath
		caps.AndroidTouchAgent = adbPath != "" && len(androidTouchAgentJAR) > 0
		caps.EmulatorPath = b.lookupAndroidEmulatorPath()
	}
	if includeIOS {
		caps.IDBAvailable = b.lookupIDBPath() != ""
		xcrun = b.lookupXcrunPath()
		if xcrun != "" {
			caps.SimctlAvailable = true
			caps.DevicectlAvailable = true
			caps.SimulatorHostApp = b.simulatorHostApp(ctx)
		}
		if wdaURL != "" && b.probeWDA(ctx, wdaURL) {
			caps.WDAURL = wdaURL
		}
		if b.cua != nil && runtime.GOOS == "darwin" {
			if win, _ := b.findMacWindow(ctx, []string{"com.apple.ScreenContinuity"}, "", true); win != nil && win.IsOnScreen {
				caps.IPhoneMirroringActive = true
			}
		}
	}

	var (
		wg          sync.WaitGroup
		androidDevs []MobileDevice
		iosDevs     []MobileDevice
	)
	if includeAndroid && caps.ADBPath != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			androidDevs = b.listAndroidDevices(ctx, caps.ADBPath, caps.EmulatorPath, req.IncludeOffline)
		}()
	}
	if includeIOS && xcrun != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			iosDevs = b.listIOSDevices(ctx, xcrun, caps, req.IncludeOffline)
		}()
	}
	wg.Wait()

	devices := make([]MobileDevice, 0, len(androidDevs)+len(iosDevs))
	devices = append(devices, androidDevs...)
	devices = append(devices, iosDevs...)
	res := MobileListResult{
		Capabilities: caps,
		Devices:      devices,
	}
	if ctx.Err() == nil {
		now := b.nowTime()
		if includeAndroid {
			onlineAndroid := androidDevs
			if req.IncludeOffline {
				onlineAndroid = filterOnlineMobileDevices(androidDevs)
			}
			b.storePlatformCache("android", androidCapsOnly(caps), onlineAndroid, now)
		}
		if includeIOS && strings.TrimSpace(req.WDAURL) == "" {
			onlineIOS := iosDevs
			if req.IncludeOffline {
				onlineIOS = filterOnlineMobileDevices(iosDevs)
			}
			b.storePlatformCache("ios", iosCapsOnly(caps), onlineIOS, now)
		}
	}
	return res, nil
}

func (b *defaultMobileBackend) listAndroidDevices(ctx context.Context, adbPath, emuPath string, includeOffline bool) []MobileDevice {
	cmdCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	out, _, err := b.runner.Run(cmdCtx, nil, adbPath, "devices", "-l")
	var devs []MobileDevice
	if err == nil {
		devs = parseADBDevicesOutput(string(out), includeOffline)
		for i := range devs {
			if devs[i].State == "connected" && b.isDroidsimDevice(ctx, adbPath, devs[i].DeviceID) {
				devs[i].Kind = "apksim"
				devs[i].Backend = "adb+apksim"
			}
		}
	}
	if includeOffline && emuPath != "" {
		emuCtx, emuCancel := context.WithTimeout(ctx, 4*time.Second)
		defer emuCancel()
		if avdOut, _, err := b.runner.Run(emuCtx, nil, emuPath, "-list-avds"); err == nil {
			for _, line := range strings.Split(string(avdOut), "\n") {
				name := strings.TrimSpace(line)
				if name == "" || strings.HasPrefix(name, "INFO") || strings.Contains(name, " ") {
					continue
				}
				devs = append(devs, MobileDevice{
					DeviceID: "avd:" + name,
					Platform: "android",
					Kind:     "avd",
					Name:     name,
					State:    "shutdown",
					Backend:  "adb",
				})
			}
		}
	}
	return devs
}

func parseADBDevicesOutput(raw string, includeOffline bool) []MobileDevice {
	var out []MobileDevice
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of devices") || strings.HasPrefix(line, "*") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		serial := fields[0]
		rawState := fields[1]
		state := rawState
		if rawState == "device" {
			state = "connected"
		}
		if !includeOffline && state != "connected" {
			continue
		}
		kind := "physical"
		if strings.HasPrefix(serial, "emulator-") {
			kind = "emulator"
		}
		var model, devName string
		for _, tok := range fields[2:] {
			if k, v, ok := strings.Cut(tok, ":"); ok {
				switch k {
				case "model":
					model = strings.ReplaceAll(v, "_", " ")
				case "device":
					devName = v
				}
			}
		}
		name := model
		if name == "" {
			name = devName
		}
		if name == "" {
			name = serial
		}
		out = append(out, MobileDevice{
			DeviceID: serial,
			Platform: "android",
			Kind:     kind,
			Name:     name,
			Model:    model,
			State:    state,
			Backend:  "adb",
		})
	}
	return out
}

func (b *defaultMobileBackend) listIOSDevices(ctx context.Context, xcrun string, caps MobileCapabilities, includeOffline bool) []MobileDevice {
	var (
		wg      sync.WaitGroup
		simDevs []MobileDevice
		dcDevs  []MobileDevice
	)

	// 1. iOS Simulators via simctl (parallel with devicectl).
	wg.Add(1)
	go func() {
		defer wg.Done()
		simCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		if simOut, _, err := b.runner.Run(simCtx, nil, xcrun, "simctl", "list", "devices", "-j"); err == nil {
			simBackend := "simctl"
			switch {
			case caps.WDAURL != "":
				simBackend = "wda"
			case caps.IDBAvailable:
				simBackend = "simctl+idb"
			case strings.Contains(caps.SimulatorHostApp, "DeviceHub.app"):
				simBackend = "simctl+devicehub"
			case strings.Contains(caps.SimulatorHostApp, "Simulator.app"):
				simBackend = "simctl+simulator"
			}
			simDevs = parseSimctlDevicesJSON(simOut, simBackend, includeOffline)
		}
	}()

	// 2. Physical iOS devices via devicectl.
	wg.Add(1)
	go func() {
		defer wg.Done()
		dcCtx, dcCancel := context.WithTimeout(ctx, 5*time.Second)
		defer dcCancel()
		if dcOut, _, err := b.runner.Run(dcCtx, nil, xcrun, "devicectl", "list", "devices", "--timeout", "4", "--json-output", "-"); err == nil {
			physBackend := "devicectl"
			if caps.WDAURL != "" {
				physBackend = "wda"
			} else if caps.IPhoneMirroringActive {
				physBackend = "devicectl+mirroring"
			}
			dcDevs = parseDevicectlDevicesJSON(dcOut, physBackend, includeOffline)
		}
	}()
	wg.Wait()

	out := make([]MobileDevice, 0, len(simDevs)+len(dcDevs))
	seenUDID := map[string]bool{}
	for _, d := range simDevs {
		seenUDID[d.DeviceID] = true
		out = append(out, d)
	}
	for _, d := range dcDevs {
		if seenUDID[d.DeviceID] {
			continue
		}
		seenUDID[d.DeviceID] = true
		out = append(out, d)
	}
	return out
}

func parseSimctlDevicesJSON(raw []byte, backend string, includeOffline bool) []MobileDevice {
	var payload struct {
		Devices map[string][]struct {
			UDID        string `json:"udid"`
			Name        string `json:"name"`
			State       string `json:"state"`
			IsAvailable bool   `json:"isAvailable"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	var out []MobileDevice
	for runtimeID, list := range payload.Devices {
		osVersion := formatSimRuntime(runtimeID)
		for _, d := range list {
			if !d.IsAvailable || d.UDID == "" {
				continue
			}
			state := strings.ToLower(strings.TrimSpace(d.State))
			if !includeOffline && state != "booted" {
				continue
			}
			out = append(out, MobileDevice{
				DeviceID:  d.UDID,
				Platform:  "ios",
				Kind:      "simulator",
				Name:      d.Name,
				OSVersion: osVersion,
				State:     state,
				Backend:   backend,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].State == "booted") != (out[j].State == "booted") {
			return out[i].State == "booted"
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func formatSimRuntime(runtimeID string) string {
	// e.g. com.apple.CoreSimulator.SimRuntime.iOS-27-0 -> iOS 27.0
	if idx := strings.LastIndex(runtimeID, "."); idx >= 0 {
		runtimeID = runtimeID[idx+1:]
	}
	parts := strings.Split(runtimeID, "-")
	if len(parts) >= 2 {
		return parts[0] + " " + strings.Join(parts[1:], ".")
	}
	return runtimeID
}

func parseDevicectlDevicesJSON(raw []byte, backend string, includeOffline bool) []MobileDevice {
	// devicectl may print lines before JSON in older builds; locate first '{'.
	idx := bytes.IndexByte(raw, '{')
	if idx < 0 {
		return nil
	}
	var payload struct {
		Result struct {
			Devices []struct {
				Identifier           string `json:"identifier"`
				ConnectionProperties struct {
					TunnelState string `json:"tunnelState"`
				} `json:"connectionProperties"`
				DeviceProperties struct {
					Name            string `json:"name"`
					OSVersionNumber string `json:"osVersionNumber"`
				} `json:"deviceProperties"`
				HardwareProperties struct {
					UDID          string `json:"udid"`
					Reality       string `json:"reality"`
					Platform      string `json:"platform"`
					MarketingName string `json:"marketingName"`
					ProductType   string `json:"productType"`
				} `json:"hardwareProperties"`
			} `json:"devices"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw[idx:], &payload); err != nil {
		return nil
	}
	var out []MobileDevice
	for _, d := range payload.Result.Devices {
		if strings.ToLower(d.HardwareProperties.Reality) != "physical" {
			continue
		}
		state := strings.ToLower(strings.TrimSpace(d.ConnectionProperties.TunnelState))
		if state == "" {
			state = "offline"
		}
		isOnline := state == "connected" || state == "available"
		if !includeOffline && !isOnline {
			continue
		}
		id := strings.TrimSpace(d.HardwareProperties.UDID)
		if id == "" {
			id = strings.TrimSpace(d.Identifier)
		}
		if id == "" {
			continue
		}
		model := strings.TrimSpace(d.HardwareProperties.MarketingName)
		if model == "" {
			model = strings.TrimSpace(d.HardwareProperties.ProductType)
		}
		osVer := strings.TrimSpace(d.DeviceProperties.OSVersionNumber)
		if osVer != "" && d.HardwareProperties.Platform != "" {
			osVer = d.HardwareProperties.Platform + " " + osVer
		}
		out = append(out, MobileDevice{
			DeviceID:  id,
			Platform:  "ios",
			Kind:      "physical",
			Name:      strings.TrimSpace(d.DeviceProperties.Name),
			Model:     model,
			OSVersion: osVer,
			State:     state,
			Backend:   backend,
		})
	}
	return out
}

func androidCapsOnly(c MobileCapabilities) MobileCapabilities {
	return MobileCapabilities{
		ADBPath:           c.ADBPath,
		AndroidCLIPath:    c.AndroidCLIPath,
		AndroidTouchAgent: c.AndroidTouchAgent,
		EmulatorPath:      c.EmulatorPath,
	}
}

func iosCapsOnly(c MobileCapabilities) MobileCapabilities {
	return MobileCapabilities{
		IDBAvailable:          c.IDBAvailable,
		SimctlAvailable:       c.SimctlAvailable,
		DevicectlAvailable:    c.DevicectlAvailable,
		SimulatorHostApp:      c.SimulatorHostApp,
		IPhoneMirroringActive: c.IPhoneMirroringActive,
		WDAURL:                c.WDAURL,
	}
}

func isOnlineMobileDevice(d MobileDevice) bool {
	state := strings.ToLower(strings.TrimSpace(d.State))
	switch strings.ToLower(strings.TrimSpace(d.Platform)) {
	case "android":
		return state == "connected"
	case "ios":
		return state == "booted" || state == "connected" || state == "available"
	default:
		return false
	}
}

func filterOnlineMobileDevices(devs []MobileDevice) []MobileDevice {
	var out []MobileDevice
	for _, d := range devs {
		if isOnlineMobileDevice(d) {
			out = append(out, d)
		}
	}
	return out
}

func (b *defaultMobileBackend) storePlatformCache(platform string, caps MobileCapabilities, devs []MobileDevice, now time.Time) {
	plat := strings.ToLower(strings.TrimSpace(platform))
	copied := make([]MobileDevice, len(devs))
	copy(copied, devs)

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.deviceCache == nil {
		b.deviceCache = map[string]mobileCachedDevice{}
	}
	if b.knownPlats == nil {
		b.knownPlats = map[string]string{}
	}
	switch plat {
	case "android":
		b.androidCache = mobilePlatformCache{
			caps:      caps,
			devices:   copied,
			updatedAt: now,
		}
	case "ios":
		b.iosCache = mobilePlatformCache{
			caps:      caps,
			devices:   copied,
			updatedAt: now,
		}
	default:
		return
	}
	for id, entry := range b.deviceCache {
		if entry.device.Platform == plat {
			delete(b.deviceCache, id)
		}
	}
	for _, d := range copied {
		key := strings.ToLower(strings.TrimSpace(d.DeviceID))
		if key == "" {
			continue
		}
		b.deviceCache[key] = mobileCachedDevice{
			device:   d,
			caps:     caps,
			lastUsed: now,
		}
		b.knownPlats[key] = plat
	}
}

func (b *defaultMobileBackend) storeDeviceListCache(platformFilter string, res MobileListResult, now time.Time) {
	pf := strings.ToLower(strings.TrimSpace(platformFilter))
	if pf == "" {
		pf = "all"
	}
	var androidDevs, iosDevs []MobileDevice
	for _, d := range res.Devices {
		switch d.Platform {
		case "android":
			androidDevs = append(androidDevs, d)
		case "ios":
			iosDevs = append(iosDevs, d)
		}
	}
	if pf == "all" || pf == "android" {
		b.storePlatformCache("android", androidCapsOnly(res.Capabilities), androidDevs, now)
	}
	if pf == "all" || pf == "ios" {
		b.storePlatformCache("ios", iosCapsOnly(res.Capabilities), iosDevs, now)
	}
}

func (b *defaultMobileBackend) touchCachedDevice(deviceID string) {
	key := strings.ToLower(strings.TrimSpace(deviceID))
	if key == "" {
		return
	}
	now := b.nowTime()
	b.mu.Lock()
	if entry, ok := b.deviceCache[key]; ok {
		wasActive := !entry.lastUsed.IsZero() && now.Sub(entry.lastUsed) < mobileDeviceCacheTTL
		entry.lastUsed = now
		b.deviceCache[key] = entry
		if wasActive {
			// Slide-renew single-device platform caches so omitted-platform / omitted-device_id
			// loops never trigger periodic 60s adb/xcrun refresh spikes while actively used,
			// while >60s of idle inactivity still expires naturally.
			totalCached := len(b.androidCache.devices) + len(b.iosCache.devices)
			if entry.device.Platform == "android" && len(b.androidCache.devices) == 1 &&
				!b.androidCache.updatedAt.IsZero() && now.Sub(b.androidCache.updatedAt) < mobilePlatformCacheTTL {
				b.androidCache.updatedAt = now
			}
			if entry.device.Platform == "ios" && len(b.iosCache.devices) == 1 &&
				!b.iosCache.updatedAt.IsZero() && now.Sub(b.iosCache.updatedAt) < mobilePlatformCacheTTL {
				b.iosCache.updatedAt = now
			}
			if totalCached == 1 {
				if !b.androidCache.updatedAt.IsZero() && now.Sub(b.androidCache.updatedAt) < mobilePlatformCacheTTL {
					b.androidCache.updatedAt = now
				}
				if !b.iosCache.updatedAt.IsZero() && now.Sub(b.iosCache.updatedAt) < mobilePlatformCacheTTL {
					b.iosCache.updatedAt = now
				}
			}
		}
	}
	b.mu.Unlock()
}

func (b *defaultMobileBackend) invalidateDeviceCache(deviceID, platform string) {
	key := strings.ToLower(strings.TrimSpace(deviceID))
	plat := strings.ToLower(strings.TrimSpace(platform))
	b.mu.Lock()
	defer b.mu.Unlock()
	if key != "" && b.deviceCache != nil {
		if entry, ok := b.deviceCache[key]; ok {
			if plat == "" {
				plat = entry.device.Platform
			}
			delete(b.deviceCache, key)
		}
	}
	switch plat {
	case "android":
		b.androidCache.updatedAt = time.Time{}
		b.androidCache.devices = nil
		if deviceID != "" && b.adbKeyboardState != nil {
			delete(b.adbKeyboardState, strings.TrimSpace(deviceID))
		}
	case "ios":
		b.iosCache.updatedAt = time.Time{}
		b.iosCache.devices = nil
	}
}

func (b *defaultMobileBackend) knownPlatformForDevice(deviceID string) string {
	key := strings.ToLower(strings.TrimSpace(deviceID))
	if key == "" {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.knownPlats[key]
}

func (b *defaultMobileBackend) capsForPlatformLocked(platform string) MobileCapabilities {
	switch platform {
	case "android":
		return b.androidCache.caps
	case "ios":
		return b.iosCache.caps
	default:
		return MobileCapabilities{}
	}
}

var adbDeviceNotFoundRE = regexp.MustCompile(`device\s+['"]?[^'"\s]+['"]?\s+not found`)

func isMobileDeviceOfflineError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "mobile ref ") || (strings.Contains(msg, "ref ") && strings.Contains(msg, " not found")) {
		return false
	}
	for _, pat := range []string{
		"device offline",
		"device is offline",
		"device not found",
		"no devices/emulators found",
		"device unauthorized",
		"device still authorizing",
		"unable to lookup in current state: shutdown",
		"invalid device:",
		"no devices are booted",
		"the device could not be found",
		"unable to find device",
		"device was not found",
		"device is not connected",
		"device disconnected",
		"error: closed",
	} {
		if strings.Contains(msg, pat) {
			return true
		}
	}
	return adbDeviceNotFoundRE.MatchString(msg)
}

func matchMobileDevice(devices []MobileDevice, wantID, wantPlat string) (MobileDevice, bool) {
	var pool []MobileDevice
	for _, d := range devices {
		if wantPlat != "" && wantPlat != "all" && d.Platform != wantPlat {
			continue
		}
		pool = append(pool, d)
	}
	if wantID != "" {
		lower := strings.ToLower(wantID)
		for _, d := range pool {
			if strings.EqualFold(d.DeviceID, wantID) || strings.ToLower(d.Name) == lower {
				return d, true
			}
		}
		for _, d := range pool {
			if strings.Contains(strings.ToLower(d.DeviceID), lower) || strings.Contains(strings.ToLower(d.Name), lower) {
				return d, true
			}
		}
		return MobileDevice{}, false
	}
	if len(pool) == 1 {
		return pool[0], true
	}
	return MobileDevice{}, false
}

func (b *defaultMobileBackend) resolveDeviceFromCache(wantID, wantPlat string, now time.Time) (MobileDevice, MobileCapabilities, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if wantID != "" {
		lower := strings.ToLower(wantID)
		if entry, ok := b.deviceCache[lower]; ok {
			if now.Sub(entry.lastUsed) < mobileDeviceCacheTTL &&
				(wantPlat == "" || wantPlat == "all" || entry.device.Platform == wantPlat) {
				return entry.device, entry.caps, true
			}
		}
		var nameMatches []mobileCachedDevice
		for _, entry := range b.deviceCache {
			if now.Sub(entry.lastUsed) >= mobileDeviceCacheTTL {
				continue
			}
			if wantPlat != "" && wantPlat != "all" && entry.device.Platform != wantPlat {
				continue
			}
			if strings.ToLower(entry.device.Name) == lower {
				nameMatches = append(nameMatches, entry)
			}
		}
		if len(nameMatches) == 1 {
			return nameMatches[0].device, nameMatches[0].caps, true
		}
	}

	androidFresh := !b.androidCache.updatedAt.IsZero() && now.Sub(b.androidCache.updatedAt) < mobilePlatformCacheTTL
	iosFresh := !b.iosCache.updatedAt.IsZero() && now.Sub(b.iosCache.updatedAt) < mobilePlatformCacheTTL

	switch wantPlat {
	case "android":
		if !androidFresh {
			return MobileDevice{}, MobileCapabilities{}, false
		}
		if dev, ok := matchMobileDevice(b.androidCache.devices, wantID, "android"); ok {
			return dev, b.androidCache.caps, true
		}
		return MobileDevice{}, MobileCapabilities{}, false

	case "ios":
		if !iosFresh {
			return MobileDevice{}, MobileCapabilities{}, false
		}
		if dev, ok := matchMobileDevice(b.iosCache.devices, wantID, "ios"); ok {
			return dev, b.iosCache.caps, true
		}
		return MobileDevice{}, MobileCapabilities{}, false

	default:
		if wantID != "" {
			var combined []MobileDevice
			if androidFresh {
				combined = append(combined, b.androidCache.devices...)
			}
			if iosFresh {
				combined = append(combined, b.iosCache.devices...)
			}
			if len(combined) == 0 {
				return MobileDevice{}, MobileCapabilities{}, false
			}
			lower := strings.ToLower(wantID)
			for _, d := range combined {
				if strings.EqualFold(d.DeviceID, wantID) || strings.ToLower(d.Name) == lower {
					return d, b.capsForPlatformLocked(d.Platform), true
				}
			}
			if androidFresh && iosFresh {
				for _, d := range combined {
					if strings.Contains(strings.ToLower(d.DeviceID), lower) || strings.Contains(strings.ToLower(d.Name), lower) {
						return d, b.capsForPlatformLocked(d.Platform), true
					}
				}
			}
			return MobileDevice{}, MobileCapabilities{}, false
		}
		if !androidFresh || !iosFresh {
			return MobileDevice{}, MobileCapabilities{}, false
		}
		combined := make([]MobileDevice, 0, len(b.androidCache.devices)+len(b.iosCache.devices))
		combined = append(combined, b.androidCache.devices...)
		combined = append(combined, b.iosCache.devices...)
		if len(combined) == 1 {
			d := combined[0]
			return d, b.capsForPlatformLocked(d.Platform), true
		}
		return MobileDevice{}, MobileCapabilities{}, false
	}
}

func (b *defaultMobileBackend) resolveDevice(ctx context.Context, deviceID, platform, wdaURL string) (MobileDevice, MobileCapabilities, error) {
	wantID := strings.TrimSpace(deviceID)
	wantPlat := strings.ToLower(strings.TrimSpace(platform))
	wantWDA := strings.TrimSpace(wdaURL)
	now := b.nowTime()

	// Fast path: reuse per-device sliding-TTL cache (60s) and per-platform list caches (60s).
	if wantWDA == "" || wantPlat == "android" {
		if dev, caps, ok := b.resolveDeviceFromCache(wantID, wantPlat, now); ok {
			return dev, caps, nil
		}
	}

	// Narrow refresh scope: explicit platform or known device_id refreshes only its platform
	// so known Android devices never trigger xcrun devicectl / Swift list_windows.
	refreshPlatform := wantPlat
	if refreshPlatform == "" || refreshPlatform == "all" {
		if wantID != "" {
			if known := b.knownPlatformForDevice(wantID); known != "" {
				if known == "ios" || wantWDA == "" {
					refreshPlatform = known
				}
			}
		}
	}
	if refreshPlatform == "" {
		refreshPlatform = "all"
	}

	listed, err := b.ListDevices(ctx, MobileListRequest{
		Platform:       refreshPlatform,
		IncludeOffline: false,
		WDAURL:         wdaURL,
	})
	if err != nil {
		return MobileDevice{}, MobileCapabilities{}, err
	}
	if dev, ok := matchMobileDevice(listed.Devices, wantID, wantPlat); ok {
		return dev, listed.Capabilities, nil
	}
	if wantID != "" {
		return MobileDevice{}, listed.Capabilities, fmt.Errorf("active mobile device %q not found; call mobile_list_devices to inspect connected devices", wantID)
	}
	if len(listed.Devices) == 0 {
		return MobileDevice{}, listed.Capabilities, errors.New("no active Android or iOS devices found; boot an emulator/simulator or connect a device and call mobile_list_devices")
	}
	var names []string
	for _, d := range listed.Devices {
		names = append(names, fmt.Sprintf("%s (%s %s: %s)", d.DeviceID, d.Platform, d.Kind, d.Name))
	}
	return MobileDevice{}, listed.Capabilities, fmt.Errorf("multiple active mobile devices found; pass device_id: %s", strings.Join(names, ", "))
}

// ── UI Tree Inspection ───────────────────────────────────────────────────────

func (b *defaultMobileBackend) Inspect(ctx context.Context, req MobileInspectRequest) (MobileInspectResult, error) {
	return b.inspectWithOptions(ctx, req, true)
}

func (b *defaultMobileBackend) inspectWithOptions(ctx context.Context, req MobileInspectRequest, recordSnapshot bool) (MobileInspectResult, error) {
	dev, caps, err := b.resolveDevice(ctx, req.DeviceID, req.Platform, req.WDAURL)
	if err != nil {
		return MobileInspectResult{}, err
	}
	maxNodes := req.MaxNodes
	if maxNodes <= 0 {
		maxNodes = 150
	} else if maxNodes > 400 {
		maxNodes = 400
	}
	query := strings.ToLower(strings.TrimSpace(req.Query))

	var res MobileInspectResult
	switch dev.Platform {
	case "android":
		res, err = b.inspectAndroidWithSparseFallback(ctx, dev, caps, query, req.InteractiveOnly, maxNodes, recordSnapshot)
	case "ios":
		res, err = b.inspectIOS(ctx, dev, caps, query, req.InteractiveOnly, maxNodes, recordSnapshot)
	default:
		return MobileInspectResult{}, fmt.Errorf("unsupported mobile platform %q", dev.Platform)
	}
	if err != nil {
		if isMobileDeviceOfflineError(err) {
			b.invalidateDeviceCache(dev.DeviceID, dev.Platform)
		}
		return MobileInspectResult{}, err
	}
	b.touchCachedDevice(dev.DeviceID)

	if req.OCRFallback && (res.NodeCount == 0 || (query == "" && isSparseCanvasNodes(res.Nodes))) {
		if b.cua == nil {
			res.OCRError = mobileOCRUnavailableMsg
		} else if img, _, cerr := b.captureMobileImage(ctx, dev, caps); cerr != nil {
			res.OCRError = "capture for OCR failed: " + cerr.Error()
		} else if elems, engine, oerr := b.runHostOCR(ctx, img, nil, req.OCRLanguages); oerr != nil {
			res.OCRError = oerr.Error()
		} else {
			if recordSnapshot {
				b.mergeOCRRefs(dev.DeviceID, dev.Platform, elems)
			}
			res.OCREngine = engine
			res.OCRElements = filterMobileOCRElements(elems, query)
			if res.OCRElements == nil {
				res.OCRElements = []MobileOCRElement{}
			}
			res.Hint = strings.TrimSpace(res.Hint + " OCR fallback returned text boxes as ocr_elements (t1, t2...); use mobile_act(ref='t1') or mobile_act(action='tap', ocr_text='...').")
		}
	}
	return res, nil
}

// countMeaningfulMobileNodes counts nodes that carry real semantics (text, description,
// editable fields, or identified interactive controls).
func countMeaningfulMobileNodes(nodes []MobileNode) int {
	n := 0
	for _, node := range nodes {
		if strings.TrimSpace(node.Text) != "" || strings.TrimSpace(node.Description) != "" || node.Editable ||
			(strings.TrimSpace(node.ResourceID) != "" && (node.Clickable || node.Scrollable)) {
			n++
		}
	}
	return n
}

// inspectAndroidWithSparseFallback prefers Google Android CLI `layout`, but transparently
// retries uiautomator when the CLI errors or returns a sparse canvas (mini-programs / WebViews),
// keeping whichever tree carries more meaningful nodes. Exactly one snapshot is recorded.
func (b *defaultMobileBackend) inspectAndroidWithSparseFallback(ctx context.Context, dev MobileDevice, caps MobileCapabilities, query string, interactiveOnly bool, maxNodes int, recordSnapshot bool) (MobileInspectResult, error) {
	var (
		res MobileInspectResult
		err error
	)
	useCLI := caps.AndroidCLIPath != "" && dev.Kind != "apksim" && !b.isDroidsimDevice(ctx, caps.ADBPath, dev.DeviceID)
	if useCLI {
		cliRes, cliErr := b.inspectAndroidWithCLI(ctx, dev, caps.AndroidCLIPath, caps.ADBPath, query, interactiveOnly, maxNodes, false)
		switch {
		case cliErr != nil:
			res, err = b.inspectAndroid(ctx, dev, caps.ADBPath, query, interactiveOnly, maxNodes, false)
		case query == "" && isSparseCanvasNodes(cliRes.Nodes):
			res = cliRes
			if uiRes, uiErr := b.inspectAndroid(ctx, dev, caps.ADBPath, query, interactiveOnly, maxNodes, false); uiErr == nil &&
				countMeaningfulMobileNodes(uiRes.Nodes) > countMeaningfulMobileNodes(cliRes.Nodes) {
				res = uiRes
				if res.CurrentApp == "" {
					res.CurrentApp = cliRes.CurrentApp
				}
			}
		default:
			res = cliRes
		}
	} else {
		res, err = b.inspectAndroid(ctx, dev, caps.ADBPath, query, interactiveOnly, maxNodes, false)
	}
	if err != nil {
		return MobileInspectResult{}, err
	}
	if recordSnapshot {
		res.Snapshot = b.storeMobileSnapshot(dev.DeviceID, dev.Platform, res.Nodes, nil, 0)
	}
	return res, nil
}

func (b *defaultMobileBackend) inspectAndroid(ctx context.Context, dev MobileDevice, adbPath, query string, interactiveOnly bool, maxNodes int, recordSnapshot ...bool) (MobileInspectResult, error) {
	if adbPath == "" {
		return MobileInspectResult{}, errors.New("adb binary not found")
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	xmlBytes, _, err := b.runner.Run(cmdCtx, nil, adbPath, "-s", dev.DeviceID, "exec-out", "uiautomator", "dump", "/dev/tty")
	if err != nil || !bytes.Contains(xmlBytes, []byte("<hierarchy")) {
		// Fallback for older Android ROMs that do not support /dev/tty streaming.
		const remotePath = "/data/local/tmp/gbx_ui.xml"
		if _, stderr, dumpErr := b.runner.Run(cmdCtx, nil, adbPath, "-s", dev.DeviceID, "shell", "uiautomator", "dump", remotePath); dumpErr != nil {
			return MobileInspectResult{}, fmt.Errorf("adb uiautomator dump failed: %v (%s)", dumpErr, strings.TrimSpace(string(stderr)))
		}
		xmlBytes, _, err = b.runner.Run(cmdCtx, nil, adbPath, "-s", dev.DeviceID, "exec-out", "cat", remotePath)
		_, _, _ = b.runner.Run(cmdCtx, nil, adbPath, "-s", dev.DeviceID, "shell", "rm", "-f", remotePath)
		if err != nil {
			return MobileInspectResult{}, fmt.Errorf("adb read uiautomator XML failed: %w", err)
		}
	}

	nodes, devW, devH, truncated, err := parseAndroidUIHierarchyXML(xmlBytes, query, interactiveOnly, maxNodes)
	if err != nil {
		return MobileInspectResult{}, err
	}
	if devW == 0 || devH == 0 {
		devW, devH = b.getAndroidScreenSize(ctx, adbPath, dev.DeviceID)
	} else {
		b.rememberDeviceSize(dev.DeviceID, devW, devH)
	}
	var snapID int
	if len(recordSnapshot) == 0 || recordSnapshot[0] {
		snapID = b.storeMobileSnapshot(dev.DeviceID, dev.Platform, nodes, nil, 0)
	}
	hint := ""
	if query == "" && isSparseCanvasNodes(nodes) {
		hint = "Sparse Accessibility tree (likely an OpenGL/Unity game canvas or WebView). Prefer mobile_screenshot(detect_visual=true) to auto-label clickable visual refs (v1, v2...) or mobile_screenshot(grid=true, format='jpeg') with stateful mobile_act actions (touch_down, touch_move with dx/dy, touch_up, touch_path) for precise visual control, or mobile_inspect(ocr_fallback=true) / mobile_screenshot(ocr=true) for host-OCR text boxes (t1, t2...) usable via mobile_act(ref='t1') or mobile_act(action='tap', ocr_text='...')."
	}
	currentApp := ""
	if dev.Kind != "apksim" && !b.isDroidsimDevice(ctx, adbPath, dev.DeviceID) {
		focusCtx, focusCancel := context.WithTimeout(ctx, 2*time.Second)
		if focusOut, _, ferr := b.runner.Run(focusCtx, nil, adbPath, "-s", dev.DeviceID, "shell", "dumpsys window displays 2>/dev/null | grep -m 2 -E 'mCurrentFocus|mFocusedApp' || true"); ferr == nil {
			currentApp = parseAndroidCurrentApp(string(focusOut))
		}
		focusCancel()
	}
	return MobileInspectResult{
		Snapshot:     snapID,
		DeviceID:     dev.DeviceID,
		Platform:     "android",
		Backend:      "adb",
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

// isSparseCanvasNodes reports whether an Accessibility tree is too sparse to drive the UI
// (OpenGL/Unity canvases, WebViews, mini-programs): no nodes, no meaningful nodes, or only
// a couple of meaningful nodes drowned in anonymous filler boxes.
func isSparseCanvasNodes(nodes []MobileNode) bool {
	if len(nodes) == 0 {
		return true
	}
	meaningful := countMeaningfulMobileNodes(nodes)
	if meaningful == 0 {
		return true
	}
	return meaningful <= 2 && len(nodes)-meaningful >= 3
}

var androidBoundsRE = regexp.MustCompile(`\[(\d+),(\d+)\]\[(\d+),(\d+)\]`)

var androidContainerClasses = map[string]bool{
	"View":                   true,
	"ViewGroup":              true,
	"FrameLayout":            true,
	"LinearLayout":           true,
	"RelativeLayout":         true,
	"ConstraintLayout":       true,
	"CoordinatorLayout":      true,
	"ScrollView":             true,
	"HorizontalScrollView":   true,
	"NestedScrollView":       true,
	"RecyclerView":           true,
	"ListView":               true,
	"GridView":               true,
	"ViewPager":              true,
	"ViewPager2":             true,
	"DrawerLayout":           true,
	"ComposeView":            true,
	"AndroidComposeView":     true,
	"ActionBarOverlayLayout": true,
	"ContentFrameLayout":     true,
	"DecorView":              true,
}

func shortAndroidClass(full string) string {
	if idx := strings.LastIndex(full, "."); idx >= 0 && idx+1 < len(full) {
		return full[idx+1:]
	}
	return full
}

func parseAndroidBounds(raw string) ([4]float64, bool) {
	m := androidBoundsRE.FindStringSubmatch(raw)
	if len(m) != 5 {
		return [4]float64{}, false
	}
	x1, _ := strconv.Atoi(m[1])
	y1, _ := strconv.Atoi(m[2])
	x2, _ := strconv.Atoi(m[3])
	y2, _ := strconv.Atoi(m[4])
	w := x2 - x1
	h := y2 - y1
	if w <= 0 || h <= 0 {
		return [4]float64{}, false
	}
	return [4]float64{float64(x1), float64(y1), float64(w), float64(h)}, true
}

func parseAndroidUIHierarchyXML(raw []byte, query string, interactiveOnly bool, maxNodes int) ([]MobileNode, int, int, bool, error) {
	start := bytes.Index(raw, []byte("<hierarchy"))
	if start < 0 {
		start = bytes.Index(raw, []byte("<?xml"))
	}
	if start < 0 {
		return nil, 0, 0, false, errors.New("uiautomator output did not contain XML hierarchy")
	}
	end := bytes.LastIndex(raw, []byte("</hierarchy>"))
	if end >= start {
		raw = raw[start : end+len("</hierarchy>")]
	} else {
		raw = raw[start:]
	}

	dec := xml.NewDecoder(bytes.NewReader(raw))
	var nodes []MobileNode
	var devW, devH int
	var truncated bool
	depth := -1
	refCounter := 0

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, 0, false, fmt.Errorf("parse Android UI XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != "node" {
				continue
			}
			depth++
			attrs := make(map[string]string, len(t.Attr))
			for _, a := range t.Attr {
				attrs[a.Name.Local] = a.Value
			}
			box, ok := parseAndroidBounds(attrs["bounds"])
			if ok {
				right := int(box[0] + box[2])
				bottom := int(box[1] + box[3])
				if right > devW {
					devW = right
				}
				if bottom > devH {
					devH = bottom
				}
			}
			if !ok {
				continue
			}

			role := shortAndroidClass(attrs["class"])
			resID := strings.TrimSpace(attrs["resource-id"])
			text := truncateMobileText(attrs["text"], 180)
			desc := truncateMobileText(attrs["content-desc"], 180)
			isPassword := attrs["password"] == "true"
			if isPassword && text != "" {
				text = "[REDACTED]"
			}
			clickable := attrs["clickable"] == "true" || attrs["long-clickable"] == "true"
			editable := strings.Contains(role, "EditText") || attrs["editable"] == "true"
			scrollable := attrs["scrollable"] == "true"
			checkable := attrs["checkable"] == "true"
			focused := attrs["focused"] == "true"
			disabled := attrs["enabled"] == "false"

			hasLabel := text != "" || desc != ""
			isInteractive := clickable || editable || checkable || strings.Contains(role, "Button") || strings.Contains(role, "Switch") || strings.Contains(role, "CheckBox")
			isContainer := androidContainerClasses[role]

			keep := false
			if isInteractive {
				keep = !isContainer || hasLabel || resID != "" || clickable || editable
			} else if !interactiveOnly {
				keep = hasLabel || (scrollable && resID != "")
			}

			if keep && query != "" {
				hay := strings.ToLower(strings.Join([]string{role, resID, text, desc}, " "))
				if !strings.Contains(hay, query) {
					keep = false
				}
			}
			if !keep {
				continue
			}
			if len(nodes) >= maxNodes {
				truncated = true
				continue
			}
			refCounter++
			var checkedPtr *bool
			if checkable || attrs["checked"] == "true" {
				v := attrs["checked"] == "true"
				checkedPtr = &v
			}
			if desc == text {
				desc = ""
			}
			nodes = append(nodes, MobileNode{
				Ref:         fmt.Sprintf("e%d", refCounter),
				Role:        role,
				ResourceID:  resID,
				Text:        text,
				Description: desc,
				Clickable:   clickable,
				Editable:    editable,
				Scrollable:  scrollable,
				Checked:     checkedPtr,
				Focused:     focused,
				Disabled:    disabled,
				Secure:      isPassword,
				Box:         box,
				Depth:       depth,
			})
		case xml.EndElement:
			if t.Name.Local == "node" && depth >= 0 {
				depth--
			}
		}
	}
	if nodes == nil {
		nodes = []MobileNode{}
	}
	return nodes, devW, devH, truncated, nil
}

func (b *defaultMobileBackend) getAndroidScreenSize(ctx context.Context, adbPath, serial string) (int, int) {
	if agent := b.getLiveAndroidTouchClient(serial); agent != nil {
		qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		resp, err := agent.Command(qCtx, "DISPLAY")
		cancel()
		if err == nil {
			if w, h, _ := parseAgentDisplayTuple(resp); w > 0 && h > 0 {
				b.rememberDeviceSize(serial, w, h)
				return w, h
			}
		}
	}

	b.mu.Lock()
	if sz, ok := b.deviceSizes[serial]; ok && sz[0] > 0 && sz[1] > 0 {
		b.mu.Unlock()
		return sz[0], sz[1]
	}
	b.mu.Unlock()

	cmdCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var (
		out []byte
		err error
	)
	if b.isDroidsimDevice(ctx, adbPath, serial) {
		out, _, err = b.runner.Run(cmdCtx, nil, adbPath, "-s", serial, "shell", "wm", "size")
	} else {
		out, _, err = b.runner.Run(cmdCtx, nil, adbPath, "-s", serial, "shell", "wm size; dumpsys input 2>/dev/null | grep -m 1 -E 'SurfaceOrientation|mCurrentRotation' || true")
	}
	if err != nil {
		return 0, 0
	}
	text := string(out)
	var w, h int
	re := regexp.MustCompile(`(\d+)x(\d+)`)
	for _, line := range strings.Split(text, "\n") {
		if m := re.FindStringSubmatch(line); len(m) == 3 {
			pw, _ := strconv.Atoi(m[1])
			ph, _ := strconv.Atoi(m[2])
			if pw > 0 && ph > 0 {
				w, h = pw, ph
				if strings.Contains(strings.ToLower(line), "override") {
					break
				}
			}
		}
	}
	if rot, ok := parseAndroidRotation(text); ok && (rot == 1 || rot == 3) && w > 0 && h > 0 && w < h {
		w, h = h, w
	}
	if w > 0 && h > 0 {
		b.rememberDeviceSize(serial, w, h)
	}
	return w, h
}

// ── iOS Inspection (WDA -> idb -> DeviceHub/Simulator iOSContentGroup) ──────

func (b *defaultMobileBackend) inspectIOS(ctx context.Context, dev MobileDevice, caps MobileCapabilities, query string, interactiveOnly bool, maxNodes int, recordSnapshot ...bool) (MobileInspectResult, error) {
	rec := len(recordSnapshot) == 0 || recordSnapshot[0]
	// Tier 1: WebDriverAgent (supports both physical iOS & Simulator).
	if caps.WDAURL != "" {
		return b.inspectWDA(ctx, dev, caps.WDAURL, query, interactiveOnly, maxNodes, rec)
	}
	// Tier 2: Facebook open-source idb (Simulator, 100% headless).
	if dev.Kind == "simulator" && caps.IDBAvailable {
		if res, err := b.inspectIDB(ctx, dev, b.lookupIDBPath(), query, interactiveOnly, maxNodes, rec); err == nil {
			return res, nil
		}
	}
	// Tier 3: Zero-dependency macOS Xcode DeviceHub / Simulator iOSContentGroup bridge.
	if dev.Kind == "simulator" && b.cua != nil && runtime.GOOS == "darwin" {
		return b.inspectIOSSimulatorHost(ctx, dev, caps, query, interactiveOnly, maxNodes, rec)
	}
	// Physical iOS without WDA: visual-only guidance.
	return MobileInspectResult{
		DeviceID: dev.DeviceID,
		Platform: "ios",
		Backend:  dev.Backend,
		Hint:     "Physical iOS Accessibility tree inspection requires WebDriverAgent (set wda_url or GBX_WDA_URL). You can still use mobile_screenshot and mobile_act(action='launch_app') via devicectl, or control the device visually through macOS iPhone Mirroring.",
		Nodes:    []MobileNode{},
	}, nil
}

func (b *defaultMobileBackend) inspectWDA(ctx context.Context, dev MobileDevice, wdaURL, query string, interactiveOnly bool, maxNodes int, recordSnapshot ...bool) (MobileInspectResult, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, wdaURL+"/source", nil)
	if err != nil {
		return MobileInspectResult{}, err
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return MobileInspectResult{}, fmt.Errorf("WDA /source failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return MobileInspectResult{}, err
	}
	var envelope struct {
		Value string `json:"value"`
	}
	xmlBytes := body
	if json.Unmarshal(body, &envelope) == nil && envelope.Value != "" {
		xmlBytes = []byte(envelope.Value)
	}
	nodes, devW, devH, truncated, err := parseWDAHierarchyXML(xmlBytes, query, interactiveOnly, maxNodes)
	if err != nil {
		return MobileInspectResult{}, err
	}
	if devW > 0 && devH > 0 {
		b.rememberDeviceSize(dev.DeviceID, devW, devH)
	}
	var snapID int
	if len(recordSnapshot) == 0 || recordSnapshot[0] {
		snapID = b.storeMobileSnapshot(dev.DeviceID, "ios", nodes, nil, 0)
	}
	return MobileInspectResult{
		Snapshot:     snapID,
		DeviceID:     dev.DeviceID,
		Platform:     "ios",
		Backend:      "wda",
		DeviceWidth:  devW,
		DeviceHeight: devH,
		NodeCount:    len(nodes),
		Truncated:    truncated,
		Nodes:        nodes,
	}, nil
}

var wdaContainerTypes = map[string]bool{
	"Application":    true,
	"Window":         true,
	"Other":          true,
	"ScrollView":     true,
	"CollectionView": true,
	"Table":          true,
	"NavigationBar":  true,
	"Toolbar":        true,
	"LayoutArea":     true,
	"LayoutItem":     true,
	"Group":          true,
}

func parseWDAHierarchyXML(raw []byte, query string, interactiveOnly bool, maxNodes int) ([]MobileNode, int, int, bool, error) {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var nodes []MobileNode
	var devW, devH int
	var truncated bool
	depth := -1
	refCounter := 0

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, 0, false, fmt.Errorf("parse WDA XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "AppiumAUT" {
				continue
			}
			depth++
			role := strings.TrimPrefix(t.Name.Local, "XCUIElementType")
			attrs := make(map[string]string, len(t.Attr))
			for _, a := range t.Attr {
				attrs[a.Name.Local] = a.Value
			}
			x, _ := strconv.ParseFloat(attrs["x"], 64)
			y, _ := strconv.ParseFloat(attrs["y"], 64)
			w, _ := strconv.ParseFloat(attrs["width"], 64)
			h, _ := strconv.ParseFloat(attrs["height"], 64)
			if role == "Application" || role == "Window" {
				if int(w) > devW {
					devW = int(w)
				}
				if int(h) > devH {
					devH = int(h)
				}
			}
			if attrs["visible"] == "false" || w <= 0 || h <= 0 {
				continue
			}
			isSecure := role == "SecureTextField"
			label := truncateMobileText(attrs["label"], 180)
			name := truncateMobileText(attrs["name"], 180)
			val := truncateMobileText(attrs["value"], 180)
			if isSecure {
				val = "[REDACTED]"
			}
			enabled := attrs["enabled"] != "false"
			editable := !isSecure && (role == "TextField" || role == "TextView" || role == "SearchField")
			clickable := role == "Button" || role == "Cell" || role == "Link" || role == "Switch" || role == "Tab" || role == "SegmentedControl" || editable || isSecure
			isContainer := wdaContainerTypes[role]
			hasLabel := label != "" || name != "" || val != ""

			keep := false
			if clickable {
				keep = true
			} else if !interactiveOnly && !isContainer && hasLabel {
				keep = true
			}
			if keep && query != "" {
				hay := strings.ToLower(strings.Join([]string{role, name, label, val}, " "))
				if !strings.Contains(hay, query) {
					keep = false
				}
			}
			if !keep {
				continue
			}
			if len(nodes) >= maxNodes {
				truncated = true
				continue
			}
			refCounter++
			text := label
			if text == "" {
				text = name
			}
			desc := ""
			if name != "" && name != text {
				desc = name
			}
			nodes = append(nodes, MobileNode{
				Ref:         fmt.Sprintf("e%d", refCounter),
				Role:        role,
				Text:        text,
				Description: desc,
				Value:       val,
				Clickable:   clickable,
				Editable:    editable,
				Disabled:    !enabled,
				Secure:      isSecure,
				Box:         [4]float64{round1(x), round1(y), round1(w), round1(h)},
				Depth:       depth,
			})
		case xml.EndElement:
			if t.Name.Local != "AppiumAUT" && depth >= 0 {
				depth--
			}
		}
	}
	if nodes == nil {
		nodes = []MobileNode{}
	}
	return nodes, devW, devH, truncated, nil
}

func (b *defaultMobileBackend) inspectIDB(ctx context.Context, dev MobileDevice, idbPath, query string, interactiveOnly bool, maxNodes int, recordSnapshot ...bool) (MobileInspectResult, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, stderr, err := b.runner.Run(cmdCtx, nil, idbPath, "ui", "describe-all", "--udid", dev.DeviceID, "--json")
	if err != nil {
		return MobileInspectResult{}, fmt.Errorf("idb describe-all failed: %v (%s)", err, strings.TrimSpace(string(stderr)))
	}
	var items []struct {
		AXLabel    string `json:"AXLabel"`
		AXValue    string `json:"AXValue"`
		AXUniqueID string `json:"AXUniqueId"`
		Type       string `json:"type"`
		Title      string `json:"title"`
		Enabled    *bool  `json:"enabled"`
		Frame      struct {
			X      float64 `json:"x"`
			Y      float64 `json:"y"`
			Width  float64 `json:"width"`
			Height float64 `json:"height"`
		} `json:"frame"`
	}
	if err := json.Unmarshal(out, &items); err != nil {
		return MobileInspectResult{}, err
	}
	nodes := []MobileNode{}
	var devW, devH int
	var truncated bool
	refCounter := 0
	for _, it := range items {
		if int(it.Frame.X+it.Frame.Width) > devW {
			devW = int(it.Frame.X + it.Frame.Width)
		}
		if int(it.Frame.Y+it.Frame.Height) > devH {
			devH = int(it.Frame.Y + it.Frame.Height)
		}
		if it.Frame.Width <= 0 || it.Frame.Height <= 0 {
			continue
		}
		role := strings.TrimSpace(it.Type)
		isSecure := strings.Contains(strings.ToLower(role), "secure")
		text := truncateMobileText(firstNonEmptyStr(it.AXLabel, it.Title), 180)
		val := truncateMobileText(it.AXValue, 180)
		if isSecure {
			val = "[REDACTED]"
		}
		editable := !isSecure && (role == "TextField" || role == "TextArea" || role == "SearchField")
		clickable := role == "Button" || role == "Link" || role == "Cell" || role == "Switch" || editable || isSecure
		if interactiveOnly && !clickable {
			continue
		}
		if !clickable && text == "" && val == "" {
			continue
		}
		if query != "" {
			hay := strings.ToLower(strings.Join([]string{role, it.AXUniqueID, text, val}, " "))
			if !strings.Contains(hay, query) {
				continue
			}
		}
		if len(nodes) >= maxNodes {
			truncated = true
			break
		}
		refCounter++
		nodes = append(nodes, MobileNode{
			Ref:        fmt.Sprintf("e%d", refCounter),
			Role:       role,
			ResourceID: it.AXUniqueID,
			Text:       text,
			Value:      val,
			Clickable:  clickable,
			Editable:   editable,
			Disabled:   it.Enabled != nil && !*it.Enabled,
			Secure:     isSecure,
			Box:        [4]float64{round1(it.Frame.X), round1(it.Frame.Y), round1(it.Frame.Width), round1(it.Frame.Height)},
		})
	}
	if devW > 0 && devH > 0 {
		b.rememberDeviceSize(dev.DeviceID, devW, devH)
	}
	var snapID int
	if len(recordSnapshot) == 0 || recordSnapshot[0] {
		snapID = b.storeMobileSnapshot(dev.DeviceID, "ios", nodes, nil, 0)
	}
	return MobileInspectResult{
		Snapshot:     snapID,
		DeviceID:     dev.DeviceID,
		Platform:     "ios",
		Backend:      "simctl+idb",
		DeviceWidth:  devW,
		DeviceHeight: devH,
		NodeCount:    len(nodes),
		Truncated:    truncated,
		Nodes:        nodes,
	}, nil
}

func (b *defaultMobileBackend) findMacWindow(ctx context.Context, bundleIDs []string, titleHint string, includeOffscreen bool) (*cuaWindowInfo, error) {
	if b.cua == nil {
		return nil, errors.New("macOS CUA backend unavailable")
	}
	raw, err := b.cua.Call(ctx, "list_windows", map[string]any{"include_offscreen": includeOffscreen})
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Windows []cuaWindowInfo `json:"windows"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	wantBundles := map[string]bool{}
	for _, id := range bundleIDs {
		wantBundles[strings.ToLower(id)] = true
	}
	titleLower := strings.ToLower(strings.TrimSpace(titleHint))
	var best *cuaWindowInfo
	bestScore := -1
	for i := range parsed.Windows {
		w := &parsed.Windows[i]
		if !wantBundles[strings.ToLower(w.BundleID)] {
			continue
		}
		if b.allowMacApp != nil && !b.allowMacApp(w.App, w.BundleName, w.BundleID) {
			continue
		}
		if w.Bounds.Width < 120 || w.Bounds.Height < 120 {
			continue
		}
		score := 0
		if w.IsOnScreen {
			score += 10
		}
		if titleLower != "" && strings.Contains(strings.ToLower(w.Title), titleLower) {
			score += 20
		}
		if w.Bounds.Width > 250 && w.Bounds.Height > 400 {
			score += 5
		}
		if score > bestScore {
			bestScore = score
			best = w
		}
	}
	return best, nil
}

func (b *defaultMobileBackend) ensureSimulatorHostWindow(ctx context.Context, dev MobileDevice, caps MobileCapabilities) (*cuaWindowInfo, error) {
	bundles := []string{"com.apple.dt.Devices", "com.apple.iphonesimulator"}
	if win, err := b.findMacWindow(ctx, bundles, dev.Name, true); err == nil && win != nil {
		return win, nil
	}
	if caps.SimulatorHostApp == "" {
		return nil, errors.New("neither Xcode DeviceHub.app nor Simulator.app was found on macOS")
	}
	// Open in background (-g) so we do not steal focus from the user's active window.
	args := []string{"-g", "-a", caps.SimulatorHostApp}
	if strings.Contains(caps.SimulatorHostApp, "Simulator.app") && dev.DeviceID != "" {
		args = append(args, "--args", "-CurrentDeviceUDID", dev.DeviceID)
	}
	openCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, _, _ = b.runner.Run(openCtx, nil, "/usr/bin/open", args...)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if win, err := b.findMacWindow(ctx, bundles, dev.Name, true); err == nil && win != nil {
			return win, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return nil, fmt.Errorf("simulator host app (%s) did not present a window for %s", filepath.Base(caps.SimulatorHostApp), dev.Name)
}

func (b *defaultMobileBackend) getIOSSimulatorScreenSize(ctx context.Context, dev MobileDevice) (int, int) {
	b.mu.Lock()
	if sz, ok := b.deviceSizes[dev.DeviceID]; ok && sz[0] > 0 && sz[1] > 0 {
		b.mu.Unlock()
		return sz[0], sz[1]
	}
	b.mu.Unlock()

	xcrun := b.lookupXcrunPath()
	if xcrun == "" {
		return 0, 0
	}
	pngBytes, err := b.captureSimctlPNG(ctx, xcrun, dev.DeviceID)
	if err != nil {
		return 0, 0
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(pngBytes))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0
	}
	b.rememberDeviceSize(dev.DeviceID, cfg.Width, cfg.Height)
	return cfg.Width, cfg.Height
}

func (b *defaultMobileBackend) inspectIOSSimulatorHost(ctx context.Context, dev MobileDevice, caps MobileCapabilities, query string, interactiveOnly bool, maxNodes int, recordSnapshot ...bool) (MobileInspectResult, error) {
	rec := len(recordSnapshot) == 0 || recordSnapshot[0]
	win, err := b.ensureSimulatorHostWindow(ctx, dev, caps)
	if err != nil {
		return MobileInspectResult{}, err
	}
	cuaParams := map[string]any{
		"window_id":        win.WindowID,
		"subrole_root":     "iOSContentGroup",
		"query":            query,
		"interactive_only": interactiveOnly,
		"max_nodes":        maxNodes,
		"max_depth":        20,
	}
	if !rec {
		cuaParams["record_snapshot"] = false
	} else {
		cuaParams["preserve_latest_refs"] = true
	}
	respRaw, err := b.cua.Call(ctx, "inspect", cuaParams)
	if err != nil {
		return MobileInspectResult{}, err
	}
	var parsed struct {
		Snapshot         int  `json:"snapshot"`
		SubroleRootFound bool `json:"subrole_root_found"`
		Truncated        bool `json:"truncated"`
		RootBounds       *struct {
			X      float64 `json:"x"`
			Y      float64 `json:"y"`
			Width  float64 `json:"width"`
			Height float64 `json:"height"`
		} `json:"root_bounds"`
		Nodes []struct {
			Ref         string    `json:"ref"`
			Role        string    `json:"role"`
			Title       string    `json:"title"`
			Description string    `json:"description"`
			Value       string    `json:"value"`
			Placeholder string    `json:"placeholder"`
			Disabled    bool      `json:"disabled"`
			Focused     bool      `json:"focused"`
			Editable    bool      `json:"editable"`
			Secure      bool      `json:"secure"`
			Actions     []string  `json:"actions"`
			Box         []float64 `json:"box"`
			Depth       int       `json:"depth"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(respRaw, &parsed); err != nil {
		return MobileInspectResult{}, err
	}

	devW, devH := b.getIOSSimulatorScreenSize(ctx, dev)
	scaleX, scaleY := 1.0, 1.0
	if parsed.RootBounds != nil && parsed.RootBounds.Width > 0 && parsed.RootBounds.Height > 0 && devW > 0 && devH > 0 {
		sameOrientation := (devW >= devH) == (parsed.RootBounds.Width >= parsed.RootBounds.Height)
		if sameOrientation {
			scaleX = float64(devW) / parsed.RootBounds.Width
			scaleY = float64(devH) / parsed.RootBounds.Height
		} else {
			// Guard against distorted anisotropic scaling if iOS app rotated while host chrome remained portrait.
			minDev := float64(minInt(devW, devH))
			minRoot := math.Min(parsed.RootBounds.Width, parsed.RootBounds.Height)
			if minRoot > 0 {
				uniform := minDev / minRoot
				scaleX = uniform
				scaleY = uniform
			}
		}
	}

	nodes := make([]MobileNode, 0, len(parsed.Nodes))
	axRefs := make(map[string]string, len(parsed.Nodes))
	for i, n := range parsed.Nodes {
		ref := fmt.Sprintf("e%d", i+1)
		var box [4]float64
		if len(n.Box) == 4 {
			box = [4]float64{
				round1(n.Box[0] * scaleX),
				round1(n.Box[1] * scaleY),
				round1(n.Box[2] * scaleX),
				round1(n.Box[3] * scaleY),
			}
		}
		text := firstNonEmptyStr(n.Title, n.Description)
		desc := ""
		if n.Description != "" && n.Description != text {
			desc = n.Description
		}
		clickable := n.Editable || n.Secure
		for _, a := range n.Actions {
			if a == "AXPress" || a == "AXConfirm" {
				clickable = true
				break
			}
		}
		role := strings.TrimPrefix(n.Role, "AX")
		nodes = append(nodes, MobileNode{
			Ref:         ref,
			Role:        role,
			Text:        text,
			Description: desc,
			Value:       n.Value,
			Placeholder: n.Placeholder,
			Clickable:   clickable,
			Editable:    n.Editable,
			Focused:     n.Focused,
			Disabled:    n.Disabled,
			Secure:      n.Secure,
			Box:         box,
			Depth:       n.Depth,
		})
		if parsed.Snapshot > 0 && n.Ref != "" {
			axRefs[ref] = qualifySnapshotRef(parsed.Snapshot, n.Ref)
		}
	}

	var snapID int
	if rec {
		snapID = b.storeMobileSnapshot(dev.DeviceID, "ios", nodes, axRefs, win.WindowID)
	}
	hint := ""
	if !parsed.SubroleRootFound {
		hint = fmt.Sprintf("Simulator window (%s) did not expose iOSContentGroup; select %s in %s or use mobile_screenshot + mobile_act.", win.App, dev.Name, win.App)
	}
	return MobileInspectResult{
		Snapshot:     snapID,
		DeviceID:     dev.DeviceID,
		Platform:     "ios",
		Backend:      dev.Backend,
		DeviceWidth:  devW,
		DeviceHeight: devH,
		NodeCount:    len(nodes),
		Truncated:    parsed.Truncated,
		Hint:         hint,
		Nodes:        nodes,
	}, nil
}

func (b *defaultMobileBackend) resolveIOSCanvasRect(ctx context.Context, dev MobileDevice, caps MobileCapabilities) (*mobileHostRect, error) {
	if dev.Kind == "physical" {
		win, err := b.findMacWindow(ctx, []string{"com.apple.ScreenContinuity"}, "", false)
		if err != nil || win == nil {
			return nil, errors.New("physical iOS touch requires either WebDriverAgent (wda_url / GBX_WDA_URL) or an open macOS iPhone Mirroring window")
		}
		// Account for standard macOS titlebar (~28pt) on iPhone Mirroring window.
		titlebar := 28.0
		return &mobileHostRect{
			WindowID: win.WindowID,
			PID:      win.PID,
			App:      win.App,
			BundleID: win.BundleID,
			X:        win.Bounds.X,
			Y:        win.Bounds.Y + titlebar,
			Width:    win.Bounds.Width,
			Height:   math.Max(100, win.Bounds.Height-titlebar),
		}, nil
	}

	win, err := b.ensureSimulatorHostWindow(ctx, dev, caps)
	if err != nil {
		return nil, err
	}
	respRaw, err := b.cua.Call(ctx, "inspect", map[string]any{
		"window_id":       win.WindowID,
		"subrole_root":    "iOSContentGroup",
		"max_nodes":       10,
		"max_depth":       2,
		"record_snapshot": false,
	})
	if err == nil {
		var parsed struct {
			SubroleRootFound bool `json:"subrole_root_found"`
			RootBounds       *struct {
				X      float64 `json:"x"`
				Y      float64 `json:"y"`
				Width  float64 `json:"width"`
				Height float64 `json:"height"`
			} `json:"root_bounds"`
		}
		if json.Unmarshal(respRaw, &parsed) == nil && parsed.SubroleRootFound && parsed.RootBounds != nil && parsed.RootBounds.Width > 50 && parsed.RootBounds.Height > 50 {
			return &mobileHostRect{
				WindowID: win.WindowID,
				PID:      win.PID,
				App:      win.App,
				BundleID: win.BundleID,
				X:        parsed.RootBounds.X,
				Y:        parsed.RootBounds.Y,
				Width:    parsed.RootBounds.Width,
				Height:   parsed.RootBounds.Height,
			}, nil
		}
	}
	return nil, fmt.Errorf("could not locate iOS screen canvas inside %s (make sure %s is selected and visible in %s)", win.App, dev.Name, win.App)
}

// ── Screenshots (Silent Background Capture + Pure-Go Downscale) ──────────────

func (b *defaultMobileBackend) Screenshot(ctx context.Context, req MobileScreenshotRequest) (MobileScreenshotResult, error) {
	dev, caps, err := b.resolveDevice(ctx, req.DeviceID, req.Platform, req.WDAURL)
	if err != nil {
		return MobileScreenshotResult{}, err
	}
	res, err := b.screenshotResolved(ctx, dev, caps, req)
	if err != nil {
		if isMobileDeviceOfflineError(err) {
			b.invalidateDeviceCache(dev.DeviceID, dev.Platform)
		}
		return MobileScreenshotResult{}, err
	}
	b.touchCachedDevice(dev.DeviceID)
	return res, nil
}

func applyMobileScreenshotCoordSpace(req MobileScreenshotRequest) (MobileScreenshotRequest, error) {
	topSpace := strings.ToLower(strings.TrimSpace(req.CoordSpace))
	switch topSpace {
	case "", "device", "percent", "fraction":
	default:
		return req, fmt.Errorf("unsupported mobile_screenshot coord_space %q (expected 'device', 'percent', or 'fraction')", req.CoordSpace)
	}
	if topSpace != "" && req.Region != nil && strings.TrimSpace(req.Region.CoordSpace) == "" {
		rCopy := *req.Region
		rCopy.CoordSpace = topSpace
		req.Region = &rCopy
	}
	if topSpace != "" && len(req.SamplePoints) > 0 {
		pts := make([]MobileSamplePoint, len(req.SamplePoints))
		copy(pts, req.SamplePoints)
		for i := range pts {
			if strings.TrimSpace(pts[i].CoordSpace) == "" {
				pts[i].CoordSpace = topSpace
			}
		}
		req.SamplePoints = pts
	}
	if len(req.FindColors) > 0 {
		fcs := make([]MobileColorQuery, len(req.FindColors))
		copy(fcs, req.FindColors)
		for i := range fcs {
			qSpace := strings.ToLower(strings.TrimSpace(fcs[i].CoordSpace))
			switch qSpace {
			case "", "device", "percent", "fraction":
			default:
				return req, fmt.Errorf("unsupported find_colors[%d] coord_space %q (expected 'device', 'percent', or 'fraction')", i, fcs[i].CoordSpace)
			}
			if qSpace == "" {
				qSpace = topSpace
			}
			if qSpace != "" && fcs[i].Region != nil && strings.TrimSpace(fcs[i].Region.CoordSpace) == "" {
				rCopy := *fcs[i].Region
				rCopy.CoordSpace = qSpace
				fcs[i].Region = &rCopy
			}
		}
		req.FindColors = fcs
	}
	return req, nil
}

func (b *defaultMobileBackend) screenshotResolved(ctx context.Context, dev MobileDevice, caps MobileCapabilities, req MobileScreenshotRequest) (MobileScreenshotResult, error) {
	var err error
	req, err = applyMobileScreenshotCoordSpace(req)
	if err != nil {
		return MobileScreenshotResult{}, err
	}
	if strings.TrimSpace(req.OutputPath) != "" {
		cleanPath, err := validateSafeCUAOutputPath(req.OutputPath)
		if err != nil {
			return MobileScreenshotResult{}, err
		}
		req.OutputPath = cleanPath
	}
	if sf := strings.ToLower(strings.TrimSpace(req.SaveFormat)); sf != "" && sf != "png" && sf != "jpeg" {
		return MobileScreenshotResult{}, fmt.Errorf("invalid save_format %q (expected 'png' or 'jpeg')", req.SaveFormat)
	}
	maxDim := req.MaxDim
	if maxDim <= 0 {
		maxDim = 1280
	}
	if maxDim < 320 {
		maxDim = 320
	} else if maxDim > 2048 {
		maxDim = 2048
	}
	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format != "jpeg" {
		format = "png"
	}

	var rawPNG []byte
	var decodedImg image.Image
	var preVisualElems []MobileVisualElement
	var cleanSaveImg image.Image
	drawPreVisual := false
	backendName := dev.Backend

	switch dev.Platform {
	case "android":
		usedCLICV := false
		if req.DetectVisual && caps.AndroidCLIPath != "" && req.Region == nil && dev.Kind != "apksim" && !b.isDroidsimDevice(ctx, caps.ADBPath, dev.DeviceID) {
			// Always capture the clean, unannotated frame first so find_colors / OCR / save_temp never
			// see Android CLI's drawn "#N" boxes, and so we can re-draw handles as v1..vN.
			var cleanImg image.Image
			if cImg, cRaw, _, cerr := b.captureAndroidFrame(ctx, caps.ADBPath, dev.DeviceID); cerr == nil {
				if cImg != nil {
					cleanImg = cImg
				} else if dec, _, derr := image.Decode(bytes.NewReader(cRaw)); derr == nil {
					cleanImg = dec
				}
			}
			if cleanImg != nil {
				if _, cvElems, cvErr := b.captureAndroidCLIVisualAnnotated(ctx, dev, caps.AndroidCLIPath, req.MinRound); cvErr == nil {
					decodedImg = cleanImg
					preVisualElems = refineAndroidCLIVisualBoxes(cleanImg, cvElems)
					drawPreVisual = len(preVisualElems) > 0
					backendName = "android-cli+cv"
					usedCLICV = true
				} else {
					// CLI CV unavailable: reuse the clean frame with the pure-Go detector.
					decodedImg = cleanImg
					backendName = "adb"
					usedCLICV = true
				}
			}
		}
		if !usedCLICV {
			decodedImg, rawPNG, backendName, err = b.captureAndroidFrame(ctx, caps.ADBPath, dev.DeviceID)
			if err != nil {
				return MobileScreenshotResult{}, err
			}
		}

	case "ios":
		switch {
		case caps.WDAURL != "":
			rawPNG, err = b.captureWDAPNG(ctx, caps.WDAURL)
			if err != nil {
				return MobileScreenshotResult{}, err
			}
			backendName = "wda"
		case dev.Kind == "simulator":
			rawPNG, err = b.captureSimctlPNG(ctx, b.lookupXcrunPath(), dev.DeviceID)
			if err != nil {
				return MobileScreenshotResult{}, err
			}
			backendName = "simctl"
		default:
			// Physical iOS: try Xcode devicectl capture screenshot first (100% background).
			rawPNG, err = b.captureDevicectlPNG(ctx, b.lookupXcrunPath(), dev.DeviceID)
			if err == nil {
				backendName = "devicectl"
			} else if b.cua != nil {
				// Fallback to silent window capture of iPhone Mirroring (cropping 28pt titlebar to match resolveIOSCanvasRect),
				// routed through finalizeScreenshotImage so detect_visual, grid, find_colors, region, markers, and save_temp work.
				mirrorImg, merr := b.captureIOSMirroringImage(ctx, err)
				if merr != nil {
					return MobileScreenshotResult{}, merr
				}
				decodedImg = mirrorImg
				backendName = "mirroring"
			} else {
				return MobileScreenshotResult{}, err
			}
		}
	default:
		return MobileScreenshotResult{}, fmt.Errorf("unsupported mobile platform %q", dev.Platform)
	}

	var overlayNodes []MobileNode
	var overlaySnap int
	if req.Annotate {
		// Decode size first so inspect knows device dimensions even on first shot.
		if decodedImg != nil {
			bnds := decodedImg.Bounds()
			if bnds.Dx() > 0 && bnds.Dy() > 0 {
				b.rememberDeviceSize(dev.DeviceID, bnds.Dx(), bnds.Dy())
			}
		} else if cfg, derr := png.DecodeConfig(bytes.NewReader(rawPNG)); derr == nil && cfg.Width > 0 && cfg.Height > 0 {
			b.rememberDeviceSize(dev.DeviceID, cfg.Width, cfg.Height)
		}
		interactiveOnly := true
		if req.InteractiveOnly != nil {
			interactiveOnly = *req.InteractiveOnly
		}
		if insp, ierr := b.Inspect(ctx, MobileInspectRequest{
			DeviceID:        dev.DeviceID,
			Platform:        dev.Platform,
			Query:           req.Query,
			InteractiveOnly: interactiveOnly,
			MaxNodes:        100,
			WDAURL:          req.WDAURL,
		}); ierr == nil {
			overlayNodes = insp.Nodes
			overlaySnap = insp.Snapshot
		}
	}

	if decodedImg == nil {
		decodedImg, _, err = image.Decode(bytes.NewReader(rawPNG))
		if err != nil {
			return MobileScreenshotResult{}, fmt.Errorf("decode mobile screenshot: %w", err)
		}
	}

	extras := mobileShotExtras{DrawPreVisual: drawPreVisual, RawPNG: rawPNG}
	if req.OCR {
		ocrSrc := decodedImg
		if cleanSaveImg != nil {
			ocrSrc = cleanSaveImg
		}
		if elems, engine, oerr := b.runHostOCR(ctx, ocrSrc, req.Region, req.OCRLanguages); oerr != nil {
			extras.OCRError = oerr.Error()
		} else {
			if elems == nil {
				elems = []MobileOCRElement{}
			}
			extras.OCR = elems
			extras.OCREngine = engine
		}
	}

	return b.finalizeScreenshotImage(dev, backendName, decodedImg, cleanSaveImg, req, maxDim, format, overlaySnap, overlayNodes, preVisualElems, extras)
}

// mobileShotExtras carries optional overlays and raw lossless stream bytes computed before finalization.
type mobileShotExtras struct {
	DrawPreVisual bool
	RawPNG        []byte
	OCR           []MobileOCRElement
	OCREngine     string
	OCRError      string
}

func (b *defaultMobileBackend) finalizeScreenshotImage(dev MobileDevice, backendName string, decodedImg image.Image, cleanSaveImg image.Image, req MobileScreenshotRequest, maxDim int, format string, overlaySnap int, overlayNodes []MobileNode, preVisualElems []MobileVisualElement, extras ...mobileShotExtras) (MobileScreenshotResult, error) {
	var extra mobileShotExtras
	if len(extras) > 0 {
		extra = extras[0]
	}
	var (
		savedPath, savedMime, saveErr string
		savedW, savedH                int
	)
	if req.SaveTemp || strings.TrimSpace(req.OutputPath) != "" {
		saveSrc := decodedImg
		saveRaw := extra.RawPNG
		if cleanSaveImg != nil {
			saveSrc = cleanSaveImg
			saveRaw = nil
		}
		p, sm, sw, sh, serr := saveMobileFrame(dev.DeviceID, req.OutputPath, req.SaveFormat, saveSrc, saveRaw)
		if serr != nil {
			saveErr = serr.Error()
		} else {
			savedPath, savedMime, savedW, savedH = p, sm, sw, sh
		}
	}

	showTouches := true
	if req.ShowTouches != nil {
		showTouches = *req.ShowTouches
	}
	touches := b.snapshotActiveTouches(dev.DeviceID, nil)

	res, meta, err := processMobileScreenshotImage(decodedImg, mobileScreenshotOpts{
		DeviceID:       dev.DeviceID,
		Platform:       dev.Platform,
		Backend:        backendName,
		MaxDim:         maxDim,
		Format:         format,
		Region:         req.Region,
		IncludeImage:   req.IncludeImage,
		SamplePoints:   req.SamplePoints,
		Annotate:       req.Annotate,
		DetectVisual:   req.DetectVisual,
		MinRound:       req.MinRound,
		PreVisualElems: preVisualElems,
		DrawPreVisual:  extra.DrawPreVisual,
		OCRElems:       extra.OCR,
		SnapID:         overlaySnap,
		Nodes:          overlayNodes,
		Grid:           req.Grid,
		GridStep:       req.GridStep,
		Markers:        req.Markers,
		Lines:          req.Lines,
		FindColors:     req.FindColors,
		ActiveTouches:  touches,
		ShowTouches:    showTouches,
	})
	if err != nil {
		return MobileScreenshotResult{}, err
	}
	res.SavedPath = savedPath
	res.SavedMimeType = savedMime
	res.SavedWidth = savedW
	res.SavedHeight = savedH
	res.SaveError = saveErr
	b.rememberDeviceSize(dev.DeviceID, meta.DeviceWidth, meta.DeviceHeight)
	b.rememberShot(dev.DeviceID, meta)
	if len(res.VisualElements) > 0 {
		b.mergeVisualRefs(dev.DeviceID, dev.Platform, res.VisualElements)
	}
	if extra.OCR != nil {
		res.OCREngine = extra.OCREngine
		b.mergeOCRRefs(dev.DeviceID, dev.Platform, res.OCRElements)
	}
	res.OCRError = extra.OCRError
	return res, nil
}

// captureAndroidFrame captures an Android frame using the fastest lossless channel:
// 1. USB / emulator: raw `adb exec-out screencap` (zero phone CPU compression)
// 2. Wi-Fi (or raw fallback): `adb exec-out "screencap | gzip -1"` (fast level-1 lossless stream)
// 3. Universal fallback: `adb exec-out screencap -p` (PNG)
func (b *defaultMobileBackend) captureAndroidFrame(ctx context.Context, adbPath, serial string) (image.Image, []byte, string, error) {
	if adbPath == "" {
		return nil, nil, "", errors.New("adb binary not found")
	}
	isDroidsim := b.isDroidsimDevice(ctx, adbPath, serial)
	if isFastRawScreencapSerial(serial) && !b.isRawScreencapBad(serial) {
		rawCtx, rawCancel := context.WithTimeout(ctx, 8*time.Second)
		rawOut, rawStderr, rawErr := b.runner.Run(rawCtx, nil, adbPath, "-s", serial, "exec-out", "screencap")
		rawCancel()
		if rawErr == nil {
			if rgba, ok := decodeAndroidRawScreencap(rawOut); ok {
				b.resetRawScreencapBad(serial)
				return rgba, nil, "adb+raw", nil
			}
		}
		b.recordRawScreencapFailure(ctx, serial, rawErr, rawStderr)
	}
	if !isDroidsim && !b.isGzipScreencapBad(serial) {
		gzCtx, gzCancel := context.WithTimeout(ctx, 10*time.Second)
		gzOut, gzStderr, gzErr := b.runner.Run(gzCtx, nil, adbPath, "-s", serial, "exec-out", "screencap | gzip -1")
		gzCancel()
		if gzErr == nil {
			if rgba, ok := decodeAndroidRawGzipScreencap(gzOut); ok {
				b.resetGzipScreencapBad(serial)
				return rgba, nil, "adb+raw-gzip", nil
			}
		}
		b.recordGzipScreencapFailure(ctx, serial, gzErr, gzStderr)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	out, stderr, err := b.runner.Run(cmdCtx, nil, adbPath, "-s", serial, "exec-out", "screencap", "-p")
	if err != nil || len(out) < 8 {
		return nil, nil, "", fmt.Errorf("adb screencap failed: %v (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return nil, out, "adb", nil
}

// captureMobileImage captures a decoded full-resolution frame for visual waiting / analysis.
func (b *defaultMobileBackend) captureMobileImage(ctx context.Context, dev MobileDevice, caps MobileCapabilities) (image.Image, string, error) {
	switch dev.Platform {
	case "android":
		img, rawPNG, backendName, err := b.captureAndroidFrame(ctx, caps.ADBPath, dev.DeviceID)
		if err != nil {
			return nil, "", err
		}
		if img != nil {
			return img, backendName, nil
		}
		dec, _, err := image.Decode(bytes.NewReader(rawPNG))
		if err != nil {
			return nil, "", err
		}
		return dec, backendName, nil
	case "ios":
		var (
			rawPNG      []byte
			backendName string
			err         error
		)
		switch {
		case caps.WDAURL != "":
			rawPNG, err = b.captureWDAPNG(ctx, caps.WDAURL)
			backendName = "wda"
		case dev.Kind == "simulator":
			rawPNG, err = b.captureSimctlPNG(ctx, b.lookupXcrunPath(), dev.DeviceID)
			backendName = "simctl"
		default:
			rawPNG, err = b.captureDevicectlPNG(ctx, b.lookupXcrunPath(), dev.DeviceID)
			backendName = "devicectl"
			if err != nil && b.cua != nil {
				if mirrorImg, merr := b.captureIOSMirroringImage(ctx, err); merr == nil {
					return mirrorImg, "mirroring", nil
				}
			}
		}
		if err != nil {
			return nil, "", err
		}
		dec, _, err := image.Decode(bytes.NewReader(rawPNG))
		if err != nil {
			return nil, "", err
		}
		return dec, backendName, nil
	default:
		return nil, "", fmt.Errorf("unsupported mobile platform %q", dev.Platform)
	}
}

func (b *defaultMobileBackend) captureIOSMirroringImage(ctx context.Context, devicectlErr error) (image.Image, error) {
	win, werr := b.findMacWindow(ctx, []string{"com.apple.ScreenContinuity"}, "", false)
	if werr != nil || win == nil {
		if devicectlErr != nil {
			return nil, fmt.Errorf("devicectl screenshot failed (%v) and iPhone Mirroring window is not visible", devicectlErr)
		}
		return nil, errors.New("iPhone Mirroring window is not visible")
	}
	const titlebar = 28.0
	shotParams := map[string]any{
		"window_id": win.WindowID,
		"max_dim":   2048,
		"format":    "png",
	}
	if win.Bounds.Width > 0 && win.Bounds.Height > titlebar+100 {
		shotParams["region"] = map[string]any{
			"x":      0.0,
			"y":      titlebar,
			"width":  win.Bounds.Width,
			"height": win.Bounds.Height - titlebar,
		}
	}
	shotRaw, serr := b.cua.Call(ctx, "screenshot", shotParams)
	if serr != nil {
		return nil, serr
	}
	var wShot struct {
		ImageBase64 string `json:"image_base64"`
	}
	if uerr := json.Unmarshal(shotRaw, &wShot); uerr != nil {
		return nil, uerr
	}
	if strings.TrimSpace(wShot.ImageBase64) == "" {
		return nil, errors.New("iPhone Mirroring window screenshot returned empty image_base64")
	}
	rawBytes, derr := base64.StdEncoding.DecodeString(wShot.ImageBase64)
	if derr != nil {
		return nil, fmt.Errorf("decode iPhone Mirroring screenshot base64: %w", derr)
	}
	img, _, derr := image.Decode(bytes.NewReader(rawBytes))
	if derr != nil {
		return nil, fmt.Errorf("decode iPhone Mirroring screenshot image: %w", derr)
	}
	return img, nil
}

func isImmediateScreencapUnsupported(err error, stderr []byte) bool {
	combined := strings.ToLower(strings.TrimSpace(string(stderr)))
	if err != nil {
		combined += " " + strings.ToLower(err.Error())
	}
	return strings.Contains(combined, "not found") ||
		strings.Contains(combined, "exit 127") ||
		strings.Contains(combined, "status 127") ||
		strings.Contains(combined, "inaccessible")
}

func updateScreencapCircuit(ctx context.Context, m map[string]screencapCircuitState, serial string, now time.Time, err error, stderr []byte) {
	if (ctx != nil && ctx.Err() != nil) || isMobileDeviceOfflineError(err) {
		return
	}
	st := m[serial]
	if isImmediateScreencapUnsupported(err, stderr) {
		st.strikes = 0
		st.disabledUntil = now.Add(mobileScreencapCooldown)
		m[serial] = st
		return
	}
	st.strikes++
	if st.strikes >= mobileScreencapMaxStrikes {
		st.strikes = 0
		st.disabledUntil = now.Add(mobileScreencapCooldown)
	}
	m[serial] = st
}

func (b *defaultMobileBackend) isRawScreencapBad(serial string) bool {
	now := b.nowTime()
	b.mu.Lock()
	defer b.mu.Unlock()
	st, ok := b.rawScreencapBad[serial]
	return ok && !st.disabledUntil.IsZero() && now.Before(st.disabledUntil)
}

func (b *defaultMobileBackend) markRawScreencapBad(serial string) {
	now := b.nowTime()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rawScreencapBad == nil {
		b.rawScreencapBad = map[string]screencapCircuitState{}
	}
	b.rawScreencapBad[serial] = screencapCircuitState{disabledUntil: now.Add(mobileScreencapCooldown)}
}

func (b *defaultMobileBackend) recordRawScreencapFailure(ctx context.Context, serial string, err error, stderr []byte) {
	now := b.nowTime()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rawScreencapBad == nil {
		b.rawScreencapBad = map[string]screencapCircuitState{}
	}
	updateScreencapCircuit(ctx, b.rawScreencapBad, serial, now, err, stderr)
}

func (b *defaultMobileBackend) resetRawScreencapBad(serial string) {
	b.mu.Lock()
	delete(b.rawScreencapBad, serial)
	b.mu.Unlock()
}

func (b *defaultMobileBackend) isGzipScreencapBad(serial string) bool {
	now := b.nowTime()
	b.mu.Lock()
	defer b.mu.Unlock()
	st, ok := b.gzipScreencapBad[serial]
	return ok && !st.disabledUntil.IsZero() && now.Before(st.disabledUntil)
}

func (b *defaultMobileBackend) markGzipScreencapBad(serial string) {
	now := b.nowTime()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.gzipScreencapBad == nil {
		b.gzipScreencapBad = map[string]screencapCircuitState{}
	}
	b.gzipScreencapBad[serial] = screencapCircuitState{disabledUntil: now.Add(mobileScreencapCooldown)}
}

func (b *defaultMobileBackend) recordGzipScreencapFailure(ctx context.Context, serial string, err error, stderr []byte) {
	now := b.nowTime()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.gzipScreencapBad == nil {
		b.gzipScreencapBad = map[string]screencapCircuitState{}
	}
	updateScreencapCircuit(ctx, b.gzipScreencapBad, serial, now, err, stderr)
}

func (b *defaultMobileBackend) resetGzipScreencapBad(serial string) {
	b.mu.Lock()
	delete(b.gzipScreencapBad, serial)
	b.mu.Unlock()
}

func (b *defaultMobileBackend) captureSimctlPNG(ctx context.Context, xcrun, udid string) ([]byte, error) {
	tmpFile, err := os.CreateTemp("", "gbx-sim-shot-*.png")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer func() { _ = os.Remove(tmpPath) }()

	cmdCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	_, stderr, err := b.runner.Run(cmdCtx, nil, xcrun, "simctl", "io", udid, "screenshot", "--type=png", tmpPath)
	if err != nil {
		return nil, fmt.Errorf("xcrun simctl screenshot failed: %v (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return os.ReadFile(tmpPath)
}

func (b *defaultMobileBackend) captureDevicectlPNG(ctx context.Context, xcrun, udid string) ([]byte, error) {
	tmpFile, err := os.CreateTemp("", "gbx-ios-shot-*.png")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer func() { _ = os.Remove(tmpPath) }()

	cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, stderr, err := b.runner.Run(cmdCtx, nil, xcrun, "devicectl", "device", "capture", "screenshot", "--device", udid, "--destination", tmpPath)
	if err != nil {
		return nil, fmt.Errorf("xcrun devicectl screenshot failed: %v (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return os.ReadFile(tmpPath)
}

func (b *defaultMobileBackend) captureWDAPNG(ctx context.Context, wdaURL string) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, wdaURL+"/screenshot", nil)
	if err != nil {
		return nil, err
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("WDA /screenshot failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	var env struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(body, &env); err != nil || env.Value == "" {
		return nil, errors.New("WDA /screenshot returned empty payload")
	}
	return base64.StdEncoding.DecodeString(env.Value)
}

type mobileScreenshotOpts struct {
	DeviceID       string
	Platform       string
	Backend        string
	MaxDim         int
	Format         string
	Region         *MobileRegion
	IncludeImage   *bool
	SamplePoints   []MobileSamplePoint
	Annotate       bool
	DetectVisual   bool
	MinRound       float64
	PreVisualElems []MobileVisualElement
	DrawPreVisual  bool               // draw PreVisualElems as v1..vN boxes (clean source frame)
	OCRElems       []MobileOCRElement // host OCR text boxes (t1..tN) in device pixels
	SnapID         int
	Nodes          []MobileNode
	Grid           bool
	GridStep       int
	Markers        []MobileMarker
	Lines          []MobileGuideLine
	FindColors     []MobileColorQuery
	ActiveTouches  []MobileActiveTouch
	ShowTouches    bool
}

func processMobileScreenshotBytes(raw []byte, deviceID, platform, backend string, maxDim int, format string, region *MobileRegion) (MobileScreenshotResult, mobileShotMeta, error) {
	return processMobileScreenshotBytesWithNodes(raw, deviceID, platform, backend, maxDim, format, region, false, 0, nil)
}

func processMobileScreenshotBytesWithNodes(raw []byte, deviceID, platform, backend string, maxDim int, format string, region *MobileRegion, annotate bool, snapID int, nodes []MobileNode) (MobileScreenshotResult, mobileShotMeta, error) {
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return MobileScreenshotResult{}, mobileShotMeta{}, fmt.Errorf("decode mobile screenshot: %w", err)
	}
	return processMobileScreenshotImage(img, mobileScreenshotOpts{
		DeviceID: deviceID,
		Platform: platform,
		Backend:  backend,
		MaxDim:   maxDim,
		Format:   format,
		Region:   region,
		Annotate: annotate,
		SnapID:   snapID,
		Nodes:    nodes,
	})
}

func processMobileScreenshotImage(img image.Image, opts mobileScreenshotOpts) (MobileScreenshotResult, mobileShotMeta, error) {
	bounds := img.Bounds()
	devW := bounds.Dx()
	devH := bounds.Dy()
	if devW <= 0 || devH <= 0 {
		return MobileScreenshotResult{}, mobileShotMeta{}, errors.New("captured screenshot has empty dimensions")
	}

	resolvedRegion, regErr := resolveMobileRegion(opts.Region, devW, devH)
	if regErr != nil {
		return MobileScreenshotResult{}, mobileShotMeta{}, regErr
	}
	for _, cq := range opts.FindColors {
		if _, cerr := resolveMobileRegion(cq.Region, devW, devH); cerr != nil {
			return MobileScreenshotResult{}, mobileShotMeta{}, cerr
		}
	}

	cropRect := bounds
	cropX, cropY := 0, 0
	if resolvedRegion != nil && resolvedRegion.Width > 0 && resolvedRegion.Height > 0 {
		rx := clampInt(int(math.Round(resolvedRegion.X)), 0, devW-1)
		ry := clampInt(int(math.Round(resolvedRegion.Y)), 0, devH-1)
		rw := clampInt(int(math.Round(resolvedRegion.Width)), 1, devW-rx)
		rh := clampInt(int(math.Round(resolvedRegion.Height)), 1, hClamp(devH-ry))
		cropRect = image.Rect(bounds.Min.X+rx, bounds.Min.Y+ry, bounds.Min.X+rx+rw, bounds.Min.Y+ry+rh)
		cropX, cropY = rx, ry
	}
	cropW := cropRect.Dx()
	cropH := cropRect.Dy()

	dstW, dstH := cropW, cropH
	longest := cropW
	if cropH > longest {
		longest = cropH
	}
	maxDim := opts.MaxDim
	if maxDim <= 0 {
		maxDim = 1280
	}
	if longest > maxDim {
		ratio := float64(maxDim) / float64(longest)
		dstW = maxInt(1, int(math.Round(float64(cropW)*ratio)))
		dstH = maxInt(1, int(math.Round(float64(cropH)*ratio)))
	}

	includeImage := opts.IncludeImage == nil || *opts.IncludeImage
	var outImg image.Image
	if includeImage {
		if cropRect == bounds && dstW == cropW && dstH == cropH {
			outImg = img
		} else {
			outImg = resizeBilinear(img, cropRect, dstW, dstH)
		}
	}

	scaleX := math.Round((float64(cropW)/float64(dstW))*10000) / 10000
	scaleY := math.Round((float64(cropH)/float64(dstH))*10000) / 10000
	meta := mobileShotMeta{
		DeviceWidth:  devW,
		DeviceHeight: devH,
		CropX:        cropX,
		CropY:        cropY,
		ImageWidth:   dstW,
		ImageHeight:  dstH,
		ScaleX:       scaleX,
		ScaleY:       scaleY,
	}

	sampledPoints, spErr := sampleMobilePoints(img, opts.SamplePoints, meta)
	if spErr != nil {
		return MobileScreenshotResult{}, mobileShotMeta{}, spErr
	}

	// Run color-region probing against the clean, unannotated full-res frame so overlays never distort matches.
	var colorMatches []MobileColorMatch
	if len(opts.FindColors) > 0 {
		queries := opts.FindColors
		if resolvedRegion != nil && resolvedRegion.Width > 0 && resolvedRegion.Height > 0 {
			queries = make([]MobileColorQuery, len(opts.FindColors))
			copy(queries, opts.FindColors)
			for i := range queries {
				if queries[i].Region == nil {
					queries[i].Region = resolvedRegion
				}
			}
		}
		colorMatches = findColorBlobs(img, queries, meta)
	}

	// Resolve visual UI elements: use Android CLI's pre-annotated CV elements if supplied,
	// otherwise run the pure-Go visual box detector on the clean full-res frame.
	var visualElems []MobileVisualElement
	drawGoVisualBoxes := false
	if len(opts.PreVisualElems) > 0 {
		visualElems = make([]MobileVisualElement, len(opts.PreVisualElems))
		for i, el := range opts.PreVisualElems {
			if meta.ScaleX > 0 && meta.ScaleY > 0 {
				el.ImageX = math.Round(((el.X-float64(meta.CropX))/meta.ScaleX)*10) / 10
				el.ImageY = math.Round(((el.Y-float64(meta.CropY))/meta.ScaleY)*10) / 10
			}
			visualElems[i] = el
		}
		drawGoVisualBoxes = opts.DrawPreVisual
	} else if opts.DetectVisual {
		visualElems = detectVisualBoxes(img, resolvedRegion, opts.MinRound, 40, meta)
		drawGoVisualBoxes = len(visualElems) > 0
	}

	var ocrElems []MobileOCRElement
	if opts.OCRElems != nil {
		ocrElems = make([]MobileOCRElement, len(opts.OCRElems))
		for i, el := range opts.OCRElems {
			if meta.ScaleX > 0 && meta.ScaleY > 0 {
				el.ImageX = math.Round(((el.X-float64(meta.CropX))/meta.ScaleX)*10) / 10
				el.ImageY = math.Round(((el.Y-float64(meta.CropY))/meta.ScaleY)*10) / 10
			}
			ocrElems[i] = el
		}
	}

	gridStep := 0
	if opts.Grid {
		gridStep = chooseGridStep(dstW, dstH, opts.GridStep)
		if includeImage {
			outImg = drawMobileGrid(outImg, gridStep)
		}
	}

	var legend []MobileAnnotatedElement
	if opts.Annotate && len(opts.Nodes) > 0 {
		if outImg == nil {
			outImg = resizeBilinear(img, cropRect, dstW, dstH)
		}
		outImg, legend = drawMobileAnnotations(outImg, opts.Nodes, meta)
	}
	if includeImage && drawGoVisualBoxes {
		outImg = drawMobileVisualElements(outImg, visualElems, meta)
	}
	if includeImage && opts.Annotate && len(ocrElems) > 0 {
		outImg = drawMobileVisualElements(outImg, ocrToVisualElements(ocrElems), meta)
	}

	if includeImage && len(opts.Lines) > 0 {
		outImg = drawMobileGuideLines(outImg, opts.Lines, meta)
	}

	var activeTouches []MobileActiveTouch
	if len(opts.ActiveTouches) > 0 {
		activeTouches = make([]MobileActiveTouch, len(opts.ActiveTouches))
		for i, t := range opts.ActiveTouches {
			t.ImageX = math.Round(((t.X-float64(meta.CropX))/meta.ScaleX)*10) / 10
			t.ImageY = math.Round(((t.Y-float64(meta.CropY))/meta.ScaleY)*10) / 10
			activeTouches[i] = t
		}
	}
	if includeImage && (len(opts.Markers) > 0 || (opts.ShowTouches && len(activeTouches) > 0)) {
		outImg = drawMobileMarkersAndTouches(outImg, opts.Markers, activeTouches, opts.ShowTouches, meta)
	}

	mimeType := "image/png"
	if opts.Format == "jpeg" {
		mimeType = "image/jpeg"
	}
	var (
		encodedBytes int
		imgB64       string
	)
	if includeImage {
		var buf bytes.Buffer
		if opts.Format == "jpeg" {
			if err := jpeg.Encode(&buf, outImg, &jpeg.Options{Quality: 84}); err != nil {
				return MobileScreenshotResult{}, mobileShotMeta{}, err
			}
		} else {
			enc := png.Encoder{CompressionLevel: png.BestSpeed}
			if err := enc.Encode(&buf, outImg); err != nil {
				return MobileScreenshotResult{}, mobileShotMeta{}, err
			}
		}
		encodedBytes = buf.Len()
		imgB64 = base64.StdEncoding.EncodeToString(buf.Bytes())
	}

	res := MobileScreenshotResult{
		DeviceID:       opts.DeviceID,
		Platform:       opts.Platform,
		Backend:        opts.Backend,
		DeviceWidth:    devW,
		DeviceHeight:   devH,
		Orientation:    mobileOrientation(devW, devH),
		CropX:          cropX,
		CropY:          cropY,
		ImageWidth:     dstW,
		ImageHeight:    dstH,
		ScaleX:         scaleX,
		ScaleY:         scaleY,
		MimeType:       mimeType,
		Bytes:          encodedBytes,
		ActiveTouches:  activeTouches,
		ColorMatches:   colorMatches,
		SampledPoints:  sampledPoints,
		VisualElements: visualElems,
		OCRElements:    ocrElems,
		ImageBase64:    imgB64,
	}
	if opts.Grid {
		res.Grid = true
		res.GridStep = gridStep
	}
	if opts.Annotate {
		res.Annotated = true
		res.Snapshot = opts.SnapID
		res.AnnotatedCount = len(legend)
		res.Elements = legend
	}
	return res, meta, nil
}

func resizeBilinear(src image.Image, srcRect image.Rectangle, dstW, dstH int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	srcW := srcRect.Dx()
	srcH := srcRect.Dy()

	// Fast pixel accessor avoids interface allocations per pixel on large Retina screenshots.
	var pix []uint8
	var stride int
	var minX, minY int
	switch s := src.(type) {
	case *image.NRGBA:
		pix, stride, minX, minY = s.Pix, s.Stride, s.Rect.Min.X, s.Rect.Min.Y
	case *image.RGBA:
		pix, stride, minX, minY = s.Pix, s.Stride, s.Rect.Min.X, s.Rect.Min.Y
	default:
		tmp := image.NewNRGBA(image.Rect(0, 0, srcW, srcH))
		for y := 0; y < srcH; y++ {
			for x := 0; x < srcW; x++ {
				tmp.Set(x, y, src.At(srcRect.Min.X+x, srcRect.Min.Y+y))
			}
		}
		pix, stride, minX, minY = tmp.Pix, tmp.Stride, 0, 0
		srcRect = tmp.Rect
	}

	ox := srcRect.Min.X - minX
	oy := srcRect.Min.Y - minY
	xMap := make([]int, dstW)
	x1Map := make([]int, dstW)
	fxMap := make([]float64, dstW)
	for dx := 0; dx < dstW; dx++ {
		sx := (float64(dx)+0.5)*float64(srcW)/float64(dstW) - 0.5
		if sx < 0 {
			sx = 0
		}
		x0 := int(sx)
		x1 := x0 + 1
		if x0 >= srcW {
			x0 = srcW - 1
		}
		if x1 >= srcW {
			x1 = srcW - 1
		}
		xMap[dx] = (ox + x0) * 4
		x1Map[dx] = (ox + x1) * 4
		fxMap[dx] = sx - float64(x0)
	}

	for dy := 0; dy < dstH; dy++ {
		sy := (float64(dy)+0.5)*float64(srcH)/float64(dstH) - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := int(sy)
		y1 := y0 + 1
		if y0 >= srcH {
			y0 = srcH - 1
		}
		if y1 >= srcH {
			y1 = srcH - 1
		}
		fy := sy - float64(y0)
		oneMinusFy := 1.0 - fy
		row0 := (oy + y0) * stride
		row1 := (oy + y1) * stride
		dstRow := dy * dst.Stride

		for dx := 0; dx < dstW; dx++ {
			i00 := row0 + xMap[dx]
			i10 := row0 + x1Map[dx]
			i01 := row1 + xMap[dx]
			i11 := row1 + x1Map[dx]
			fx := fxMap[dx]
			oneMinusFx := 1.0 - fx
			w00 := oneMinusFx * oneMinusFy
			w10 := fx * oneMinusFy
			w01 := oneMinusFx * fy
			w11 := fx * fy

			di := dstRow + dx*4
			dst.Pix[di+0] = uint8(float64(pix[i00+0])*w00 + float64(pix[i10+0])*w10 + float64(pix[i01+0])*w01 + float64(pix[i11+0])*w11 + 0.5)
			dst.Pix[di+1] = uint8(float64(pix[i00+1])*w00 + float64(pix[i10+1])*w10 + float64(pix[i01+1])*w01 + float64(pix[i11+1])*w11 + 0.5)
			dst.Pix[di+2] = uint8(float64(pix[i00+2])*w00 + float64(pix[i10+2])*w10 + float64(pix[i01+2])*w01 + float64(pix[i11+2])*w11 + 0.5)
			dst.Pix[di+3] = 255
		}
	}
	return dst
}

// ── Actions (Android adb + iOS simctl/devicectl/WDA/idb/DeviceHub) ───────────

func (b *defaultMobileBackend) Act(ctx context.Context, req MobileActRequest) (MobileActResult, error) {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		return MobileActResult{}, errors.New("action is required")
	}
	dev, caps, err := b.resolveDevice(ctx, req.DeviceID, req.Platform, req.WDAURL)
	if err != nil {
		return MobileActResult{}, err
	}

	res := MobileActResult{
		Action:   action,
		DeviceID: dev.DeviceID,
		Platform: dev.Platform,
		Backend:  dev.Backend,
		Detail:   map[string]any{},
	}

	var settledFrame image.Image
	var settledBackend string
	var actErr error
	dispatch := func(r MobileActRequest, out *MobileActResult) error {
		switch dev.Platform {
		case "android":
			return b.actAndroid(ctx, dev, caps, r, out)
		case "ios":
			return b.actIOS(ctx, dev, caps, r, out)
		default:
			return fmt.Errorf("unsupported mobile platform %q", dev.Platform)
		}
	}
	if dev.Platform != "android" && dev.Platform != "ios" {
		return MobileActResult{}, fmt.Errorf("unsupported mobile platform %q", dev.Platform)
	}
	if action == "wait" {
		settledFrame, settledBackend, actErr = b.handleMobileWait(ctx, dev, caps, req, &res)
	} else {
		actErr = b.prepareMobileActTargets(ctx, dev, caps, action, &req, &res, dispatch)
		if actErr == nil {
			actErr = dispatch(req, &res)
		}
	}
	if actErr != nil {
		if isMobileDeviceOfflineError(actErr) {
			b.invalidateDeviceCache(dev.DeviceID, dev.Platform)
		}
		return MobileActResult{}, actErr
	}
	b.touchCachedDevice(dev.DeviceID)

	// Post-action wait: when action != "wait" and wait_ms > 0, unconditionally wait (clamped to 10000ms)
	// and report detail.waited_ms; otherwise keep the brief default settle delay only before post-action
	// inspect/screenshot capture.
	if action != "wait" {
		if req.WaitMs > 0 {
			waitMs := req.WaitMs
			if waitMs > 10000 {
				waitMs = 10000
			}
			if err := b.sleepContext(ctx, time.Duration(waitMs)*time.Millisecond); err != nil {
				return res, err
			}
			if res.Detail == nil {
				res.Detail = map[string]any{}
			}
			res.WaitedMs = waitMs
			res.Detail["waited_ms"] = waitMs
		} else if req.InspectAfter || req.ScreenshotAfter {
			settleMs := 200
			if action == "touch_down" || action == "touch_move" {
				settleMs = 80
			}
			if err := b.sleepContext(ctx, time.Duration(settleMs)*time.Millisecond); err != nil {
				return res, err
			}
		}
	}

	if req.InspectAfter {
		if insp, ierr := b.Inspect(ctx, MobileInspectRequest{
			DeviceID: dev.DeviceID,
			Platform: dev.Platform,
			WDAURL:   req.WDAURL,
		}); ierr == nil {
			res.Inspect = &insp
		}
	}
	if req.ScreenshotAfter {
		shotReq := MobileScreenshotRequest{
			DeviceID: dev.DeviceID,
			Platform: dev.Platform,
			Grid:     req.ScreenshotGrid,
			Format:   req.ScreenshotFormat,
			MaxDim:   req.ScreenshotMaxDim,
			WDAURL:   req.WDAURL,
		}
		if settledFrame != nil {
			maxDim := shotReq.MaxDim
			if maxDim <= 0 {
				maxDim = 1280
			}
			maxDim = clampInt(maxDim, 320, 2048)
			format := strings.ToLower(strings.TrimSpace(shotReq.Format))
			if format != "jpeg" {
				format = "png"
			}
			if shot, serr := b.finalizeScreenshotImage(dev, settledBackend, settledFrame, nil, shotReq, maxDim, format, 0, nil, nil); serr == nil {
				res.Screenshot = &shot
			}
		} else if shot, serr := b.Screenshot(ctx, shotReq); serr == nil {
			res.Screenshot = &shot
		}
	}
	return res, nil
}

// prepareMobileActTargets resolves host-OCR targets (ocr_text) and auto-focus taps for
// type(x, y) before the platform action runs, mutating req in place.
func (b *defaultMobileBackend) prepareMobileActTargets(ctx context.Context, dev MobileDevice, caps MobileCapabilities, action string, req *MobileActRequest, res *MobileActResult, dispatch func(MobileActRequest, *MobileActResult) error) error {
	if strings.TrimSpace(req.WaitForOCR) != "" {
		return errors.New("wait_for_ocr is only supported with action='wait' (use ocr_text to tap recognized text)")
	}
	if q := strings.TrimSpace(req.OCRText); q != "" {
		switch action {
		case "tap", "double_tap", "long_press", "touch_down", "type":
		default:
			return fmt.Errorf("ocr_text is only supported for tap, double_tap, long_press, touch_down, and type (got %q); use action='wait' with wait_for_ocr to wait for text", action)
		}
		if strings.TrimSpace(req.Ref) != "" || strings.TrimSpace(req.Selector) != "" || req.X != nil || req.Y != nil {
			return errors.New("ocr_text cannot be combined with ref, selector, or x/y; pass exactly one target")
		}
		match, err := b.locateMobileOCRText(ctx, dev, caps, q, req.Region, req.OCRLanguages)
		if err != nil {
			return err
		}
		x, y := match.X, match.Y
		req.X, req.Y = &x, &y
		req.CoordSpace = "device"
		res.Detail["ocr_match"] = ocrMatchDetail(match)
	}
	if action == "type" && req.X != nil && req.Y != nil && strings.TrimSpace(req.Ref) == "" && strings.TrimSpace(req.Selector) == "" {
		// type(x, y): auto-tap to focus the field, settle ~120ms, then clear/type.
		tapReq := *req
		tapReq.Action = "tap"
		tapReq.Text = ""
		tapReq.Clear = false
		tapReq.PressEnter = false
		tapRes := MobileActResult{Action: "tap", DeviceID: res.DeviceID, Platform: res.Platform, Backend: res.Backend, Detail: map[string]any{}}
		if err := dispatch(tapReq, &tapRes); err != nil {
			return fmt.Errorf("type: focus tap at (x, y) failed: %w", err)
		}
		if err := b.sleepContext(ctx, 120*time.Millisecond); err != nil {
			return err
		}
		focus := map[string]any{"method": tapRes.Method}
		if v, ok := tapRes.Detail["x"]; ok {
			focus["x"] = v
		}
		if v, ok := tapRes.Detail["y"]; ok {
			focus["y"] = v
		}
		res.Detail["focus_tap"] = focus
		req.X, req.Y = nil, nil
	}
	return nil
}

func (b *defaultMobileBackend) handleMobileWait(ctx context.Context, dev MobileDevice, caps MobileCapabilities, req MobileActRequest, res *MobileActResult) (image.Image, string, error) {
	waitFor := strings.ToLower(strings.TrimSpace(req.WaitFor))
	ocrQuery := strings.TrimSpace(req.WaitForOCR)
	modes := 0
	for _, set := range []bool{waitFor != "", ocrQuery != "", strings.TrimSpace(req.WaitForQuery) != ""} {
		if set {
			modes++
		}
	}
	if modes > 1 {
		return nil, "", errors.New("wait_for, wait_for_query, and wait_for_ocr are mutually exclusive; pass only one")
	}
	if strings.TrimSpace(req.OCRText) != "" {
		return nil, "", errors.New("ocr_text is not supported with action='wait'; use wait_for_ocr")
	}
	if ocrQuery != "" {
		return b.handleMobileOCRWait(ctx, dev, caps, req, res)
	}
	if waitFor == "stable" || waitFor == "change" || waitFor == "settle" {
		return b.handleMobileVisualWait(ctx, dev, caps, waitFor, req, res)
	}
	if waitFor != "" {
		return nil, "", fmt.Errorf("unsupported wait_for %q (expected 'stable', 'change', or 'settle')", req.WaitFor)
	}

	query := strings.TrimSpace(req.WaitForQuery)
	if query == "" {
		ms := req.WaitMs
		if ms <= 0 {
			ms = 500
		} else if ms > 10000 {
			ms = 10000
		}
		if err := b.sleepContext(ctx, time.Duration(ms)*time.Millisecond); err != nil {
			return nil, "", err
		}
		res.Method = "sleep"
		res.WaitedMs = ms
		res.Detail["waited_ms"] = ms
		return nil, "", nil
	}
	until := strings.ToLower(strings.TrimSpace(req.WaitUntil))
	if until != "gone" {
		until = "present"
	}
	timeoutMs := req.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 5000
	} else if timeoutMs > 20000 {
		timeoutMs = 20000
	}
	started := b.nowTime()
	deadline := started.Add(time.Duration(timeoutMs) * time.Millisecond)
	for {
		insp, err := b.inspectWithOptions(ctx, MobileInspectRequest{
			DeviceID: dev.DeviceID,
			Platform: dev.Platform,
			Query:    query,
			WDAURL:   req.WDAURL,
		}, false)
		if err == nil {
			found := insp.NodeCount > 0
			if (until == "present" && found) || (until == "gone" && !found) {
				elapsed := int(b.nowTime().Sub(started).Milliseconds())
				res.Method = "poll_inspect"
				res.WaitedMs = elapsed
				res.Detail["matched"] = true
				res.Detail["elapsed_ms"] = int64(elapsed)
				res.Detail["waited_ms"] = elapsed
				return nil, "", nil
			}
		}
		if b.nowTime().After(deadline) {
			return nil, "", fmt.Errorf("timed out waiting for %q to be %s after %dms", query, until, timeoutMs)
		}
		if err := b.sleepContext(ctx, 300*time.Millisecond); err != nil {
			return nil, "", err
		}
	}
}

func hClamp(v int) int {
	if v < 1 {
		return 1
	}
	return v
}

func (b *defaultMobileBackend) handleMobileVisualWait(ctx context.Context, dev MobileDevice, caps MobileCapabilities, mode string, req MobileActRequest, res *MobileActResult) (image.Image, string, error) {
	threshold := req.Threshold
	if threshold <= 0 {
		threshold = 0.008
	}
	if threshold < 0.0005 {
		threshold = 0.0005
	} else if threshold > 0.5 {
		threshold = 0.5
	}
	timeoutMs := req.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 8000
	}
	timeoutMs = clampInt(timeoutMs, 200, 30000)

	pollMs := req.PollMs
	if pollMs <= 0 {
		pollMs = 200
	}
	pollMs = clampInt(pollMs, 50, 1000)

	stableMs := req.StableMs
	if stableMs <= 0 {
		stableMs = 600
	}
	stableMs = clampInt(stableMs, 100, 5000)

	started := b.nowTime()
	deadline := started.Add(time.Duration(timeoutMs) * time.Millisecond)

	cycleStart := started
	baseImg, backendName, err := b.captureMobileImage(ctx, dev, caps)
	if err != nil {
		return nil, "", fmt.Errorf("visual wait initial capture failed: %w", err)
	}
	bb := baseImg.Bounds()
	resolvedRegion, regErr := resolveMobileRegion(req.Region, bb.Dx(), bb.Dy())
	if regErr != nil {
		return nil, "", regErr
	}

	prevImg := baseImg
	prevCapturedAt := b.nowTime()
	stableSince := time.Time{}
	sawChange := (mode != "settle")
	frames := 1
	consecutiveFailures := 0
	var lastErr error
	var lastDiff, lastHot float64

	for {
		if b.nowTime().After(deadline) {
			return nil, "", fmt.Errorf("timed out waiting for screen to become %s after %dms (frames=%d changed=%v last_diff=%.4f changed_ratio=%.4f)", mode, timeoutMs, frames, sawChange, lastDiff, lastHot)
		}
		// Align polling cadence to frame capture start so slow screencaps (~450ms) do not
		// serialize an unconditional extra pollMs sleep on top of every frame ([M-P1-3]).
		remainingSleep := time.Duration(pollMs)*time.Millisecond - b.nowTime().Sub(cycleStart)
		if remainingSleep > 0 {
			if err := b.sleepContext(ctx, remainingSleep); err != nil {
				return nil, "", err
			}
		}
		if b.nowTime().After(deadline) {
			return nil, "", fmt.Errorf("timed out waiting for screen to become %s after %dms (frames=%d changed=%v last_diff=%.4f changed_ratio=%.4f)", mode, timeoutMs, frames, sawChange, lastDiff, lastHot)
		}

		cycleStart = b.nowTime()
		curImg, curBackend, err := b.captureMobileImage(ctx, dev, caps)
		if err != nil {
			if ctx.Err() != nil {
				return nil, "", ctx.Err()
			}
			if isMobileDeviceOfflineError(err) {
				return nil, "", err
			}
			lastErr = err
			consecutiveFailures++
			if consecutiveFailures >= 3 {
				return nil, "", fmt.Errorf("visual wait_for=%q aborted after %d consecutive capture failures: %w", mode, consecutiveFailures, lastErr)
			}
			continue
		}
		consecutiveFailures = 0
		capturedAt := b.nowTime()
		frames++
		backendName = curBackend

		if mode == "change" {
			lastDiff, lastHot = computeFrameDiffMetrics(baseImg, curImg, resolvedRegion, threshold)
			if frameDiffExceeded(lastDiff, lastHot, threshold) {
				elapsed := int(capturedAt.Sub(started).Milliseconds())
				changed := true
				res.Method = "wait_visual_change"
				res.WaitedMs = elapsed
				res.Changed = &changed
				res.Detail["matched"] = true
				res.Detail["changed"] = true
				res.Detail["frames"] = frames
				res.Detail["diff"] = math.Round(lastDiff*10000) / 10000
				res.Detail["changed_ratio"] = math.Round(lastHot*10000) / 10000
				res.Detail["waited_ms"] = elapsed
				res.Detail["elapsed_ms"] = int64(elapsed)
				return curImg, backendName, nil
			}
		} else {
			if !sawChange {
				baseDiff, baseHot := computeFrameDiffMetrics(baseImg, curImg, resolvedRegion, threshold)
				if frameDiffExceeded(baseDiff, baseHot, threshold) {
					sawChange = true
					stableSince = time.Time{}
				}
			}
			lastDiff, lastHot = computeFrameDiffMetrics(prevImg, curImg, resolvedRegion, threshold)
			stepExceeded := frameDiffExceeded(lastDiff, lastHot, threshold)
			if sawChange && !stepExceeded {
				if stableSince.IsZero() {
					stableSince = prevCapturedAt
				}
				if capturedAt.Sub(stableSince) >= time.Duration(stableMs)*time.Millisecond {
					elapsed := int(capturedAt.Sub(started).Milliseconds())
					baseDiff, baseHot := computeFrameDiffMetrics(baseImg, curImg, resolvedRegion, threshold)
					changed := (mode == "settle") || frameDiffExceeded(baseDiff, baseHot, threshold)
					settled := true
					if mode == "settle" {
						res.Method = "wait_visual_settle"
					} else {
						res.Method = "wait_visual_stable"
					}
					res.WaitedMs = elapsed
					res.Changed = &changed
					res.Settled = &settled
					res.Detail["matched"] = true
					res.Detail["changed"] = changed
					res.Detail["settled"] = true
					res.Detail["frames"] = frames
					res.Detail["diff"] = math.Round(lastDiff*10000) / 10000
					res.Detail["changed_ratio"] = math.Round(lastHot*10000) / 10000
					if mode == "settle" {
						res.Detail["phase"] = "settle"
					}
					res.Detail["stable_ms"] = capturedAt.Sub(stableSince).Milliseconds()
					res.Detail["waited_ms"] = elapsed
					res.Detail["elapsed_ms"] = int64(elapsed)
					return curImg, backendName, nil
				}
			} else {
				stableSince = time.Time{}
			}
		}
		prevImg = curImg
		prevCapturedAt = capturedAt
	}
}

func (b *defaultMobileBackend) resolveMobilePoint(ctx context.Context, dev MobileDevice, caps MobileCapabilities, req MobileActRequest, xPtr, yPtr *float64) (float64, float64, *mobileRefEntry, error) {
	if ref := strings.TrimSpace(req.Ref); ref != "" && xPtr == nil && yPtr == nil {
		entry, ok := b.lookupMobileRef(dev.DeviceID, ref)
		if !ok {
			return 0, 0, nil, fmt.Errorf("mobile ref %q not found for device %s; call mobile_inspect first", ref, dev.DeviceID)
		}
		return entry.CenterX, entry.CenterY, &entry, nil
	}
	if xPtr == nil || yPtr == nil {
		return 0, 0, nil, errors.New("either 'ref' or numeric x/y coordinates are required")
	}
	x, y := *xPtr, *yPtr
	space := strings.ToLower(strings.TrimSpace(req.CoordSpace))
	if space == "" {
		space = "device"
	}
	switch space {
	case "device":
		return x, y, nil, nil
	case "image":
		shot, ok := b.getLastShot(dev.DeviceID)
		if !ok {
			return 0, 0, nil, errors.New("coord_space='image' requires a prior mobile_screenshot call on this device")
		}
		return float64(shot.CropX) + x*shot.ScaleX, float64(shot.CropY) + y*shot.ScaleY, nil, nil
	case "percent", "fraction":
		if space == "fraction" && (x < -mobileFractionEpsilon || x > 1+mobileFractionEpsilon || y < -mobileFractionEpsilon || y > 1+mobileFractionEpsilon) {
			return 0, 0, nil, fmt.Errorf("coord_space='fraction' expects x/y in 0..1 (got %.4g, %.4g); use coord_space='percent' for 0..100", x, y)
		}
		w, h := b.ensureDeviceSize(ctx, dev, caps)
		if w <= 0 || h <= 0 {
			return 0, 0, nil, fmt.Errorf("could not determine device screen dimensions for coord_space='%s'", space)
		}
		div := 1.0
		if space == "percent" {
			div = mobilePercentDivisor(req)
		}
		return x / div * float64(w), y / div * float64(h), nil, nil
	default:
		return 0, 0, nil, fmt.Errorf("unsupported coord_space %q (expected 'device', 'image', 'percent', or 'fraction')", space)
	}
}

const mobileFractionEpsilon = 1e-6

// mobilePercentDivisor decides the coord_space='percent' scale ONCE per request across every
// coordinate (x/y, from/to, dx/dy, touch_path points): if any magnitude exceeds 1.0 all values
// are 0..100, otherwise all are 0..1. This prevents mixed points such as (0.5, 0.5) -> (50, 50)
// from collapsing to a zero-length swipe.
func mobilePercentDivisor(req MobileActRequest) float64 {
	maxAbs := 0.0
	consider := func(v float64) {
		if a := math.Abs(v); a > maxAbs {
			maxAbs = a
		}
	}
	for _, p := range []*float64{req.X, req.Y, req.FromX, req.FromY, req.ToX, req.ToY, req.DX, req.DY} {
		if p != nil {
			consider(*p)
		}
	}
	for _, pt := range req.Points {
		consider(pt.X)
		consider(pt.Y)
	}
	if maxAbs > 1.0 {
		return 100.0
	}
	return 1.0
}

// clampSwipeEnd keeps a swipe endpoint inside the device screen (1px margin).
func clampSwipeEnd(v float64, dim int) float64 {
	if dim <= 2 {
		return v
	}
	return math.Max(1, math.Min(float64(dim-2), v))
}

func (b *defaultMobileBackend) resolveSwipePoints(ctx context.Context, dev MobileDevice, caps MobileCapabilities, req MobileActRequest) (float64, float64, float64, float64, error) {
	if req.FromX != nil && req.FromY != nil && req.ToX != nil && req.ToY != nil {
		fx, fy, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.FromX, req.FromY)
		if err != nil {
			return 0, 0, 0, 0, err
		}
		tx, ty, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.ToX, req.ToY)
		if err != nil {
			return 0, 0, 0, 0, err
		}
		return fx, fy, tx, ty, nil
	}
	if (req.FromX != nil) != (req.ToX != nil) || (req.FromY != nil) != (req.ToY != nil) || (req.FromX != nil) != (req.FromY != nil) {
		return 0, 0, 0, 0, errors.New("swipe with explicit endpoints requires all of from_x, from_y, to_x, to_y")
	}
	hasStart := req.X != nil && req.Y != nil
	if (req.X != nil) != (req.Y != nil) {
		return 0, 0, 0, 0, errors.New("swipe start requires both x and y")
	}
	// (x, y, dx, dy): start at (x, y) and travel by the relative offset.
	if hasStart && (req.DX != nil || req.DY != nil) {
		fx, fy, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return 0, 0, 0, 0, err
		}
		rawDX, rawDY := 0.0, 0.0
		if req.DX != nil {
			rawDX = *req.DX
		}
		if req.DY != nil {
			rawDY = *req.DY
		}
		ddx, ddy, err := b.resolveMobileDelta(ctx, dev, caps, req, rawDX, rawDY)
		if err != nil {
			return 0, 0, 0, 0, err
		}
		if math.Hypot(ddx, ddy) < 1 {
			return 0, 0, 0, 0, errors.New("swipe dx/dy resolves to a zero-length gesture")
		}
		return fx, fy, fx + ddx, fy + ddy, nil
	}
	dir := strings.ToLower(strings.TrimSpace(req.Direction))
	if dir == "" {
		return 0, 0, 0, 0, errors.New("swipe requires one of: from_x/from_y/to_x/to_y, x/y + dx/dy, or direction ('up'|'down'|'left'|'right') with optional x/y start and distance")
	}
	w, h := b.ensureDeviceSize(ctx, dev, caps)
	if w <= 0 || h <= 0 {
		return 0, 0, 0, 0, errors.New("could not determine device screen size for directional swipe")
	}
	dist := req.Distance
	if dist <= 0 {
		dist = 0.55
	}
	if dist < 0.1 {
		dist = 0.1
	} else if dist > 0.9 {
		dist = 0.9
	}
	// (x, y, direction, distance): start at (x, y) and travel distance * screen dimension.
	if hasStart {
		fx, fy, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return 0, 0, 0, 0, err
		}
		travelX := float64(w) * dist
		travelY := float64(h) * dist
		switch dir {
		case "up":
			return fx, fy, fx, clampSwipeEnd(fy-travelY, h), nil
		case "down":
			return fx, fy, fx, clampSwipeEnd(fy+travelY, h), nil
		case "left":
			return fx, fy, clampSwipeEnd(fx-travelX, w), fy, nil
		case "right":
			return fx, fy, clampSwipeEnd(fx+travelX, w), fy, nil
		default:
			return 0, 0, 0, 0, fmt.Errorf("unsupported swipe direction %q", dir)
		}
	}
	cx, cy := float64(w)*0.5, float64(h)*0.5
	halfX := float64(w) * dist * 0.5
	halfY := float64(h) * dist * 0.5
	switch dir {
	case "up":
		return cx, cy + halfY, cx, cy - halfY, nil
	case "down":
		return cx, cy - halfY, cx, cy + halfY, nil
	case "left":
		return cx + halfX, cy, cx - halfX, cy, nil
	case "right":
		return cx - halfX, cy, cx + halfX, cy, nil
	default:
		return 0, 0, 0, 0, fmt.Errorf("unsupported swipe direction %q", dir)
	}
}

func (b *defaultMobileBackend) ensureDeviceSize(ctx context.Context, dev MobileDevice, caps MobileCapabilities) (int, int) {
	// [M-P2-2] When a live GbxTouchAgent session is connected on Android, query DISPLAY
	// (<2ms via DisplayManagerGlobal) so portrait <-> landscape rotations update immediately.
	if dev.Platform == "android" {
		if agent := b.getLiveAndroidTouchClient(dev.DeviceID); agent != nil {
			dCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			out, err := agent.Command(dCtx, "DISPLAY")
			cancel()
			if err == nil {
				if w, h, _ := parseAgentDisplayTuple(out); w > 0 && h > 0 {
					b.rememberDeviceSize(dev.DeviceID, w, h)
					return w, h
				}
			}
		}
	}
	b.mu.Lock()
	if sz, ok := b.deviceSizes[dev.DeviceID]; ok && sz[0] > 0 && sz[1] > 0 {
		b.mu.Unlock()
		return sz[0], sz[1]
	}
	b.mu.Unlock()

	if dev.Platform == "android" && caps.ADBPath != "" {
		return b.getAndroidScreenSize(ctx, caps.ADBPath, dev.DeviceID)
	}
	if dev.Platform == "ios" && dev.Kind == "simulator" {
		return b.getIOSSimulatorScreenSize(ctx, dev)
	}
	if shot, err := b.Screenshot(ctx, MobileScreenshotRequest{DeviceID: dev.DeviceID, Platform: dev.Platform, WDAURL: caps.WDAURL}); err == nil {
		return shot.DeviceWidth, shot.DeviceHeight
	}
	return 0, 0
}

func (b *defaultMobileBackend) resolveMobileDelta(ctx context.Context, dev MobileDevice, caps MobileCapabilities, req MobileActRequest, dx, dy float64) (float64, float64, error) {
	space := strings.ToLower(strings.TrimSpace(req.CoordSpace))
	if space == "" {
		space = "device"
	}
	switch space {
	case "device":
		return dx, dy, nil
	case "image":
		shot, ok := b.getLastShot(dev.DeviceID)
		if !ok {
			return 0, 0, errors.New("coord_space='image' requires a prior mobile_screenshot call on this device")
		}
		return dx * shot.ScaleX, dy * shot.ScaleY, nil
	case "percent", "fraction":
		if space == "fraction" && (math.Abs(dx) > 1+mobileFractionEpsilon || math.Abs(dy) > 1+mobileFractionEpsilon) {
			return 0, 0, fmt.Errorf("coord_space='fraction' expects dx/dy in -1..1 (got %.4g, %.4g); use coord_space='percent' for -100..100", dx, dy)
		}
		w, h := b.ensureDeviceSize(ctx, dev, caps)
		if w <= 0 || h <= 0 {
			return 0, 0, fmt.Errorf("could not determine device screen dimensions for coord_space='%s'", space)
		}
		div := 1.0
		if space == "percent" {
			div = mobilePercentDivisor(req)
		}
		return dx / div * float64(w), dy / div * float64(h), nil
	default:
		return 0, 0, fmt.Errorf("unsupported coord_space %q (expected 'device', 'image', 'percent', or 'fraction')", space)
	}
}

// ── Android Act ──────────────────────────────────────────────────────────────

func (b *defaultMobileBackend) actAndroid(ctx context.Context, dev MobileDevice, caps MobileCapabilities, req MobileActRequest, res *MobileActResult) error {
	adb := caps.ADBPath
	if adb == "" {
		return errors.New("adb binary not found")
	}
	runADB := func(args ...string) (string, error) {
		cmdCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		full := append([]string{"-s", dev.DeviceID}, args...)
		out, stderr, err := b.runner.Run(cmdCtx, nil, adb, full...)
		if err != nil {
			msg := strings.TrimSpace(string(stderr))
			if msg == "" {
				msg = strings.TrimSpace(string(out))
			}
			return "", formatAndroidInjectError(fmt.Errorf("adb %s failed: %v (%s)", strings.Join(args, " "), err, msg))
		}
		return strings.TrimSpace(string(out)), nil
	}

	isDroidsim := dev.Kind == "apksim" || b.isDroidsimDevice(ctx, adb, dev.DeviceID)

	// runAgent executes a single line command on the persistent GbxTouchAgent when available.
	// Returns (handled=true, err) if the agent ran the command or returned an authoritative
	// permission/validation error; returns (handled=false, nil) to fall back to adb shell input.
	runAgent := func(cmdLine string, timeout time.Duration) (bool, error) {
		if isDroidsim {
			return false, nil
		}
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		for attempt := 0; attempt < 2; attempt++ {
			agent, err := b.getAndroidTouchClient(ctx, adb, dev.DeviceID)
			if err != nil || agent == nil {
				return false, nil
			}
			cmdCtx, cancel := context.WithTimeout(ctx, timeout)
			_, cmdErr := agent.Command(cmdCtx, cmdLine)
			cancel()
			if cmdErr == nil {
				return true, nil
			}
			lower := strings.ToLower(cmdErr.Error())
			if strings.Contains(lower, "inject_events") || strings.Contains(lower, "securityexception") || strings.Contains(lower, "is not down") || strings.Contains(lower, "illegalargumentexception") {
				return true, cmdErr
			}
			b.dropAndroidTouchClient(dev.DeviceID, agent)
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
		}
		return false, nil
	}

	if handled, err := b.actAndroidWithCLI(ctx, dev, caps, req, res, runAgent); err != nil {
		return err
	} else if handled {
		return nil
	}

	pointerID := req.PointerID
	if pointerID < 0 || pointerID > 9 {
		return fmt.Errorf("pointer_id must be between 0 and 9 (got %d)", pointerID)
	}

	switch res.Action {
	case "tap":
		x, y, entry, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return err
		}
		if handled, err := runAgent(fmt.Sprintf("TAP %.1f %.1f 25", x, y), 6*time.Second); err != nil {
			return err
		} else if handled {
			b.clearAllActiveTouches(dev.DeviceID)
			res.Method = "android_agent_tap"
		} else {
			if _, err := runADB("shell", "input", "tap", fmt.Sprintf("%d", int(math.Round(x))), fmt.Sprintf("%d", int(math.Round(y)))); err != nil {
				return err
			}
			res.Method = "adb_input_tap"
		}
		res.Detail["x"] = int(math.Round(x))
		res.Detail["y"] = int(math.Round(y))
		if entry != nil {
			res.Detail["ref"] = req.Ref
		}

	case "double_tap":
		x, y, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return err
		}
		ix, iy := int(math.Round(x)), int(math.Round(y))
		if handled, err := runAgent(fmt.Sprintf("DOUBLE_TAP %.1f %.1f", x, y), 6*time.Second); err != nil {
			return err
		} else if handled {
			b.clearAllActiveTouches(dev.DeviceID)
			res.Method = "android_agent_double_tap"
		} else {
			if _, err := runADB("shell", fmt.Sprintf("input tap %d %d && sleep 0.08 && input tap %d %d", ix, iy, ix, iy)); err != nil {
				return err
			}
			res.Method = "adb_double_tap"
		}
		res.Detail["x"] = ix
		res.Detail["y"] = iy

	case "long_press":
		x, y, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return err
		}
		dur := req.DurationMs
		if dur <= 0 {
			dur = 800
		} else if dur > 5000 {
			dur = 5000
		}
		ix, iy := int(math.Round(x)), int(math.Round(y))
		if handled, err := runAgent(fmt.Sprintf("TAP %.1f %.1f %d", x, y, dur), time.Duration(dur+4000)*time.Millisecond); err != nil {
			return err
		} else if handled {
			b.clearAllActiveTouches(dev.DeviceID)
			res.Method = "android_agent_long_press"
		} else {
			if _, err := runADB("shell", "input", "swipe", strconv.Itoa(ix), strconv.Itoa(iy), strconv.Itoa(ix), strconv.Itoa(iy), strconv.Itoa(dur)); err != nil {
				return err
			}
			res.Method = "adb_long_press"
		}
		res.Detail["x"] = ix
		res.Detail["y"] = iy
		res.Detail["duration_ms"] = dur

	case "swipe":
		fx, fy, tx, ty, err := b.resolveSwipePoints(ctx, dev, caps, req)
		if err != nil {
			return err
		}
		dur := req.DurationMs
		if dur <= 0 {
			dur = 300
		} else if dur > 5000 {
			dur = 5000
		}
		holdStart := clampInt(req.HoldStartMs, 0, 5000)
		holdEnd := clampInt(req.HoldEndMs, 0, 5000)
		if handled, err := runAgent(fmt.Sprintf("SWIPE %.1f %.1f %.1f %.1f %d %d %d", fx, fy, tx, ty, dur, holdStart, holdEnd), time.Duration(dur+holdStart+holdEnd+4000)*time.Millisecond); err != nil {
			return err
		} else if handled {
			b.clearAllActiveTouches(dev.DeviceID)
			res.Method = "android_agent_swipe"
		} else {
			if _, err := runADB("shell", "input", "swipe",
				strconv.Itoa(int(math.Round(fx))), strconv.Itoa(int(math.Round(fy))),
				strconv.Itoa(int(math.Round(tx))), strconv.Itoa(int(math.Round(ty))),
				strconv.Itoa(dur)); err != nil {
				return err
			}
			res.Method = "adb_swipe"
		}
		res.Detail["from"] = []int{int(math.Round(fx)), int(math.Round(fy))}
		res.Detail["to"] = []int{int(math.Round(tx)), int(math.Round(ty))}
		res.Detail["duration_ms"] = dur
		if holdStart > 0 {
			res.Detail["hold_start_ms"] = holdStart
		}
		if holdEnd > 0 {
			res.Detail["hold_end_ms"] = holdEnd
		}

	case "touch_down":
		x, y, entry, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return err
		}
		if handled, err := runAgent(fmt.Sprintf("DOWN %d %.1f %.1f", pointerID, x, y), 6*time.Second); err != nil {
			return err
		} else if handled {
			b.setActiveTouch(dev.DeviceID, pointerID, x, y)
			res.Method = "android_agent_touch_down"
		} else {
			if _, err := runADB("shell", "input", "touchscreen", "motionevent", "DOWN", strconv.Itoa(int(math.Round(x))), strconv.Itoa(int(math.Round(y)))); err != nil {
				return err
			}
			b.setActiveTouch(dev.DeviceID, pointerID, x, y)
			res.Method = "adb_motionevent_down"
		}
		res.Detail["pointer_id"] = pointerID
		res.Detail["x"] = math.Round(x*10) / 10
		res.Detail["y"] = math.Round(y*10) / 10
		if entry != nil {
			res.Detail["ref"] = req.Ref
		}
		if touches := b.snapshotActiveTouches(dev.DeviceID, nil); len(touches) > 0 {
			res.Detail["active_touches"] = touches
		}

	case "touch_move":
		var tx, ty float64
		curX, curY, hasCur := b.getActiveTouch(dev.DeviceID, pointerID)
		if req.DX != nil || req.DY != nil {
			if !hasCur {
				return fmt.Errorf("touch_move with dx/dy requires pointer %d to be held down; call touch_down first", pointerID)
			}
			rawDX, rawDY := 0.0, 0.0
			if req.DX != nil {
				rawDX = *req.DX
			}
			if req.DY != nil {
				rawDY = *req.DY
			}
			ddx, ddy, err := b.resolveMobileDelta(ctx, dev, caps, req, rawDX, rawDY)
			if err != nil {
				return err
			}
			tx = curX + ddx
			ty = curY + ddy
		} else {
			var err error
			tx, ty, _, err = b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
			if err != nil {
				return err
			}
		}
		dur := clampInt(req.DurationMs, 0, 10000)
		if req.DurationMs == 0 && hasCur && math.Hypot(tx-curX, ty-curY) > 30 {
			dur = 80
		}
		if handled, err := runAgent(fmt.Sprintf("MOVE %d %.1f %.1f %d", pointerID, tx, ty, dur), time.Duration(dur+6000)*time.Millisecond); err != nil {
			return err
		} else if handled {
			b.setActiveTouch(dev.DeviceID, pointerID, tx, ty)
			res.Method = "android_agent_touch_move"
		} else {
			if _, err := runADB("shell", "input", "touchscreen", "motionevent", "MOVE", strconv.Itoa(int(math.Round(tx))), strconv.Itoa(int(math.Round(ty)))); err != nil {
				return err
			}
			b.setActiveTouch(dev.DeviceID, pointerID, tx, ty)
			res.Method = "adb_motionevent_move"
		}
		res.Detail["pointer_id"] = pointerID
		res.Detail["x"] = math.Round(tx*10) / 10
		res.Detail["y"] = math.Round(ty*10) / 10
		if dur > 0 {
			res.Detail["duration_ms"] = dur
		}
		if touches := b.snapshotActiveTouches(dev.DeviceID, nil); len(touches) > 0 {
			res.Detail["active_touches"] = touches
		}

	case "touch_up":
		var cmdLine string
		var ux, uy float64
		hasExplicitPt := req.X != nil && req.Y != nil
		if req.AllPointers {
			cmdLine = "UP_ALL"
		} else if hasExplicitPt {
			var err error
			ux, uy, _, err = b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
			if err != nil {
				return err
			}
			cmdLine = fmt.Sprintf("UP %d %.1f %.1f", pointerID, ux, uy)
		} else {
			ux, uy, _ = b.getActiveTouch(dev.DeviceID, pointerID)
			cmdLine = fmt.Sprintf("UP %d", pointerID)
		}
		if handled, err := runAgent(cmdLine, 6*time.Second); err != nil {
			return err
		} else if handled {
			if req.AllPointers {
				b.clearAllActiveTouches(dev.DeviceID)
			} else {
				b.clearActiveTouch(dev.DeviceID, pointerID)
			}
			res.Method = "android_agent_touch_up"
		} else {
			if _, err := runADB("shell", "input", "touchscreen", "motionevent", "UP", strconv.Itoa(int(math.Round(ux))), strconv.Itoa(int(math.Round(uy)))); err != nil {
				return err
			}
			if req.AllPointers {
				b.clearAllActiveTouches(dev.DeviceID)
			} else {
				b.clearActiveTouch(dev.DeviceID, pointerID)
			}
			res.Method = "adb_motionevent_up"
		}
		res.Detail["pointer_id"] = pointerID
		if hasExplicitPt || ux != 0 || uy != 0 {
			res.Detail["x"] = math.Round(ux*10) / 10
			res.Detail["y"] = math.Round(uy*10) / 10
		}

	case "touch_cancel":
		cx, cy, _ := b.getActiveTouch(dev.DeviceID, pointerID)
		if handled, err := runAgent("CANCEL", 6*time.Second); err != nil {
			return err
		} else if handled {
			b.clearAllActiveTouches(dev.DeviceID)
			res.Method = "android_agent_touch_cancel"
		} else {
			if _, err := runADB("shell", "input", "touchscreen", "motionevent", "CANCEL", strconv.Itoa(int(math.Round(cx))), strconv.Itoa(int(math.Round(cy)))); err != nil {
				return err
			}
			b.clearAllActiveTouches(dev.DeviceID)
			res.Method = "adb_motionevent_cancel"
		}

	case "touch_path":
		if len(req.Points) < 2 {
			return errors.New("touch_path requires at least 2 points")
		}
		if len(req.Points) > 64 {
			return errors.New("touch_path supports at most 64 points")
		}
		holdStart := clampInt(req.HoldStartMs, 0, 5000)
		holdEnd := clampInt(req.HoldEndMs, 0, 5000)
		type resolvedWP struct {
			x, y      float64
			dur, hold int
		}
		wps := make([]resolvedWP, len(req.Points))
		totalMs := holdStart + holdEnd
		for i, pt := range req.Points {
			px, py := pt.X, pt.Y
			rx, ry, _, err := b.resolveMobilePoint(ctx, dev, caps, req, &px, &py)
			if err != nil {
				return fmt.Errorf("touch_path point[%d]: %w", i, err)
			}
			dur := pt.DurationMs
			if i > 0 && dur <= 0 {
				if req.DurationMs > 0 {
					dur = maxInt(20, req.DurationMs/(len(req.Points)-1))
				} else {
					dur = 120
				}
			}
			dur = clampInt(dur, 0, 5000)
			hold := clampInt(pt.HoldMs, 0, 5000)
			wps[i] = resolvedWP{x: rx, y: ry, dur: dur, hold: hold}
			totalMs += dur + hold
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "PATH %d %d", holdStart, holdEnd)
		for _, wp := range wps {
			fmt.Fprintf(&sb, " %.1f,%.1f,%d,%d", wp.x, wp.y, wp.dur, wp.hold)
		}
		if handled, err := runAgent(sb.String(), time.Duration(totalMs+5000)*time.Millisecond); err != nil {
			return err
		} else if handled {
			b.clearAllActiveTouches(dev.DeviceID)
			res.Method = "android_agent_touch_path"
		} else {
			first, last := wps[0], wps[len(wps)-1]
			fallbackDur := maxInt(100, minInt(totalMs, 3000))
			if _, err := runADB("shell", "input", "swipe",
				strconv.Itoa(int(math.Round(first.x))), strconv.Itoa(int(math.Round(first.y))),
				strconv.Itoa(int(math.Round(last.x))), strconv.Itoa(int(math.Round(last.y))),
				strconv.Itoa(fallbackDur)); err != nil {
				return err
			}
			res.Method = "adb_swipe_fallback"
		}
		res.Detail["points"] = len(wps)
		res.Detail["total_ms"] = totalMs
		res.Detail["from"] = []int{int(math.Round(wps[0].x)), int(math.Round(wps[0].y))}
		res.Detail["to"] = []int{int(math.Round(wps[len(wps)-1].x)), int(math.Round(wps[len(wps)-1].y))}

	case "pinch":
		w, h := b.ensureDeviceSize(ctx, dev, caps)
		if w <= 0 || h <= 0 {
			return errors.New("could not determine device screen dimensions for pinch")
		}
		cx, cy := float64(w)*0.5, float64(h)*0.5
		if req.X != nil && req.Y != nil || strings.TrimSpace(req.Ref) != "" {
			var err error
			cx, cy, _, err = b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
			if err != nil {
				return err
			}
		}
		scale := req.Scale
		if scale <= 0 {
			scale = 1.6
		}
		if math.Abs(scale-1.0) < 0.05 {
			return errors.New("pinch scale must be meaningfully different from 1.0 (e.g. 1.6 to zoom in, 0.5 to zoom out)")
		}
		minDim := float64(minInt(w, h))
		var r0, r1 float64
		if scale > 1.0 {
			r0 = minDim * 0.10
			r1 = math.Min(minDim*0.42, math.Max(r0+24, r0*scale))
		} else {
			r0 = minDim * 0.35
			r1 = math.Max(20, math.Min(r0-24, r0*scale))
		}
		const cos30, sin30 = 0.8660254, 0.5
		x1a, y1a := cx-r0*cos30, cy-r0*sin30
		x1b, y1b := cx-r1*cos30, cy-r1*sin30
		x2a, y2a := cx+r0*cos30, cy+r0*sin30
		x2b, y2b := cx+r1*cos30, cy+r1*sin30
		dur := req.DurationMs
		if dur <= 0 {
			dur = 350
		}
		dur = clampInt(dur, 50, 5000)
		cmdLine := fmt.Sprintf("PINCH %.1f %.1f %.1f %.1f %.1f %.1f %.1f %.1f %d", x1a, y1a, x1b, y1b, x2a, y2a, x2b, y2b, dur)
		if handled, err := runAgent(cmdLine, time.Duration(dur+4000)*time.Millisecond); err != nil {
			return err
		} else if !handled {
			return errors.New("multi-touch pinch requires the persistent Android touch agent, which could not start on this device")
		}
		b.clearAllActiveTouches(dev.DeviceID)
		res.Method = "android_agent_pinch"
		res.Detail["center"] = []int{int(math.Round(cx)), int(math.Round(cy))}
		res.Detail["scale"] = scale
		res.Detail["duration_ms"] = dur

	case "type":
		if strings.TrimSpace(req.Ref) != "" && strings.TrimSpace(req.Selector) == "" {
			x, y, entry, err := b.resolveMobilePoint(ctx, dev, caps, req, nil, nil)
			if err != nil {
				return err
			}
			if entry != nil && entry.Secure {
				return fmt.Errorf("refusing to type into password field %s", req.Ref)
			}
			if handled, err := runAgent(fmt.Sprintf("TAP %.1f %.1f 25", x, y), 6*time.Second); err != nil {
				return err
			} else if !handled {
				if _, err := runADB("shell", "input", "tap", strconv.Itoa(int(math.Round(x))), strconv.Itoa(int(math.Round(y)))); err != nil {
					return err
				}
			}
			if err := b.sleepContext(ctx, 120*time.Millisecond); err != nil {
				return err
			}
		}
		typeMethod := strings.ToLower(strings.TrimSpace(req.Method))
		if typeMethod == "" {
			typeMethod = "auto"
		}
		switch typeMethod {
		case "auto", "paste", "keystrokes", "ime":
		default:
			return fmt.Errorf("invalid type method %q (expected 'auto', 'paste', 'keystrokes', or 'ime')", req.Method)
		}
		if req.Clear {
			cleared := false
			if typeMethod == "ime" {
				if out, berr := runADB("shell", "am broadcast -a ADB_CLEAR_TEXT"); berr == nil && adbBroadcastDelivered(out) {
					cleared = true
					if req.Text == "" {
						res.Method = "adb_keyboard_clear"
					}
				}
			}
			if !cleared {
				if handled, err := runAgent("KEY 123", 4*time.Second); err == nil && handled {
					// META_CTRL_ON (4096) | META_CTRL_LEFT_ON (8192) = 12288, KEYCODE_A = 29, KEYCODE_DEL = 67
					if h2, e2 := runAgent("KEY_COMBO 12288 29", 4*time.Second); e2 == nil && h2 {
						if h3, e3 := runAgent("KEY 67", 4*time.Second); e3 == nil && h3 {
							cleared = true
							if req.Text == "" {
								res.Method = "android_agent_clear"
							}
						}
					}
				}
			}
			if !cleared {
				if _, err := runADB("shell", "input", "keyevent", "123"); err != nil {
					return err
				}
				if _, kerr := runADB("shell", "input", "keycombination", "113", "29"); kerr != nil {
					if isMobileDeviceOfflineError(kerr) {
						return kerr
					}
					// Android <= 11 lacks `input keycombination`; try ADBKeyboard clear broadcast before DEL.
					if _, berr := runADB("shell", "am broadcast -a ADB_CLEAR_TEXT"); berr != nil && isMobileDeviceOfflineError(berr) {
						return berr
					}
				}
				if _, err := runADB("shell", "input", "keyevent", "67"); err != nil {
					return err
				}
				if req.Text == "" {
					res.Method = "adb_clear"
				}
			}
		}
		if req.Text != "" {
			b64 := base64.StdEncoding.EncodeToString([]byte(req.Text))
			switch typeMethod {
			case "ime":
				m, err := sendAndroidIMEText(runADB, req.Text, b64)
				if err != nil {
					b.setADBKeyboardState(dev.DeviceID, false)
					return err
				}
				b.setADBKeyboardState(dev.DeviceID, true)
				res.Method = m
			case "keystrokes":
				if !isPrintableASCII(req.Text) {
					return errors.New("method='keystrokes' supports printable ASCII only on Android without clipboard; use method='paste' or method='ime' for CJK/Emoji")
				}
				typed := false
				if !strings.ContainsAny(req.Text, "\r\n\t") {
					if handled, err := runAgent("TYPE_B64 "+b64, 6*time.Second); err == nil && handled {
						res.Method = "android_agent_type"
						typed = true
					}
				}
				if !typed {
					m, err := sendAndroidKeystrokesOnly(runADB, req.Text)
					if err != nil {
						return err
					}
					res.Method = m
				}
			case "paste":
				if handled, err := runAgent("PASTE_B64 "+b64, 6*time.Second); err == nil && handled {
					res.Method = "android_agent_paste"
				} else {
					m, err := sendAndroidClipboardPaste(runADB, req.Text)
					if err != nil {
						return err
					}
					res.Method = m
				}
			default: // "auto"
				typed := false
				if canUseADBInputTextSegments(req.Text) && len(req.Text) <= 48 && !strings.ContainsAny(req.Text, "\r\n\t") {
					if handled, err := runAgent("TYPE_B64 "+b64, 6*time.Second); err == nil && handled {
						res.Method = "android_agent_type"
						typed = true
					}
				} else {
					// For non-ASCII text, prefer zero-Toast ADBKeyboard IME if installed/active on this device.
					if !canUseADBInputTextSegments(req.Text) {
						if m, ok := b.tryAndroidIMETextAuto(runADB, dev.DeviceID, b64); ok {
							res.Method = m
							typed = true
						}
					}
					if !typed {
						if handled, err := runAgent("PASTE_B64 "+b64, 6*time.Second); err == nil && handled {
							res.Method = "android_agent_paste"
							typed = true
						}
					}
				}
				if !typed {
					method, err := sendAndroidText(runADB, req.Text)
					if err != nil {
						return err
					}
					res.Method = method
				}
			}
		}
		if req.PressEnter {
			if handled, err := runAgent("KEY 66", 4*time.Second); err != nil {
				return err
			} else if handled {
				if res.Method == "" {
					res.Method = "android_agent_enter"
				}
			} else {
				if _, err := runADB("shell", "input", "keyevent", "66"); err != nil {
					return err
				}
				if res.Method == "" {
					res.Method = "adb_keyevent_enter"
				}
			}
		}
		res.Detail["length"] = len(req.Text)

	case "key":
		keycode, ok := androidKeyCode(req.Key)
		if !ok {
			return fmt.Errorf("unsupported mobile key %q", req.Key)
		}
		if handled, err := runAgent(fmt.Sprintf("KEY %d", keycode), 4*time.Second); err != nil {
			return err
		} else if handled {
			res.Method = "android_agent_key"
		} else {
			if _, err := runADB("shell", "input", "keyevent", strconv.Itoa(keycode)); err != nil {
				return err
			}
			res.Method = "adb_keyevent"
		}
		res.Detail["key"] = strings.ToLower(strings.TrimSpace(req.Key))
		res.Detail["keycode"] = keycode

	case "status", "keep_awake":
		started := time.Now()
		// keep_awake: enable (default true) toggles Stay Awake; status: optional keep_awake bool (legacy).
		var stayOn *bool
		if res.Action == "keep_awake" {
			v := true
			if req.Enable != nil {
				v = *req.Enable
			} else if req.KeepAwake != nil {
				v = *req.KeepAwake
			}
			stayOn = &v
		} else if req.KeepAwake != nil {
			v := *req.KeepAwake
			stayOn = &v
		}
		stayMode := ""
		if stayOn != nil {
			stayMode = "false"
			if *stayOn {
				// USB serials stay awake on USB power; network adb serials on any power source.
				stayMode = "usb"
				if !isFastRawScreencapSerial(dev.DeviceID) {
					stayMode = "true"
				}
			}
			if _, err := runADB("shell", "svc", "power", "stayon", stayMode); err != nil {
				return err
			}
			res.Detail["stay_on_mode"] = stayMode
		}
		if res.Action == "keep_awake" {
			res.Method = "adb_svc_power_stayon"
			res.Detail["stay_awake"] = *stayOn
			break
		}
		var screenOn, keyguardLocked, stayAwake bool
		currentApp := ""
		if isDroidsim {
			// apksim/droidsim adbd has no `sh -c` pipelines; report what is knowable without dumpsys.
			screenOn = true
			res.Method = "adb_status_droidsim"
		} else {
			out, err := runADB("shell", "dumpsys power | grep -E 'Display Power|mWakefulness='; echo '---GBX---'; dumpsys window policy | grep -E 'showing=|isStatusBarKeyguard|mInputRestricted'; echo '---GBX---'; dumpsys window displays | grep -E 'mCurrentFocus=|mFocusedApp=|mResumedActivity|topResumedActivity'; echo '---GBX---'; settings get global stay_on_while_plugged_in")
			if err != nil {
				return err
			}
			screenOn, keyguardLocked, currentApp, stayAwake = parseAndroidStatusProbe(out)
			res.Method = "adb_status"
		}
		if stayOn != nil {
			stayAwake = *stayOn
		}
		res.Detail["screen_on"] = screenOn
		res.Detail["keyguard_locked"] = keyguardLocked
		res.Detail["stay_awake"] = stayAwake
		if currentApp != "" {
			res.Detail["current_app"] = currentApp
		}
		if w, h := b.ensureDeviceSize(ctx, dev, caps); w > 0 && h > 0 {
			res.Detail["width"] = w
			res.Detail["height"] = h
			res.Detail["orientation"] = mobileOrientation(w, h)
		}
		res.Detail["elapsed_ms"] = time.Since(started).Milliseconds()

	case "launch_app":
		app := strings.TrimSpace(req.App)
		if app == "" {
			return errors.New("launch_app requires 'app' (Android package name or package/activity)")
		}
		if err := validateAndroidComponent(app); err != nil {
			return err
		}
		if strings.Contains(app, "/") {
			if _, err := runADB("shell", "am start -n "+singleQuotePOSIX(app)); err != nil {
				return err
			}
		} else {
			if _, err := runADB("shell", "monkey -p "+singleQuotePOSIX(app)+" -c android.intent.category.LAUNCHER 1"); err != nil {
				return err
			}
		}
		res.Method = "adb_launch_app"
		res.Detail["app"] = app

	case "terminate_app":
		app := strings.TrimSpace(req.App)
		if app == "" {
			return errors.New("terminate_app requires 'app' (Android package name)")
		}
		if err := validateAndroidPackage(app); err != nil {
			return err
		}
		if _, err := runADB("shell", "am force-stop "+singleQuotePOSIX(app)); err != nil {
			return err
		}
		res.Method = "adb_force_stop"
		res.Detail["app"] = app

	case "open_url":
		u := strings.TrimSpace(req.URL)
		if u == "" {
			return errors.New("open_url requires 'url'")
		}
		if err := validateMobileOpenURL(u); err != nil {
			return err
		}
		if _, err := runADB("shell", "am start -a android.intent.action.VIEW -d "+singleQuotePOSIX(u)); err != nil {
			return err
		}
		res.Method = "adb_open_url"
		res.Detail["url"] = u

	default:
		return fmt.Errorf("unsupported mobile action %q", res.Action)
	}
	return nil
}

func parseAndroidStatusProbe(out string) (screenOn, keyguardLocked bool, currentApp string, stayAwake bool) {
	sections := strings.Split(out, "---GBX---")
	powerPart := out
	policyPart := out
	focusPart := out
	stayPart := ""
	if len(sections) >= 4 {
		powerPart = sections[0]
		policyPart = sections[1]
		focusPart = sections[2]
		stayPart = strings.TrimSpace(sections[3])
	}
	pLower := strings.ToLower(powerPart)
	screenOn = strings.Contains(pLower, "state=on") || strings.Contains(pLower, "mwakefulness=awake") || strings.Contains(pLower, "mwakefulness=dreaming")
	if !strings.Contains(pLower, "state=") && !strings.Contains(pLower, "mwakefulness=") {
		screenOn = true
	}
	kLower := strings.ToLower(policyPart)
	if strings.Contains(kLower, "showing=true") || strings.Contains(kLower, "isstatusbarkeyguard=true") || strings.Contains(kLower, "minputrestricted=true") {
		keyguardLocked = true
	}
	currentApp = parseAndroidCurrentApp(focusPart)
	if stayPart != "" && stayPart != "0" && !strings.EqualFold(stayPart, "null") {
		stayAwake = true
	}
	return screenOn, keyguardLocked, currentApp, stayAwake
}

func androidKeyCode(key string) (int, bool) {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "home":
		return 3, true
	case "back":
		return 4, true
	case "enter", "return":
		return 66, true
	case "delete", "backspace":
		return 67, true
	case "escape", "esc":
		return 111, true
	case "tab":
		return 61, true
	case "recents", "app_switch", "overview":
		return 187, true
	case "volume_up":
		return 24, true
	case "volume_down":
		return 25, true
	case "power":
		return 26, true
	case "lock", "sleep":
		return 223, true
	case "wakeup", "wake":
		return 224, true
	case "menu":
		return 82, true
	default:
		return 0, false
	}
}

var (
	androidPkgRE       = regexp.MustCompile(`^[A-Za-z0-9_.$]+$`)
	androidComponentRE = regexp.MustCompile(`^[A-Za-z0-9_.$]+(/[A-Za-z0-9_.$]+)?$`)
	iosBundleIDRE      = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	urlSchemeRE        = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*$`)
)

func validateAndroidPackage(pkg string) error {
	if strings.HasPrefix(pkg, "-") || !androidPkgRE.MatchString(pkg) {
		return fmt.Errorf("invalid Android package name %q", pkg)
	}
	return nil
}

func validateAndroidComponent(app string) error {
	if strings.HasPrefix(app, "-") || !androidComponentRE.MatchString(app) {
		return fmt.Errorf("invalid Android package or component %q", app)
	}
	return nil
}

func validateIOSBundleID(bundleID string) error {
	if strings.HasPrefix(bundleID, "-") || !iosBundleIDRE.MatchString(bundleID) {
		return fmt.Errorf("invalid iOS bundle identifier %q", bundleID)
	}
	return nil
}

func validateMobileOpenURL(raw string) error {
	if strings.HasPrefix(raw, "-") {
		return fmt.Errorf("invalid url %q", raw)
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return errors.New("invalid url: control characters are not permitted")
		}
	}
	u, err := url.Parse(raw)
	if err != nil || !urlSchemeRE.MatchString(u.Scheme) {
		return fmt.Errorf("invalid url %q: a valid scheme (e.g. https://) is required", raw)
	}
	switch strings.ToLower(u.Scheme) {
	case "file", "javascript", "vbscript":
		return fmt.Errorf("disallowed url scheme %q", u.Scheme)
	}
	return nil
}

func isPrintableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\n' || c == '\r' || c == '\t' {
			continue
		}
		if c < 0x20 || c >= 0x7f {
			return false
		}
	}
	return true
}

func canUseADBInputTextSegments(s string) bool {
	if !isPrintableASCII(s) {
		return false
	}
	// Android `input text` treats leading '-' as a flag and literal "%s" as a space.
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	for _, line := range strings.Split(norm, "\n") {
		for _, seg := range strings.Split(line, "\t") {
			if strings.HasPrefix(seg, "-") || strings.Contains(seg, "%s") {
				return false
			}
		}
	}
	return true
}

func escapeADBInputText(s string) string {
	return singleQuotePOSIX(strings.ReplaceAll(s, " ", "%s"))
}

func adbBroadcastDelivered(out string) bool {
	// Android ActivityManager prints `Broadcast completed: result=-1` (or >0) when an active
	// receiver such as ADBKeyboard handles the broadcast; unhandled broadcasts return `result=0`.
	if !strings.Contains(out, "result=") {
		return false
	}
	return !strings.Contains(out, "result=0")
}

func (b *defaultMobileBackend) setADBKeyboardState(serial string, active bool) {
	b.mu.Lock()
	if b.adbKeyboardState == nil {
		b.adbKeyboardState = map[string]bool{}
	}
	b.adbKeyboardState[serial] = active
	b.mu.Unlock()
}

func (b *defaultMobileBackend) tryAndroidIMETextAuto(runADB func(args ...string) (string, error), serial, b64 string) (string, bool) {
	b.mu.Lock()
	known, cached := b.adbKeyboardState[serial]
	b.mu.Unlock()
	if cached && !known {
		return "", false
	}
	if out, err := runADB("shell", "am broadcast -a ADB_INPUT_B64 --es msg "+singleQuotePOSIX(b64)); err == nil && adbBroadcastDelivered(out) {
		b.setADBKeyboardState(serial, true)
		return "adb_keyboard_b64", true
	}
	b.setADBKeyboardState(serial, false)
	return "", false
}

func sendAndroidIMEText(runADB func(args ...string) (string, error), text, b64 string) (string, error) {
	if out, err := runADB("shell", "am broadcast -a ADB_INPUT_B64 --es msg "+singleQuotePOSIX(b64)); err == nil && adbBroadcastDelivered(out) {
		return "adb_keyboard_b64", nil
	}
	if out, err := runADB("shell", "am broadcast -a ADB_INPUT_TEXT --es msg "+singleQuotePOSIX(text)); err == nil && adbBroadcastDelivered(out) {
		return "adb_keyboard_broadcast", nil
	}
	return "", errors.New("method='ime' requires an active ADBKeyboard receiver (ADB_INPUT_B64 / ADB_INPUT_TEXT broadcast returned no active receiver); enable ADBKeyboard or use method='auto'|'paste'")
}

func sendAndroidKeystrokesOnly(runADB func(args ...string) (string, error), text string) (string, error) {
	if !canUseADBInputTextSegments(text) {
		return "", errors.New("method='keystrokes' supports printable ASCII only on Android without clipboard; use method='paste' or method='ime' for CJK/Emoji")
	}
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	lines := strings.Split(norm, "\n")
	for li, line := range lines {
		if li > 0 {
			if _, err := runADB("shell", "input", "keyevent", "66"); err != nil {
				return "", err
			}
		}
		segs := strings.Split(line, "\t")
		for si, seg := range segs {
			if si > 0 {
				if _, err := runADB("shell", "input", "keyevent", "61"); err != nil {
					return "", err
				}
			}
			if seg != "" {
				if _, err := runADB("shell", "input text "+escapeADBInputText(seg)); err != nil {
					return "", err
				}
			}
		}
	}
	return "adb_input_text", nil
}

func sendAndroidClipboardPaste(runADB func(args ...string) (string, error), text string) (string, error) {
	if _, err := runADB("shell", "cmd clipboard set text "+singleQuotePOSIX(text)); err != nil {
		return "", fmt.Errorf("Android clipboard paste failed: %w", err)
	}
	if _, perr := runADB("shell", "input", "keyevent", "279"); perr != nil {
		return "", perr
	}
	return "adb_clipboard_paste", nil
}

func sendAndroidText(runADB func(args ...string) (string, error), text string) (string, error) {
	if canUseADBInputTextSegments(text) {
		return sendAndroidKeystrokesOnly(runADB, text)
	}
	// Try Android clipboard paste first, then ADBKeyboard broadcast if present.
	if m, err := sendAndroidClipboardPaste(runADB, text); err == nil {
		return m, nil
	} else {
		b64 := base64.StdEncoding.EncodeToString([]byte(text))
		if im, ierr := sendAndroidIMEText(runADB, text, b64); ierr == nil {
			return im, nil
		}
		return "", fmt.Errorf("text entry on Android requires Android 10+ clipboard service or ADBKeyboard IME: %w", err)
	}
}

func singleQuotePOSIX(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ── iOS Act (simctl / devicectl / WDA / idb / DeviceHub & Simulator) ─────────

func (b *defaultMobileBackend) actIOS(ctx context.Context, dev MobileDevice, caps MobileCapabilities, req MobileActRequest, res *MobileActResult) error {
	xcrun := b.lookupXcrunPath()

	// App lifecycle, status & deep links work natively in background via simctl / devicectl!
	switch res.Action {
	case "status":
		started := time.Now()
		res.Method = "ios_status"
		// Screen/keyguard state is not observable without WDA; report reachability and geometry only.
		res.Detail["online"] = dev.State == "booted" || dev.State == "connected" || dev.State == "available"
		if w, h := b.ensureDeviceSize(ctx, dev, caps); w > 0 && h > 0 {
			res.Detail["width"] = w
			res.Detail["height"] = h
			res.Detail["orientation"] = mobileOrientation(w, h)
		}
		res.Detail["elapsed_ms"] = time.Since(started).Milliseconds()
		return nil

	case "keep_awake":
		return errors.New("keep_awake is Android-only (svc power stayon); iOS has no equivalent remote control")

	case "launch_app":
		app := strings.TrimSpace(req.App)
		if app == "" {
			return errors.New("launch_app requires 'app' (iOS bundle identifier, e.g. com.apple.Preferences)")
		}
		if err := validateIOSBundleID(app); err != nil {
			return err
		}
		if dev.Kind == "simulator" && xcrun != "" {
			cmdCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
			if _, stderr, err := b.runner.Run(cmdCtx, nil, xcrun, "simctl", "launch", dev.DeviceID, app); err != nil {
				return fmt.Errorf("simctl launch %s failed: %v (%s)", app, err, strings.TrimSpace(string(stderr)))
			}
			res.Method = "simctl_launch"
			res.Detail["app"] = app
			return nil
		}
		if dev.Kind == "physical" && xcrun != "" {
			cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			if _, stderr, err := b.runner.Run(cmdCtx, nil, xcrun, "devicectl", "device", "process", "launch", "--device", dev.DeviceID, app); err != nil {
				return fmt.Errorf("devicectl launch %s failed: %v (%s)", app, err, strings.TrimSpace(string(stderr)))
			}
			res.Method = "devicectl_launch"
			res.Detail["app"] = app
			return nil
		}

	case "terminate_app":
		app := strings.TrimSpace(req.App)
		if app == "" {
			return errors.New("terminate_app requires 'app' (iOS bundle identifier)")
		}
		if err := validateIOSBundleID(app); err != nil {
			return err
		}
		if dev.Kind == "simulator" && xcrun != "" {
			cmdCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if _, stderr, err := b.runner.Run(cmdCtx, nil, xcrun, "simctl", "terminate", dev.DeviceID, app); err != nil {
				return fmt.Errorf("simctl terminate %s failed: %v (%s)", app, err, strings.TrimSpace(string(stderr)))
			}
			res.Method = "simctl_terminate"
			res.Detail["app"] = app
			return nil
		}
		if caps.WDAURL != "" {
			if err := b.wdaPost(ctx, caps.WDAURL, "/wda/apps/terminate", map[string]any{"bundleId": app}); err != nil {
				return err
			}
			res.Method = "wda_terminate_app"
			res.Detail["app"] = app
			return nil
		}
		return errors.New("terminate_app on physical iOS requires WebDriverAgent (wda_url / GBX_WDA_URL)")

	case "open_url":
		u := strings.TrimSpace(req.URL)
		if u == "" {
			return errors.New("open_url requires 'url'")
		}
		if err := validateMobileOpenURL(u); err != nil {
			return err
		}
		if dev.Kind == "simulator" && xcrun != "" {
			cmdCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if _, stderr, err := b.runner.Run(cmdCtx, nil, xcrun, "simctl", "openurl", dev.DeviceID, u); err != nil {
				return fmt.Errorf("simctl openurl failed: %v (%s)", err, strings.TrimSpace(string(stderr)))
			}
			res.Method = "simctl_openurl"
			res.Detail["url"] = u
			return nil
		}
		if caps.WDAURL != "" {
			if err := b.wdaPost(ctx, caps.WDAURL, "/url", map[string]any{"url": u}); err != nil {
				return err
			}
			res.Method = "wda_open_url"
			res.Detail["url"] = u
			return nil
		}
		return errors.New("open_url on physical iOS requires WebDriverAgent (wda_url / GBX_WDA_URL)")
	}

	// Tier 1: WebDriverAgent for interactive UI actions (physical & simulator).
	if caps.WDAURL != "" {
		return b.actWDA(ctx, dev, caps, req, res)
	}
	// Tier 2: idb for simulator UI actions (headless background).
	if dev.Kind == "simulator" && caps.IDBAvailable {
		return b.actIDB(ctx, dev, caps, b.lookupIDBPath(), req, res)
	}
	// Tier 3: Zero-dependency macOS host window bridge (DeviceHub / Simulator / iPhone Mirroring).
	if b.cua == nil || runtime.GOOS != "darwin" {
		return errors.New("interactive iOS control requires macOS (DeviceHub/Simulator/iPhone Mirroring), idb, or WebDriverAgent")
	}
	return b.actIOSHostWindow(ctx, dev, caps, xcrun, req, res)
}

func (b *defaultMobileBackend) actIOSHostWindow(ctx context.Context, dev MobileDevice, caps MobileCapabilities, xcrun string, req MobileActRequest, res *MobileActResult) error {
	mapToScreen := func(devX, devY float64) (float64, float64, *mobileHostRect, error) {
		canvas, err := b.resolveIOSCanvasRect(ctx, dev, caps)
		if err != nil {
			return 0, 0, nil, err
		}
		devW, devH := b.ensureDeviceSize(ctx, dev, caps)
		if devW <= 0 || devH <= 0 {
			return 0, 0, nil, errors.New("could not determine iOS device screen dimensions")
		}
		sx := canvas.X + (devX/float64(devW))*canvas.Width
		sy := canvas.Y + (devY/float64(devH))*canvas.Height
		return round1(sx), round1(sy), canvas, nil
	}

	errIOSForegroundBlocked := func() error {
		return errors.New("iOS host-window fallback requires foreground activation, which is blocked in --background-only mode; install idb (`brew tap facebook/fb && brew install idb-companion`) or configure WebDriverAgent for headless background iOS control")
	}
	callHostForeground := func(params map[string]any) (json.RawMessage, error) {
		if b.backgroundOnly {
			return nil, errIOSForegroundBlocked()
		}
		merged := make(map[string]any, len(params)+2)
		for k, v := range params {
			merged[k] = v
		}
		if _, ok := merged["activate"]; !ok {
			merged["activate"] = true
		}
		if _, ok := merged["restore_focus"]; !ok {
			merged["restore_focus"] = true
		}
		return b.cua.Call(ctx, "act", merged)
	}

	switch res.Action {
	case "tap":
		x, y, entry, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return err
		}
		// Prefer background AXPress on Simulator/DeviceHub bridged iOS elements!
		if entry != nil && entry.AXRef != "" {
			if _, axErr := b.cua.Call(ctx, "act", map[string]any{
				"action":         "press",
				"ref":            entry.AXRef,
				"fallback_click": false,
			}); axErr == nil {
				res.Method = "ios_ax_press"
				res.Detail["ref"] = req.Ref
				return nil
			}
		}
		sx, sy, canvas, err := mapToScreen(x, y)
		if err != nil {
			return err
		}
		if _, err := callHostForeground(map[string]any{
			"action":         "click",
			"coord_space":    "screen",
			"x":              sx,
			"y":              sy,
			"window_id":      canvas.WindowID,
			"restore_cursor": true,
		}); err != nil {
			return err
		}
		res.Method = "host_window_tap"
		res.Detail["device_point"] = []int{int(math.Round(x)), int(math.Round(y))}
		res.Detail["screen_point"] = []float64{sx, sy}

	case "double_tap":
		x, y, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return err
		}
		sx, sy, canvas, err := mapToScreen(x, y)
		if err != nil {
			return err
		}
		if _, err := callHostForeground(map[string]any{
			"action":         "double_click",
			"coord_space":    "screen",
			"x":              sx,
			"y":              sy,
			"window_id":      canvas.WindowID,
			"restore_cursor": true,
		}); err != nil {
			return err
		}
		res.Method = "host_window_double_tap"
		res.Detail["device_point"] = []int{int(math.Round(x)), int(math.Round(y))}

	case "long_press":
		x, y, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return err
		}
		dur := req.DurationMs
		if dur <= 0 {
			dur = 800
		} else if dur > 5000 {
			dur = 5000
		}
		sx, sy, canvas, err := mapToScreen(x, y)
		if err != nil {
			return err
		}
		if _, err := callHostForeground(map[string]any{
			"action":         "click",
			"coord_space":    "screen",
			"x":              sx,
			"y":              sy,
			"window_id":      canvas.WindowID,
			"hold_ms":        dur,
			"restore_cursor": true,
		}); err != nil {
			return err
		}
		res.Method = "host_window_long_press"
		res.Detail["duration_ms"] = dur

	case "swipe":
		fx, fy, tx, ty, err := b.resolveSwipePoints(ctx, dev, caps, req)
		if err != nil {
			return err
		}
		sfx, sfy, canvas, err := mapToScreen(fx, fy)
		if err != nil {
			return err
		}
		stx, sty, _, err := mapToScreen(tx, ty)
		if err != nil {
			return err
		}
		dur := req.DurationMs
		if dur <= 0 {
			dur = 300
		} else if dur > 3000 {
			dur = 3000
		}
		if _, err := callHostForeground(map[string]any{
			"action":         "drag",
			"coord_space":    "screen",
			"from_x":         sfx,
			"from_y":         sfy,
			"to_x":           stx,
			"to_y":           sty,
			"duration_ms":    dur,
			"window_id":      canvas.WindowID,
			"restore_cursor": true,
		}); err != nil {
			return err
		}
		res.Method = "host_window_swipe"
		res.Detail["from"] = []int{int(math.Round(fx)), int(math.Round(fy))}
		res.Detail["to"] = []int{int(math.Round(tx)), int(math.Round(ty))}

	case "type":
		var entry *mobileRefEntry
		if strings.TrimSpace(req.Ref) != "" {
			e, ok := b.lookupMobileRef(dev.DeviceID, req.Ref)
			if !ok {
				return fmt.Errorf("mobile ref %q not found for device %s; call mobile_inspect first", req.Ref, dev.DeviceID)
			}
			if e.Secure {
				return fmt.Errorf("refusing to type into secure password field %s", req.Ref)
			}
			entry = &e
			// Try background AXSetValue first when setting non-empty text or explicitly clearing.
			// Skip set_value when text=="" && !clear (e.g. press_enter-only submit) so existing text is not wiped.
			if e.AXRef != "" && e.Editable && (req.Text != "" || req.Clear) {
				if _, axErr := b.cua.Call(ctx, "act", map[string]any{
					"action":      "set_value",
					"ref":         e.AXRef,
					"text":        req.Text,
					"press_enter": req.PressEnter,
				}); axErr == nil {
					res.Method = "ios_ax_set_value"
					res.Detail["ref"] = req.Ref
					res.Detail["length"] = len(req.Text)
					return nil
				}
			}
		}
		if b.backgroundOnly {
			return errIOSForegroundBlocked()
		}
		canvas, err := b.resolveIOSCanvasRect(ctx, dev, caps)
		if err != nil {
			return err
		}
		// Capture the user's current frontmost app once so multi-step Simulator typing
		// runs without mid-sequence focus flicker and restores focus cleanly afterward.
		prevFrontPID := 0
		if stRaw, stErr := b.cua.Call(ctx, "status", nil); stErr == nil {
			var st struct {
				FrontmostApp struct {
					PID int `json:"pid"`
				} `json:"frontmost_app"`
			}
			if json.Unmarshal(stRaw, &st) == nil && st.FrontmostApp.PID > 0 && st.FrontmostApp.PID != canvas.PID {
				prevFrontPID = st.FrontmostApp.PID
			}
		}
		subRestore := prevFrontPID == 0
		if prevFrontPID > 0 {
			defer func() {
				_, _ = b.cua.Call(ctx, "act", map[string]any{
					"action":        "activate",
					"pid":           prevFrontPID,
					"restore_focus": false,
				})
			}()
		}
		if entry != nil {
			// Tap the field to focus it on iOS.
			sx, sy, tapCanvas, err := mapToScreen(entry.CenterX, entry.CenterY)
			if err != nil {
				return err
			}
			if _, err := callHostForeground(map[string]any{
				"action":         "click",
				"coord_space":    "screen",
				"x":              sx,
				"y":              sy,
				"window_id":      tapCanvas.WindowID,
				"restore_cursor": true,
				"restore_focus":  subRestore,
			}); err != nil {
				return err
			}
			time.Sleep(150 * time.Millisecond)
		}
		if req.Clear {
			_, _ = callHostForeground(map[string]any{"action": "hotkey", "window_id": canvas.WindowID, "keys": []string{"cmd", "a"}, "restore_focus": subRestore})
			time.Sleep(40 * time.Millisecond)
			_, _ = callHostForeground(map[string]any{"action": "hotkey", "window_id": canvas.WindowID, "keys": []string{"backspace"}, "restore_focus": subRestore})
			time.Sleep(40 * time.Millisecond)
			if req.Text == "" {
				res.Method = "host_window_clear"
			}
		}
		if req.Text != "" {
			if dev.Kind == "simulator" && xcrun != "" {
				// Use simctl pbcopy + Cmd+V so CJK/emoji/UTF-8 enter cleanly without touching macOS clipboard!
				pbCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				_, _, pbErr := b.runner.Run(pbCtx, []byte(req.Text), xcrun, "simctl", "pbcopy", dev.DeviceID)
				cancel()
				if pbErr == nil {
					if _, err := callHostForeground(map[string]any{
						"action":        "hotkey",
						"window_id":     canvas.WindowID,
						"keys":          []string{"cmd", "v"},
						"restore_focus": subRestore,
					}); err != nil {
						return err
					}
					res.Method = "simctl_pbcopy_paste"
				} else {
					if _, err := callHostForeground(map[string]any{
						"action":        "type",
						"window_id":     canvas.WindowID,
						"text":          req.Text,
						"method":        "paste",
						"restore_focus": subRestore,
					}); err != nil {
						return err
					}
					res.Method = "host_window_paste"
				}
			} else {
				if _, err := callHostForeground(map[string]any{
					"action":        "type",
					"window_id":     canvas.WindowID,
					"text":          req.Text,
					"method":        "paste",
					"restore_focus": subRestore,
				}); err != nil {
					return err
				}
				res.Method = "host_window_paste"
			}
		}
		if req.PressEnter {
			time.Sleep(60 * time.Millisecond)
			_, _ = callHostForeground(map[string]any{"action": "hotkey", "window_id": canvas.WindowID, "keys": []string{"enter"}, "restore_focus": subRestore})
			if res.Method == "" {
				res.Method = "host_window_enter"
			}
		}
		if entry != nil {
			res.Detail["ref"] = req.Ref
		}
		res.Detail["length"] = len(req.Text)

	case "key":
		k := strings.ToLower(strings.TrimSpace(req.Key))
		canvas, err := b.resolveIOSCanvasRect(ctx, dev, caps)
		if err != nil {
			return err
		}
		switch k {
		case "home":
			// On Xcode DeviceHub, try clicking the built-in "Home" toolbar AXButton in background first!
			if strings.EqualFold(canvas.BundleID, "com.apple.dt.Devices") {
				if raw, ierr := b.cua.Call(ctx, "inspect", map[string]any{"window_id": canvas.WindowID, "query": "Home", "interactive_only": true, "max_nodes": 15, "preserve_latest_refs": true}); ierr == nil {
					var found struct {
						Snapshot int `json:"snapshot"`
						Nodes    []struct {
							Ref         string `json:"ref"`
							Role        string `json:"role"`
							Description string `json:"description"`
							Title       string `json:"title"`
						} `json:"nodes"`
					}
					if json.Unmarshal(raw, &found) == nil {
						for _, n := range found.Nodes {
							if n.Role == "AXButton" && (n.Description == "Home" || n.Title == "Home") {
								if _, perr := b.cua.Call(ctx, "act", map[string]any{"action": "press", "ref": qualifySnapshotRef(found.Snapshot, n.Ref)}); perr == nil {
									res.Method = "devicehub_ax_home"
									res.Detail["key"] = "home"
									return nil
								}
							}
						}
					}
				}
			}
			// Classic Simulator.app shortcut Cmd+Shift+H (or iPhone Mirroring Cmd+1).
			keys := []string{"cmd", "shift", "h"}
			if strings.EqualFold(canvas.BundleID, "com.apple.ScreenContinuity") {
				keys = []string{"cmd", "1"}
			}
			if _, err := callHostForeground(map[string]any{"action": "hotkey", "window_id": canvas.WindowID, "keys": keys}); err != nil {
				return err
			}
			res.Method = "host_window_hotkey"
			res.Detail["key"] = "home"

		case "back":
			// Standard iOS edge-swipe right gesture.
			devW, devH := b.ensureDeviceSize(ctx, dev, caps)
			if devW <= 0 || devH <= 0 {
				return errors.New("could not determine iOS screen dimensions for back gesture")
			}
			sfx, sfy, _, err := mapToScreen(float64(devW)*0.02, float64(devH)*0.5)
			if err != nil {
				return err
			}
			stx, sty, _, err := mapToScreen(float64(devW)*0.65, float64(devH)*0.5)
			if err != nil {
				return err
			}
			if _, err := callHostForeground(map[string]any{
				"action":         "drag",
				"coord_space":    "screen",
				"from_x":         sfx,
				"from_y":         sfy,
				"to_x":           stx,
				"to_y":           sty,
				"duration_ms":    260,
				"window_id":      canvas.WindowID,
				"restore_cursor": true,
			}); err != nil {
				return err
			}
			res.Method = "ios_edge_swipe_back"
			res.Detail["key"] = "back"

		case "enter", "return":
			if _, err := callHostForeground(map[string]any{"action": "hotkey", "window_id": canvas.WindowID, "keys": []string{"enter"}}); err != nil {
				return err
			}
			res.Method = "host_window_hotkey"
		case "delete", "backspace":
			if _, err := callHostForeground(map[string]any{"action": "hotkey", "window_id": canvas.WindowID, "keys": []string{"backspace"}}); err != nil {
				return err
			}
			res.Method = "host_window_hotkey"
		case "escape", "esc":
			if _, err := callHostForeground(map[string]any{"action": "hotkey", "window_id": canvas.WindowID, "keys": []string{"escape"}}); err != nil {
				return err
			}
			res.Method = "host_window_hotkey"
		case "tab":
			if _, err := callHostForeground(map[string]any{"action": "hotkey", "window_id": canvas.WindowID, "keys": []string{"tab"}}); err != nil {
				return err
			}
			res.Method = "host_window_hotkey"
		case "lock", "power":
			if _, err := callHostForeground(map[string]any{"action": "hotkey", "window_id": canvas.WindowID, "keys": []string{"cmd", "l"}}); err != nil {
				return err
			}
			res.Method = "host_window_hotkey"
		case "recents", "app_switch":
			keys := []string{"cmd", "2"}
			if !strings.EqualFold(canvas.BundleID, "com.apple.ScreenContinuity") {
				// Bottom-up swipe to center for app switcher.
				devW, devH := b.ensureDeviceSize(ctx, dev, caps)
				if devW > 0 && devH > 0 {
					sfx, sfy, _, err := mapToScreen(float64(devW)*0.5, float64(devH)*0.98)
					if err != nil {
						return err
					}
					stx, sty, _, err := mapToScreen(float64(devW)*0.5, float64(devH)*0.55)
					if err != nil {
						return err
					}
					if _, err := callHostForeground(map[string]any{
						"action": "drag", "coord_space": "screen",
						"from_x": sfx, "from_y": sfy, "to_x": stx, "to_y": sty, "duration_ms": 400,
						"window_id": canvas.WindowID, "restore_cursor": true,
					}); err != nil {
						return err
					}
					res.Method = "ios_gesture_recents"
					return nil
				}
			}
			if _, err := callHostForeground(map[string]any{"action": "hotkey", "window_id": canvas.WindowID, "keys": keys}); err != nil {
				return err
			}
			res.Method = "host_window_hotkey"
		default:
			return fmt.Errorf("unsupported iOS key %q", req.Key)
		}

	default:
		return fmt.Errorf("unsupported mobile action %q", res.Action)
	}
	return nil
}

// ── Optional idb & WebDriverAgent Act Backends ───────────────────────────────

func (b *defaultMobileBackend) actIDB(ctx context.Context, dev MobileDevice, caps MobileCapabilities, idbPath string, req MobileActRequest, res *MobileActResult) error {
	runIDB := func(args ...string) error {
		cmdCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		var full []string
		if len(args) >= 2 {
			full = make([]string, 0, len(args)+2)
			full = append(full, args[:2]...)
			full = append(full, "--udid", dev.DeviceID)
			full = append(full, args[2:]...)
		} else {
			full = append(args, "--udid", dev.DeviceID)
		}
		_, stderr, err := b.runner.Run(cmdCtx, nil, idbPath, full...)
		if err != nil {
			return fmt.Errorf("idb %s failed: %v (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(stderr)))
		}
		return nil
	}
	switch res.Action {
	case "tap":
		x, y, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return err
		}
		if err := runIDB("ui", "tap", strconv.Itoa(int(math.Round(x))), strconv.Itoa(int(math.Round(y)))); err != nil {
			return err
		}
		res.Method = "idb_tap"
	case "double_tap":
		x, y, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return err
		}
		ix, iy := strconv.Itoa(int(math.Round(x))), strconv.Itoa(int(math.Round(y)))
		if err := runIDB("ui", "tap", ix, iy); err != nil {
			return err
		}
		time.Sleep(80 * time.Millisecond)
		if err := runIDB("ui", "tap", ix, iy); err != nil {
			return err
		}
		res.Method = "idb_double_tap"
	case "long_press":
		x, y, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return err
		}
		dur := float64(req.DurationMs) / 1000.0
		if dur <= 0 {
			dur = 0.8
		}
		if err := runIDB("ui", "tap", "--duration", fmt.Sprintf("%.2f", dur), strconv.Itoa(int(math.Round(x))), strconv.Itoa(int(math.Round(y)))); err != nil {
			return err
		}
		res.Method = "idb_long_press"
	case "swipe":
		fx, fy, tx, ty, err := b.resolveSwipePoints(ctx, dev, caps, req)
		if err != nil {
			return err
		}
		dur := float64(req.DurationMs) / 1000.0
		if dur <= 0 {
			dur = 0.3
		}
		if err := runIDB("ui", "swipe", "--duration", fmt.Sprintf("%.2f", dur),
			strconv.Itoa(int(math.Round(fx))), strconv.Itoa(int(math.Round(fy))),
			strconv.Itoa(int(math.Round(tx))), strconv.Itoa(int(math.Round(ty)))); err != nil {
			return err
		}
		res.Method = "idb_swipe"
	case "type":
		if strings.TrimSpace(req.Ref) != "" {
			x, y, entry, err := b.resolveMobilePoint(ctx, dev, caps, req, nil, nil)
			if err != nil {
				return err
			}
			if entry != nil && entry.Secure {
				return fmt.Errorf("refusing to type into secure field %s", req.Ref)
			}
			if err := runIDB("ui", "tap", strconv.Itoa(int(math.Round(x))), strconv.Itoa(int(math.Round(y)))); err != nil {
				return err
			}
			time.Sleep(120 * time.Millisecond)
		}
		if req.Clear {
			seq := make([]string, 0, 26)
			seq = append(seq, "ui", "key-sequence")
			for i := 0; i < 24; i++ {
				seq = append(seq, "42")
			}
			if err := runIDB(seq...); err != nil {
				return err
			}
			if req.Text == "" {
				res.Method = "idb_clear"
			}
		}
		if req.Text != "" {
			if strings.HasPrefix(req.Text, "-") {
				if err := runIDB("ui", "text", "--", req.Text); err != nil {
					return err
				}
			} else if err := runIDB("ui", "text", req.Text); err != nil {
				return err
			}
			res.Method = "idb_text"
		}
		if req.PressEnter {
			_ = runIDB("ui", "key", "40")
			if res.Method == "" {
				res.Method = "idb_enter"
			}
		}
		if res.Method == "" {
			res.Method = "idb_text"
		}
	case "key":
		switch strings.ToLower(strings.TrimSpace(req.Key)) {
		case "home":
			if err := runIDB("ui", "button", "HOME"); err != nil {
				return err
			}
		case "lock", "power":
			if err := runIDB("ui", "button", "LOCK"); err != nil {
				return err
			}
		case "enter", "return":
			if err := runIDB("ui", "key", "40"); err != nil {
				return err
			}
		case "delete", "backspace":
			if err := runIDB("ui", "key", "42"); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported idb key %q", req.Key)
		}
		res.Method = "idb_key"
	default:
		return fmt.Errorf("unsupported idb action %q", res.Action)
	}
	return nil
}

func (b *defaultMobileBackend) wdaSession(ctx context.Context, wdaURL string) (string, error) {
	b.mu.Lock()
	if sid := b.wdaSessionID[wdaURL]; sid != "" {
		b.mu.Unlock()
		return sid, nil
	}
	b.mu.Unlock()

	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	body := bytes.NewReader([]byte(`{"capabilities":{}}`))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, wdaURL+"/session", body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("WDA create session failed: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed struct {
		SessionID string `json:"sessionId"`
		Value     struct {
			SessionID string `json:"sessionId"`
		} `json:"value"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	sid := firstNonEmptyStr(parsed.SessionID, parsed.Value.SessionID)
	if sid == "" {
		return "", fmt.Errorf("WDA did not return a sessionId: %s", string(raw))
	}
	b.mu.Lock()
	b.wdaSessionID[wdaURL] = sid
	b.mu.Unlock()
	return sid, nil
}

func (b *defaultMobileBackend) wdaPost(ctx context.Context, wdaURL, path string, payload any) error {
	target := wdaURL + path
	if !strings.HasPrefix(path, "/wda/homescreen") && !strings.HasPrefix(path, "/session") {
		sid, err := b.wdaSession(ctx, wdaURL)
		if err != nil {
			return err
		}
		target = wdaURL + "/session/" + sid + path
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, target, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("WDA POST %s failed: %w", path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		// Invalidate cached session on 404/invalid session so next call recreates it.
		b.mu.Lock()
		delete(b.wdaSessionID, wdaURL)
		b.mu.Unlock()
		return fmt.Errorf("WDA POST %s returned HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (b *defaultMobileBackend) actWDA(ctx context.Context, dev MobileDevice, caps MobileCapabilities, req MobileActRequest, res *MobileActResult) error {
	wda := caps.WDAURL
	sendPointer := func(actions []map[string]any) error {
		return b.wdaPost(ctx, wda, "/actions", map[string]any{
			"actions": []map[string]any{{
				"type":       "pointer",
				"id":         "finger1",
				"parameters": map[string]any{"pointerType": "touch"},
				"actions":    actions,
			}},
		})
	}
	switch res.Action {
	case "tap":
		x, y, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return err
		}
		if err := sendPointer([]map[string]any{
			{"type": "pointerMove", "duration": 0, "x": int(math.Round(x)), "y": int(math.Round(y))},
			{"type": "pointerDown", "button": 0},
			{"type": "pause", "duration": 40},
			{"type": "pointerUp", "button": 0},
		}); err != nil {
			return err
		}
		res.Method = "wda_tap"
	case "double_tap":
		x, y, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return err
		}
		ix, iy := int(math.Round(x)), int(math.Round(y))
		if err := sendPointer([]map[string]any{
			{"type": "pointerMove", "duration": 0, "x": ix, "y": iy},
			{"type": "pointerDown", "button": 0},
			{"type": "pointerUp", "button": 0},
			{"type": "pause", "duration": 80},
			{"type": "pointerDown", "button": 0},
			{"type": "pointerUp", "button": 0},
		}); err != nil {
			return err
		}
		res.Method = "wda_double_tap"
	case "long_press":
		x, y, _, err := b.resolveMobilePoint(ctx, dev, caps, req, req.X, req.Y)
		if err != nil {
			return err
		}
		dur := req.DurationMs
		if dur <= 0 {
			dur = 800
		}
		if err := sendPointer([]map[string]any{
			{"type": "pointerMove", "duration": 0, "x": int(math.Round(x)), "y": int(math.Round(y))},
			{"type": "pointerDown", "button": 0},
			{"type": "pause", "duration": dur},
			{"type": "pointerUp", "button": 0},
		}); err != nil {
			return err
		}
		res.Method = "wda_long_press"
	case "swipe":
		fx, fy, tx, ty, err := b.resolveSwipePoints(ctx, dev, caps, req)
		if err != nil {
			return err
		}
		dur := req.DurationMs
		if dur <= 0 {
			dur = 300
		}
		if err := sendPointer([]map[string]any{
			{"type": "pointerMove", "duration": 0, "x": int(math.Round(fx)), "y": int(math.Round(fy))},
			{"type": "pointerDown", "button": 0},
			{"type": "pointerMove", "duration": dur, "x": int(math.Round(tx)), "y": int(math.Round(ty))},
			{"type": "pointerUp", "button": 0},
		}); err != nil {
			return err
		}
		res.Method = "wda_swipe"
	case "type":
		if strings.TrimSpace(req.Ref) != "" {
			x, y, entry, err := b.resolveMobilePoint(ctx, dev, caps, req, nil, nil)
			if err != nil {
				return err
			}
			if entry != nil && entry.Secure {
				return fmt.Errorf("refusing to type into secure field %s", req.Ref)
			}
			if err := sendPointer([]map[string]any{
				{"type": "pointerMove", "duration": 0, "x": int(math.Round(x)), "y": int(math.Round(y))},
				{"type": "pointerDown", "button": 0},
				{"type": "pointerUp", "button": 0},
			}); err != nil {
				return err
			}
			if err := b.sleepContext(ctx, 120*time.Millisecond); err != nil {
				return err
			}
		}
		chars := make([]string, 0, len(req.Text)+33)
		if req.Clear {
			for i := 0; i < 32; i++ {
				chars = append(chars, "\b")
			}
		}
		for _, r := range req.Text {
			chars = append(chars, string(r))
		}
		if req.PressEnter {
			chars = append(chars, "\n")
		}
		if len(chars) > 0 {
			if err := b.wdaPost(ctx, wda, "/wda/keys", map[string]any{"value": chars}); err != nil {
				return err
			}
		}
		if req.Clear && req.Text == "" && !req.PressEnter {
			res.Method = "wda_clear"
		} else {
			res.Method = "wda_keys"
		}
	case "key":
		switch strings.ToLower(strings.TrimSpace(req.Key)) {
		case "home":
			if err := b.wdaPost(ctx, wda, "/wda/homescreen", map[string]any{}); err != nil {
				return err
			}
		case "volume_up":
			if err := b.wdaPost(ctx, wda, "/wda/pressButton", map[string]any{"name": "volumeUp"}); err != nil {
				return err
			}
		case "volume_down":
			if err := b.wdaPost(ctx, wda, "/wda/pressButton", map[string]any{"name": "volumeDown"}); err != nil {
				return err
			}
		case "enter", "return":
			if err := b.wdaPost(ctx, wda, "/wda/keys", map[string]any{"value": []string{"\n"}}); err != nil {
				return err
			}
		case "delete", "backspace":
			if err := b.wdaPost(ctx, wda, "/wda/keys", map[string]any{"value": []string{"\b"}}); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported WDA key %q", req.Key)
		}
		res.Method = "wda_key"
	default:
		return fmt.Errorf("unsupported WDA action %q", res.Action)
	}
	return nil
}

// ── Snapshot & Metadata Cache ────────────────────────────────────────────────

func isMobileVisualOrOCRRefKey(k string) bool {
	if len(k) < 2 {
		return false
	}
	if k[0] != 'v' && k[0] != 't' {
		return false
	}
	for i := 1; i < len(k); i++ {
		if k[i] < '0' || k[i] > '9' {
			return false
		}
	}
	return true
}

func (b *defaultMobileBackend) storeMobileSnapshot(deviceID, platform string, nodes []MobileNode, axRefs map[string]string, hostWindowID int) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.snapshotSeq++
	snapID := b.snapshotSeq
	snapMap := make(map[string]mobileRefEntry, len(nodes)*2)
	latestMap := make(map[string]mobileRefEntry, len(nodes)*2+16)
	// [M-P2-2] Preserve previously registered visual CV (v1..) and OCR (t1..) handles
	// across mobile_inspect / inspect_after so mixed workflows never lose v* or t* refs.
	for k, prev := range b.latestRefs[deviceID] {
		if isMobileVisualOrOCRRefKey(k) {
			latestMap[k] = prev
		}
	}
	for _, n := range nodes {
		entry := mobileRefEntry{
			DeviceID:     deviceID,
			Platform:     platform,
			Box:          n.Box,
			CenterX:      n.Box[0] + n.Box[2]/2.0,
			CenterY:      n.Box[1] + n.Box[3]/2.0,
			Secure:       n.Secure,
			Editable:     n.Editable,
			HostWindowID: hostWindowID,
		}
		if axRefs != nil {
			entry.AXRef = axRefs[n.Ref]
		}
		qKey := fmt.Sprintf("s%d:%s", snapID, n.Ref)
		snapMap[n.Ref] = entry
		snapMap[qKey] = entry
		latestMap[n.Ref] = entry
		latestMap[qKey] = entry
	}
	if b.snapshots[deviceID] == nil {
		b.snapshots[deviceID] = map[int]map[string]mobileRefEntry{}
	}
	b.snapshots[deviceID][snapID] = snapMap
	for old := range b.snapshots[deviceID] {
		if old < snapID-4 {
			delete(b.snapshots[deviceID], old)
		}
	}
	b.latestRefs[deviceID] = latestMap
	return snapID
}

func (b *defaultMobileBackend) lookupMobileRef(deviceID, ref string) (mobileRefEntry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ref = strings.TrimSpace(ref)
	if latest := b.latestRefs[deviceID]; latest != nil {
		if e, ok := latest[ref]; ok {
			return e, true
		}
	}
	snaps := b.snapshots[deviceID]
	if len(snaps) == 0 {
		return mobileRefEntry{}, false
	}
	ids := make([]int, 0, len(snaps))
	for id := range snaps {
		ids = append(ids, id)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(ids)))
	for _, id := range ids {
		if e, ok := snaps[id][ref]; ok {
			return e, true
		}
	}
	return mobileRefEntry{}, false
}

func (b *defaultMobileBackend) rememberShot(deviceID string, meta mobileShotMeta) {
	b.mu.Lock()
	b.lastShots[deviceID] = meta
	b.mu.Unlock()
}

func (b *defaultMobileBackend) getLastShot(deviceID string) (mobileShotMeta, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, ok := b.lastShots[deviceID]
	return m, ok
}

func (b *defaultMobileBackend) rememberDeviceSize(deviceID string, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	b.mu.Lock()
	b.deviceSizes[deviceID] = [2]int{w, h}
	b.mu.Unlock()
}

func truncateMobileText(s string, limit int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "..."
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
