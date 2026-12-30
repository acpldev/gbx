package mcpserver

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/acpldev/gbx/internal/process"
)

type chromiumInstall struct {
	Name       string
	BundleID   string
	Executable string
	Aliases    []string
}

type discoveredCDPEndpoint struct {
	Source  string `json:"source"`
	HTTPURL string `json:"http_url,omitempty"`
	WSURL   string `json:"ws_url,omitempty"`
	Browser string `json:"browser,omitempty"`
}

type managedCDPBrowser struct {
	cmd         *exec.Cmd
	pid         int
	browserName string
	bundleID    string
	executable  string
	httpURL     string
	wsURL       string
	userDataDir string
	ephemeral   bool
	headless    bool
	exitDone    chan struct{}
}

func (m *managedCDPBrowser) close() {
	if m == nil {
		return
	}
	if m.cmd != nil && m.cmd.Process != nil {
		process.KillTree(m.cmd)
		if m.exitDone != nil {
			select {
			case <-m.exitDone:
			case <-time.After(2 * time.Second):
			}
		}
	}
	if m.ephemeral && m.userDataDir != "" {
		_ = os.RemoveAll(m.userDataDir)
	}
}

var devToolsListeningRe = regexp.MustCompile(`DevTools listening on (ws://[^\s]+)`)

func discoverInstalledChromiumBrowsers(isAllowed func(appName, bundleName, bundleID string) bool) []chromiumInstall {
	type candidate struct {
		name     string
		bundleID string
		aliases  []string
		paths    []string
		bins     []string
	}

	home, _ := os.UserHomeDir()
	var candidates []candidate

	switch runtime.GOOS {
	case "darwin":
		appRoots := []string{"/Applications"}
		if home != "" {
			appRoots = append(appRoots, filepath.Join(home, "Applications"))
		}
		mkAppPaths := func(appBundle, relBin string) []string {
			out := make([]string, 0, len(appRoots))
			for _, root := range appRoots {
				out = append(out, filepath.Join(root, appBundle, "Contents", "MacOS", relBin))
			}
			return out
		}
		candidates = []candidate{
			{
				name: "Google Chrome", bundleID: "com.google.Chrome",
				aliases: []string{"chrome", "google chrome", "google-chrome"},
				paths:   mkAppPaths("Google Chrome.app", "Google Chrome"),
			},
			{
				name: "Google Chrome Canary", bundleID: "com.google.Chrome.canary",
				aliases: []string{"canary", "chrome canary", "google chrome canary"},
				paths:   mkAppPaths("Google Chrome Canary.app", "Google Chrome Canary"),
			},
			{
				name: "Chromium", bundleID: "org.chromium.Chromium",
				aliases: []string{"chromium"},
				paths:   mkAppPaths("Chromium.app", "Chromium"),
				bins:    []string{"chromium"},
			},
			{
				name: "Microsoft Edge", bundleID: "com.microsoft.edgemac",
				aliases: []string{"edge", "microsoft edge", "msedge"},
				paths:   mkAppPaths("Microsoft Edge.app", "Microsoft Edge"),
			},
			{
				name: "Brave Browser", bundleID: "com.brave.Browser",
				aliases: []string{"brave", "brave browser"},
				paths:   mkAppPaths("Brave Browser.app", "Brave Browser"),
			},
			{
				name: "Arc", bundleID: "company.thebrowser.Browser",
				aliases: []string{"arc"},
				paths:   mkAppPaths("Arc.app", "Arc"),
			},
			{
				name: "Vivaldi", bundleID: "com.vivaldi.Vivaldi",
				aliases: []string{"vivaldi"},
				paths:   mkAppPaths("Vivaldi.app", "Vivaldi"),
			},
		}
	case "windows":
		pf := os.Getenv("PROGRAMFILES")
		pf86 := os.Getenv("PROGRAMFILES(X86)")
		localApp := os.Getenv("LOCALAPPDATA")
		joinIf := func(base string, elem ...string) string {
			if strings.TrimSpace(base) == "" {
				return ""
			}
			parts := append([]string{base}, elem...)
			return filepath.Join(parts...)
		}
		candidates = []candidate{
			{
				name: "Google Chrome", bundleID: "chrome.exe",
				aliases: []string{"chrome", "google chrome", "google-chrome", "chrome.exe"},
				paths: []string{
					joinIf(pf, "Google", "Chrome", "Application", "chrome.exe"),
					joinIf(pf86, "Google", "Chrome", "Application", "chrome.exe"),
					joinIf(localApp, "Google", "Chrome", "Application", "chrome.exe"),
				},
				bins: []string{"chrome.exe", "chrome"},
			},
			{
				name: "Microsoft Edge", bundleID: "msedge.exe",
				aliases: []string{"edge", "microsoft edge", "msedge", "msedge.exe"},
				paths: []string{
					joinIf(pf86, "Microsoft", "Edge", "Application", "msedge.exe"),
					joinIf(pf, "Microsoft", "Edge", "Application", "msedge.exe"),
					joinIf(localApp, "Microsoft", "Edge", "Application", "msedge.exe"),
				},
				bins: []string{"msedge.exe", "msedge"},
			},
			{
				name: "Brave Browser", bundleID: "brave.exe",
				aliases: []string{"brave", "brave browser", "brave.exe"},
				paths: []string{
					joinIf(pf, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
					joinIf(localApp, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
				},
				bins: []string{"brave.exe"},
			},
			{
				name: "Chromium", bundleID: "chromium.exe",
				aliases: []string{"chromium", "chromium.exe"},
				paths: []string{
					joinIf(localApp, "Chromium", "Application", "chrome.exe"),
				},
				bins: []string{"chromium.exe", "chromium"},
			},
		}
	default:
		candidates = []candidate{
			{
				name: "Google Chrome", bundleID: "google-chrome",
				aliases: []string{"chrome", "google chrome", "google-chrome"},
				bins:    []string{"google-chrome", "google-chrome-stable"},
				paths:   []string{"/usr/bin/google-chrome", "/usr/bin/google-chrome-stable"},
			},
			{
				name: "Chromium", bundleID: "chromium",
				aliases: []string{"chromium", "chromium-browser"},
				bins:    []string{"chromium", "chromium-browser"},
				paths:   []string{"/usr/bin/chromium", "/usr/bin/chromium-browser", "/snap/bin/chromium"},
			},
			{
				name: "Microsoft Edge", bundleID: "microsoft-edge",
				aliases: []string{"edge", "microsoft edge", "msedge", "microsoft-edge"},
				bins:    []string{"microsoft-edge", "microsoft-edge-stable"},
				paths:   []string{"/usr/bin/microsoft-edge", "/usr/bin/microsoft-edge-stable"},
			},
			{
				name: "Brave Browser", bundleID: "brave-browser",
				aliases: []string{"brave", "brave browser", "brave-browser"},
				bins:    []string{"brave-browser", "brave"},
				paths:   []string{"/usr/bin/brave-browser"},
			},
		}
	}

	var found []chromiumInstall
	for _, c := range candidates {
		if isAllowed != nil && !isAllowed(c.name, c.name, c.bundleID) {
			continue
		}
		execPath := ""
		for _, p := range c.paths {
			if p == "" {
				continue
			}
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				execPath = p
				break
			}
		}
		if execPath == "" {
			for _, bin := range c.bins {
				if p, err := exec.LookPath(bin); err == nil && p != "" {
					execPath = p
					break
				}
			}
		}
		if execPath != "" {
			found = append(found, chromiumInstall{
				Name:       c.name,
				BundleID:   c.bundleID,
				Executable: execPath,
				Aliases:    c.aliases,
			})
		}
	}
	return found
}

func matchChromiumInstall(installs []chromiumInstall, query string) (chromiumInstall, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		if len(installs) > 0 {
			return installs[0], true
		}
		return chromiumInstall{}, false
	}
	for _, inst := range installs {
		if strings.ToLower(inst.Name) == q || strings.ToLower(inst.BundleID) == q {
			return inst, true
		}
		for _, a := range inst.Aliases {
			if a == q {
				return inst, true
			}
		}
	}
	for _, inst := range installs {
		if strings.Contains(strings.ToLower(inst.Name), q) {
			return inst, true
		}
	}
	return chromiumInstall{}, false
}

func candidateDevToolsActivePortFiles() []struct {
	browser string
	path    string
} {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	type entry struct {
		browser string
		path    string
	}
	var raw []entry
	raw = append(raw, entry{
		browser: "GBX Managed Profile",
		path:    filepath.Join(home, ".gbx", "cdp-profile", "DevToolsActivePort"),
	})

	switch runtime.GOOS {
	case "darwin":
		appSup := filepath.Join(home, "Library", "Application Support")
		raw = append(raw,
			entry{"Google Chrome", filepath.Join(appSup, "Google", "Chrome", "DevToolsActivePort")},
			entry{"Google Chrome Canary", filepath.Join(appSup, "Google", "Chrome Canary", "DevToolsActivePort")},
			entry{"Chromium", filepath.Join(appSup, "Chromium", "DevToolsActivePort")},
			entry{"Microsoft Edge", filepath.Join(appSup, "Microsoft Edge", "DevToolsActivePort")},
			entry{"Brave Browser", filepath.Join(appSup, "BraveSoftware", "Brave-Browser", "DevToolsActivePort")},
			entry{"Arc", filepath.Join(appSup, "Arc", "User Data", "DevToolsActivePort")},
			entry{"Vivaldi", filepath.Join(appSup, "Vivaldi", "DevToolsActivePort")},
		)
	case "windows":
		localApp := os.Getenv("LOCALAPPDATA")
		if localApp != "" {
			raw = append(raw,
				entry{"Google Chrome", filepath.Join(localApp, "Google", "Chrome", "User Data", "DevToolsActivePort")},
				entry{"Microsoft Edge", filepath.Join(localApp, "Microsoft", "Edge", "User Data", "DevToolsActivePort")},
				entry{"Brave Browser", filepath.Join(localApp, "BraveSoftware", "Brave-Browser", "User Data", "DevToolsActivePort")},
				entry{"Chromium", filepath.Join(localApp, "Chromium", "User Data", "DevToolsActivePort")},
			)
		}
	default:
		cfgDir := os.Getenv("XDG_CONFIG_HOME")
		if cfgDir == "" {
			cfgDir = filepath.Join(home, ".config")
		}
		raw = append(raw,
			entry{"Google Chrome", filepath.Join(cfgDir, "google-chrome", "DevToolsActivePort")},
			entry{"Chromium", filepath.Join(cfgDir, "chromium", "DevToolsActivePort")},
			entry{"Microsoft Edge", filepath.Join(cfgDir, "microsoft-edge", "DevToolsActivePort")},
			entry{"Brave Browser", filepath.Join(cfgDir, "BraveSoftware", "Brave-Browser", "DevToolsActivePort")},
		)
	}

	out := make([]struct {
		browser string
		path    string
	}, len(raw))
	for i, e := range raw {
		out[i].browser = e.browser
		out[i].path = e.path
	}
	return out
}

func readDevToolsActivePortFile(path string) (httpURL, wsURL string, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", false
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(lines) < 1 {
		return "", "", false
	}
	portStr := strings.TrimSpace(lines[0])
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return "", "", false
	}
	addr := net.JoinHostPort("127.0.0.1", portStr)
	conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
	if err != nil {
		return "", "", false
	}
	_ = conn.Close()

	httpURL = "http://" + addr
	if len(lines) >= 2 {
		wsPath := strings.TrimSpace(lines[1])
		if strings.HasPrefix(wsPath, "/") {
			wsURL = "ws://" + addr + wsPath
		}
	}
	return httpURL, wsURL, true
}

func discoverLocalCDPEndpoints(ctx context.Context) []discoveredCDPEndpoint {
	var found []discoveredCDPEndpoint
	seen := make(map[string]bool)

	add := func(ep discoveredCDPEndpoint) {
		key := ep.WSURL
		if key == "" {
			key = ep.HTTPURL
		}
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		found = append(found, ep)
	}

	if envURL := strings.TrimSpace(os.Getenv("GBX_CDP_URL")); envURL != "" {
		if u, err := validateLoopbackCDPURL(envURL); err == nil {
			ep := discoveredCDPEndpoint{Source: "env:GBX_CDP_URL"}
			if u.Scheme == "ws" {
				ep.WSURL = u.String()
				ep.HTTPURL = "http://" + u.Host
			} else {
				ep.HTTPURL = "http://" + u.Host
			}
			add(ep)
		}
	}

	// Probe standard local remote-debugging port 9222.
	probeCtx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	if ver, err := fetchCDPVersion(probeCtx, "http://127.0.0.1:9222"); err == nil {
		add(discoveredCDPEndpoint{
			Source:  "port:9222",
			HTTPURL: "http://127.0.0.1:9222",
			WSURL:   ver.WebSocketDebuggerURL,
			Browser: ver.Browser,
		})
	}
	cancel()

	// Scan Chrome 136+ / Chromium DevToolsActivePort files (e.g. chrome://inspect/#remote-debugging).
	for _, cand := range candidateDevToolsActivePortFiles() {
		httpURL, wsURL, ok := readDevToolsActivePortFile(cand.path)
		if !ok {
			continue
		}
		add(discoveredCDPEndpoint{
			Source:  "DevToolsActivePort:" + cand.browser,
			HTTPURL: httpURL,
			WSURL:   wsURL,
			Browser: cand.browser,
		})
	}

	return found
}

type cdpLaunchOptions struct {
	Browser     string
	Headless    bool
	Ephemeral   bool
	UserDataDir string
	URL         string
	Width       int
	Height      int
}

func validateCDPUserDataDir(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", errors.New("user_data_dir must not contain NUL bytes")
	}
	for _, seg := range strings.Split(strings.ReplaceAll(trimmed, "\\", "/"), "/") {
		if seg == ".." {
			return "", fmt.Errorf("invalid user_data_dir %q: '..' traversal is not allowed", raw)
		}
	}
	expanded := expandUserLogPath(trimmed)
	if !filepath.IsAbs(expanded) {
		return "", fmt.Errorf("invalid user_data_dir %q: must be an absolute path", raw)
	}
	if fi, err := os.Lstat(expanded); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("invalid user_data_dir %q: symlinks are not allowed", raw)
		}
		if !fi.IsDir() {
			return "", fmt.Errorf("invalid user_data_dir %q: path is not a directory", raw)
		}
	}
	return expanded, nil
}

func launchManagedCDPBrowser(ctx context.Context, opts cdpLaunchOptions, isAllowed func(appName, bundleName, bundleID string) bool) (*managedCDPBrowser, error) {
	installs := discoverInstalledChromiumBrowsers(isAllowed)
	if len(installs) == 0 {
		return nil, errors.New("no permitted Chromium-based browser (Chrome, Edge, Brave, Chromium, Arc, Vivaldi) found on this machine")
	}
	inst, ok := matchChromiumInstall(installs, opts.Browser)
	if !ok {
		names := make([]string, 0, len(installs))
		for _, in := range installs {
			names = append(names, in.Name)
		}
		return nil, fmt.Errorf("requested browser %q not found; available local Chromium browsers: %s", opts.Browser, strings.Join(names, ", "))
	}

	var userDataDir string
	ephemeral := opts.Ephemeral
	if strings.TrimSpace(opts.UserDataDir) != "" {
		cleanDir, err := validateCDPUserDataDir(opts.UserDataDir)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(cleanDir, 0o700); err != nil {
			return nil, fmt.Errorf("create user_data_dir: %w", err)
		}
		userDataDir = cleanDir
		ephemeral = false
	} else if ephemeral {
		tmpDir, err := os.MkdirTemp("", "gbx-cdp-profile-*")
		if err != nil {
			return nil, fmt.Errorf("create ephemeral CDP profile dir: %w", err)
		}
		userDataDir = tmpDir
	} else {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			tmpDir, terr := os.MkdirTemp("", "gbx-cdp-profile-*")
			if terr != nil {
				return nil, fmt.Errorf("create fallback CDP profile dir: %w", terr)
			}
			userDataDir = tmpDir
			ephemeral = true
		} else {
			userDataDir = filepath.Join(home, ".gbx", "cdp-profile")
			if err := os.MkdirAll(userDataDir, 0o700); err != nil {
				return nil, fmt.Errorf("create persistent CDP profile dir: %w", err)
			}
		}
	}

	// Remove any stale DevToolsActivePort file in our managed profile dir before launching.
	activePortPath := filepath.Join(userDataDir, "DevToolsActivePort")
	_ = os.Remove(activePortPath)

	width := opts.Width
	height := opts.Height
	if width <= 0 {
		width = 1280
	}
	if height <= 0 {
		height = 800
	}

	startURL := strings.TrimSpace(opts.URL)
	if startURL == "" {
		startURL = "about:blank"
	} else if err := validateBrowserNavigationURL(startURL); err != nil {
		if ephemeral {
			_ = os.RemoveAll(userDataDir)
		}
		return nil, err
	}

	args := []string{
		"--remote-debugging-port=0",
		"--remote-debugging-address=127.0.0.1",
		"--user-data-dir=" + userDataDir,
		fmt.Sprintf("--window-size=%d,%d", width, height),
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-sync",
		"--metrics-recording-only",
		"--disable-features=Translate,MediaRouter",
	}
	if opts.Headless {
		args = append(args, "--headless=new", "--disable-gpu")
	}
	args = append(args, startURL)

	cmd := exec.Command(inst.Executable, args...)
	cmd.Env = commandEnv()
	process.ConfigureGroup(cmd)
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		if ephemeral {
			_ = os.RemoveAll(userDataDir)
		}
		return nil, fmt.Errorf("pipe browser stderr: %w", err)
	}
	cmd.Stdout = io.Discard

	if err := cmd.Start(); err != nil {
		if ephemeral {
			_ = os.RemoveAll(userDataDir)
		}
		return nil, fmt.Errorf("launch %s: %w", inst.Name, err)
	}

	exitDone := make(chan struct{})
	exitErrCh := make(chan error, 1)
	go func() {
		exitErrCh <- cmd.Wait()
		close(exitDone)
	}()

	wsFoundCh := make(chan string, 1)
	stderrTail := &boundedTailBuffer{max: 4096}
	go func() {
		scanner := bufio.NewScanner(stderrPipe)
		scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
		for scanner.Scan() {
			line := scanner.Text()
			_, _ = stderrTail.Write([]byte(line + "\n"))
			if m := devToolsListeningRe.FindStringSubmatch(line); len(m) == 2 {
				select {
				case wsFoundCh <- strings.TrimSpace(m[1]):
				default:
				}
			}
		}
		_, _ = io.Copy(io.Discard, stderrPipe)
	}()

	launchTimeout := 15 * time.Second
	launchCtx, cancel := context.WithTimeout(ctx, launchTimeout)
	defer cancel()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	var wsURL, httpURL string
	for wsURL == "" && httpURL == "" {
		select {
		case foundWS := <-wsFoundCh:
			if u, err := validateLoopbackCDPURL(foundWS); err == nil {
				wsURL = u.String()
				httpURL = "http://" + u.Host
			}
		case <-ticker.C:
			if h, w, ok := readDevToolsActivePortFile(activePortPath); ok {
				httpURL = h
				wsURL = w
			}
		case werr := <-exitErrCh:
			if ephemeral {
				_ = os.RemoveAll(userDataDir)
			}
			tail := strings.TrimSpace(stderrTail.String())
			if tail != "" {
				return nil, fmt.Errorf("%s exited before CDP became ready (%v): %s", inst.Name, werr, tail)
			}
			return nil, fmt.Errorf("%s exited before CDP became ready (%v)", inst.Name, werr)
		case <-launchCtx.Done():
			process.KillTree(cmd)
			select {
			case <-exitDone:
			case <-time.After(2 * time.Second):
			}
			if ephemeral {
				_ = os.RemoveAll(userDataDir)
			}
			tail := strings.TrimSpace(stderrTail.String())
			if tail != "" {
				return nil, fmt.Errorf("timed out waiting for %s CDP endpoint: %s", inst.Name, tail)
			}
			return nil, fmt.Errorf("timed out after %s waiting for %s CDP endpoint", launchTimeout, inst.Name)
		}
	}

	return &managedCDPBrowser{
		cmd:         cmd,
		pid:         cmd.Process.Pid,
		browserName: inst.Name,
		bundleID:    inst.BundleID,
		executable:  inst.Executable,
		httpURL:     httpURL,
		wsURL:       wsURL,
		userDataDir: userDataDir,
		ephemeral:   ephemeral,
		headless:    opts.Headless,
		exitDone:    exitDone,
	}, nil
}

func validateBrowserNavigationURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("url is required and must be non-empty")
	}
	if strings.EqualFold(trimmed, "about:blank") {
		return nil
	}
	u, err := urlParseStrict(trimmed)
	if err != nil {
		return err
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if strings.TrimSpace(u.Host) == "" {
			return fmt.Errorf("invalid url %q: missing host", raw)
		}
		return nil
	default:
		return fmt.Errorf("unsupported url scheme %q in %q; only http://, https://, and about:blank are allowed", u.Scheme, raw)
	}
}
