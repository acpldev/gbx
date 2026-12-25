package mcpserver

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/acpldev/gbx/internal/paths"
)

// MobileColorQuery searches a screenshot for connected regions matching an RGB hex color.
// Useful for locating colored badges, indicators, sliders, icons, or canvas objects on
// UIs where Accessibility trees are sparse.
type MobileColorQuery struct {
	Name       string        `json:"name,omitempty"`
	Hex        string        `json:"hex"`                   // e.g. "#FF3B30" or "FF3B30"
	Tolerance  int           `json:"tolerance,omitempty"`   // per-channel Euclidean RGB distance (default 28, range 1..200)
	CoordSpace string        `json:"coord_space,omitempty"` // default coord_space for Region ("device" | "percent" | "fraction")
	Region     *MobileRegion `json:"region,omitempty"`      // optional crop (device pixels by default, or coord_space='percent'|'fraction')
	MinArea    int           `json:"min_area,omitempty"`    // minimum connected pixels on analysis grid (default 12)
	MaxResults int           `json:"max_results,omitempty"`
}

// MobileColorMatch is one detected connected color region with its exact centroid and box.
type MobileColorMatch struct {
	Name   string     `json:"name,omitempty"`
	X      float64    `json:"x"`                 // centroid X in device pixels
	Y      float64    `json:"y"`                 // centroid Y in device pixels
	ImageX float64    `json:"image_x,omitempty"` // centroid X in screenshot image pixels
	ImageY float64    `json:"image_y,omitempty"` // centroid Y in screenshot image pixels
	Box    [4]float64 `json:"box"`               // [x, y, width, height] in device pixels
	Area   int        `json:"area"`              // approximate device-pixel area
}

// MobileSamplePoint describes a single pixel coordinate to probe on a screenshot frame.
type MobileSamplePoint struct {
	Name       string  `json:"name,omitempty"`
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	CoordSpace string  `json:"coord_space,omitempty"` // "device" (default) | "percent" | "fraction" | "image"
}

// MobileSampledPoint holds the sampled RGB color at a resolved device-pixel coordinate.
type MobileSampledPoint struct {
	Name string `json:"name,omitempty"`
	X    int    `json:"x"`
	Y    int    `json:"y"`
	R    int    `json:"r"`
	G    int    `json:"g"`
	B    int    `json:"b"`
	Hex  string `json:"hex"`
}

// resolveMobileRegion converts a MobileRegion with coord_space='percent'|'fraction' into
// device-pixel coordinates against (devW, devH). Regions with empty or 'device' coord_space
// are returned unchanged.
func resolveMobileRegion(region *MobileRegion, devW, devH int) (*MobileRegion, error) {
	if region == nil || region.Width <= 0 || region.Height <= 0 || devW <= 0 || devH <= 0 {
		return region, nil
	}
	space := strings.ToLower(strings.TrimSpace(region.CoordSpace))
	switch space {
	case "", "device":
		return region, nil
	case "fraction":
		const eps = 1e-6
		for _, v := range []float64{region.X, region.Y, region.Width, region.Height} {
			if v < -eps || v > 1.0+eps {
				return nil, fmt.Errorf("region coord_space='fraction' expects values in 0..1 (got %.4g); use coord_space='percent' for 0..100", v)
			}
		}
		return &MobileRegion{
			X:          region.X * float64(devW),
			Y:          region.Y * float64(devH),
			Width:      region.Width * float64(devW),
			Height:     region.Height * float64(devH),
			CoordSpace: "device",
		}, nil
	case "percent":
		div := 1.0
		for _, v := range []float64{region.X, region.Y, region.Width, region.Height} {
			if math.Abs(v) > 1.0 {
				div = 100.0
				break
			}
		}
		return &MobileRegion{
			X:          (region.X / div) * float64(devW),
			Y:          (region.Y / div) * float64(devH),
			Width:      (region.Width / div) * float64(devW),
			Height:     (region.Height / div) * float64(devH),
			CoordSpace: "device",
		}, nil
	default:
		return nil, fmt.Errorf("unsupported region coord_space %q (expected 'device', 'percent', or 'fraction')", region.CoordSpace)
	}
}

// decodeAndroidRawGzipScreencap decodes `adb exec-out "screencap | gzip -1"` output
// (lossless raw RGBA compressed with fast level-1 gzip, ~3-4x faster than PNG on Wi-Fi).
func decodeAndroidRawGzipScreencap(data []byte) (*image.RGBA, bool) {
	if len(data) < 20 || data[0] != 0x1f || data[1] != 0x8b {
		return nil, false
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, false
	}
	defer zr.Close()
	// Bound decompressed raw frame size to 64 MiB (e.g. up to ~4K RGBA).
	raw, err := io.ReadAll(io.LimitReader(zr, (64<<20)+1))
	if err != nil || len(raw) > (64<<20) {
		return nil, false
	}
	return decodeAndroidRawScreencap(raw)
}

func sampleRGB(img image.Image, x, y int) (int, int, int) {
	switch s := img.(type) {
	case *image.RGBA:
		i := (y-s.Rect.Min.Y)*s.Stride + (x-s.Rect.Min.X)*4
		return int(s.Pix[i]), int(s.Pix[i+1]), int(s.Pix[i+2])
	case *image.NRGBA:
		i := (y-s.Rect.Min.Y)*s.Stride + (x-s.Rect.Min.X)*4
		return int(s.Pix[i]), int(s.Pix[i+1]), int(s.Pix[i+2])
	default:
		r, g, b, _ := img.At(x, y).RGBA()
		return int(r >> 8), int(g >> 8), int(b >> 8)
	}
}

// sampleMobilePoints probes RGB colors on the clean full-resolution frame img.
func sampleMobilePoints(img image.Image, pts []MobileSamplePoint, meta mobileShotMeta) ([]MobileSampledPoint, error) {
	if img == nil || len(pts) == 0 {
		return nil, nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, nil
	}
	percentDiv := 1.0
	for _, pt := range pts {
		if strings.EqualFold(strings.TrimSpace(pt.CoordSpace), "percent") {
			if math.Abs(pt.X) > 1.0 || math.Abs(pt.Y) > 1.0 {
				percentDiv = 100.0
				break
			}
		}
	}
	out := make([]MobileSampledPoint, 0, len(pts))
	for _, pt := range pts {
		space := strings.ToLower(strings.TrimSpace(pt.CoordSpace))
		var dx, dy float64
		switch space {
		case "", "device":
			dx, dy = pt.X, pt.Y
		case "percent":
			dx = (pt.X / percentDiv) * float64(w)
			dy = (pt.Y / percentDiv) * float64(h)
		case "fraction":
			const eps = 1e-6
			if pt.X < -eps || pt.X > 1.0+eps || pt.Y < -eps || pt.Y > 1.0+eps {
				return nil, fmt.Errorf("sample_points coord_space='fraction' expects x/y in 0..1 (got %.4g, %.4g); use coord_space='percent' for 0..100", pt.X, pt.Y)
			}
			dx = pt.X * float64(w)
			dy = pt.Y * float64(h)
		case "image":
			sx, sy := meta.ScaleX, meta.ScaleY
			if sx <= 0 {
				sx = 1.0
			}
			if sy <= 0 {
				sy = 1.0
			}
			dx = float64(meta.CropX) + pt.X*sx
			dy = float64(meta.CropY) + pt.Y*sy
		default:
			return nil, fmt.Errorf("unsupported sample_points coord_space %q (expected 'device', 'percent', 'fraction', or 'image')", pt.CoordSpace)
		}
		px := clampInt(int(math.Round(dx)), 0, w-1)
		py := clampInt(int(math.Round(dy)), 0, h-1)
		r, g, bv := sampleRGB(img, b.Min.X+px, b.Min.Y+py)
		out = append(out, MobileSampledPoint{
			Name: strings.TrimSpace(pt.Name),
			X:    px,
			Y:    py,
			R:    r,
			G:    g,
			B:    bv,
			Hex:  fmt.Sprintf("#%02X%02X%02X", r, g, bv),
		})
	}
	return out, nil
}

// computeFrameDiffMetrics returns both the mean normalized RGB difference in [0.0, 1.0]
// and the fraction of sampled grid cells exceeding perCellGate ('hotRatio') inside an
// optional region (device, percent, or fraction).
func computeFrameDiffMetrics(a, b image.Image, region *MobileRegion, threshold float64) (float64, float64) {
	if a == nil || b == nil {
		return 1.0, 1.0
	}
	ba, bb := a.Bounds(), b.Bounds()
	w := minInt(ba.Dx(), bb.Dx())
	h := minInt(ba.Dy(), bb.Dy())
	if w <= 0 || h <= 0 {
		return 1.0, 1.0
	}
	resolved, err := resolveMobileRegion(region, w, h)
	if err != nil {
		resolved = region
	}
	rx, ry, rw, rh := 0, 0, w, h
	if resolved != nil && resolved.Width > 0 && resolved.Height > 0 {
		rx = clampInt(int(math.Round(resolved.X)), 0, w-1)
		ry = clampInt(int(math.Round(resolved.Y)), 0, h-1)
		rw = clampInt(int(math.Round(resolved.Width)), 1, w-rx)
		rh = clampInt(int(math.Round(resolved.Height)), 1, h-ry)
	}
	perCellGate := math.Max(0.08, threshold*4.0)
	stepX := maxInt(1, rw/160)
	stepY := maxInt(1, rh/160)
	var sum float64
	var count, hot int
	for y := ry; y < ry+rh; y += stepY {
		ay := ba.Min.Y + y
		by := bb.Min.Y + y
		for x := rx; x < rx+rw; x += stepX {
			ar, ag, ab := sampleRGB(a, ba.Min.X+x, ay)
			br, bg, bbv := sampleRGB(b, bb.Min.X+x, by)
			dr := ar - br
			if dr < 0 {
				dr = -dr
			}
			dg := ag - bg
			if dg < 0 {
				dg = -dg
			}
			db := ab - bbv
			if db < 0 {
				db = -db
			}
			cellDiff := float64(dr+dg+db) / (3.0 * 255.0)
			sum += cellDiff
			if cellDiff >= perCellGate {
				hot++
			}
			count++
		}
	}
	if count == 0 {
		return 0, 0
	}
	return sum / float64(count), float64(hot) / float64(count)
}

func frameDiffExceeded(meanDiff, hotRatio, threshold float64) bool {
	return meanDiff >= threshold || hotRatio >= math.Max(0.0035, threshold*0.5)
}

// computeNormalizedFrameDiff returns the mean normalized RGB difference in [0.0, 1.0]
// between two frames inside an optional device-pixel (or percent/fraction) region.
func computeNormalizedFrameDiff(a, b image.Image, region *MobileRegion) float64 {
	mean, _ := computeFrameDiffMetrics(a, b, region, 0.008)
	return mean
}

func parseHexRGB(raw string) (color.RGBA, error) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "#")
	if len(s) == 3 {
		s = string([]byte{s[0], s[0], s[1], s[1], s[2], s[2]})
	}
	if len(s) != 6 {
		return color.RGBA{}, errors.New("hex color must be 6 hex digits (e.g. #FF3B30)")
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return color.RGBA{}, err
	}
	return color.RGBA{
		R: uint8((v >> 16) & 0xFF),
		G: uint8((v >> 8) & 0xFF),
		B: uint8(v & 0xFF),
		A: 255,
	}, nil
}

// findColorBlobs runs a fast pure-Go connected-component color search on img and returns
// area-weighted centroids and bounding boxes in both device and screenshot coordinates.
func findColorBlobs(img image.Image, queries []MobileColorQuery, meta mobileShotMeta) []MobileColorMatch {
	if img == nil || len(queries) == 0 {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	// Downsample step keeps BFS sub-5ms even on full 2K+ device frames.
	step := 1
	longest := maxInt(w, h)
	if longest > 1280 {
		step = 2
	}
	if longest > 2400 {
		step = 3
	}

	var results []MobileColorMatch
	for qi, q := range queries {
		target, err := parseHexRGB(q.Hex)
		if err != nil {
			continue
		}
		tol := q.Tolerance
		if tol <= 0 {
			tol = 28
		}
		tol = clampInt(tol, 1, 200)
		tolSq := tol * tol

		minArea := q.MinArea
		if minArea <= 0 {
			minArea = 12
		}
		maxRes := q.MaxResults
		if maxRes <= 0 {
			maxRes = 5
		}
		maxRes = clampInt(maxRes, 1, 20)

		qReg, rErr := resolveMobileRegion(q.Region, w, h)
		if rErr != nil {
			qReg = q.Region
		}
		rx, ry, rw, rh := 0, 0, w, h
		if qReg != nil && qReg.Width > 0 && qReg.Height > 0 {
			rx = clampInt(int(math.Round(qReg.X)), 0, w-1)
			ry = clampInt(int(math.Round(qReg.Y)), 0, h-1)
			rw = clampInt(int(math.Round(qReg.Width)), 1, w-rx)
			rh = clampInt(int(math.Round(qReg.Height)), 1, h-ry)
		}

		gw := (rw + step - 1) / step
		gh := (rh + step - 1) / step
		if gw <= 0 || gh <= 0 {
			continue
		}
		mask := make([]bool, gw*gh)
		tr, tg, tb := int(target.R), int(target.G), int(target.B)
		for gy := 0; gy < gh; gy++ {
			py := b.Min.Y + ry + gy*step
			rowOff := gy * gw
			for gx := 0; gx < gw; gx++ {
				px := b.Min.X + rx + gx*step
				r, g, bv := sampleRGB(img, px, py)
				dr, dg, db := r-tr, g-tg, bv-tb
				if dr*dr+dg*dg+db*db <= tolSq {
					mask[rowOff+gx] = true
				}
			}
		}

		visited := make([]bool, gw*gh)
		type blob struct {
			minX, minY, maxX, maxY int
			sumX, sumY             float64
			count                  int
		}
		var blobs []blob
		queue := make([]int, 0, 256)
		minGridCells := maxInt(1, minArea/(step*step))

		for gy := 0; gy < gh; gy++ {
			for gx := 0; gx < gw; gx++ {
				start := gy*gw + gx
				if !mask[start] || visited[start] {
					continue
				}
				visited[start] = true
				queue = queue[:0]
				queue = append(queue, start)
				bl := blob{minX: gx, minY: gy, maxX: gx, maxY: gy}
				for head := 0; head < len(queue); head++ {
					cur := queue[head]
					cx := cur % gw
					cy := cur / gw
					bl.count++
					bl.sumX += float64(cx)
					bl.sumY += float64(cy)
					if cx < bl.minX {
						bl.minX = cx
					}
					if cx > bl.maxX {
						bl.maxX = cx
					}
					if cy < bl.minY {
						bl.minY = cy
					}
					if cy > bl.maxY {
						bl.maxY = cy
					}
					// 4-neighbor flood fill.
					if cx > 0 {
						n := cur - 1
						if mask[n] && !visited[n] {
							visited[n] = true
							queue = append(queue, n)
						}
					}
					if cx+1 < gw {
						n := cur + 1
						if mask[n] && !visited[n] {
							visited[n] = true
							queue = append(queue, n)
						}
					}
					if cy > 0 {
						n := cur - gw
						if mask[n] && !visited[n] {
							visited[n] = true
							queue = append(queue, n)
						}
					}
					if cy+1 < gh {
						n := cur + gw
						if mask[n] && !visited[n] {
							visited[n] = true
							queue = append(queue, n)
						}
					}
				}
				if bl.count >= minGridCells {
					blobs = append(blobs, bl)
				}
			}
		}

		sort.Slice(blobs, func(i, j int) bool {
			return blobs[i].count > blobs[j].count
		})
		if len(blobs) > maxRes {
			blobs = blobs[:maxRes]
		}

		label := strings.TrimSpace(q.Name)
		if label == "" {
			label = "color_" + strconv.Itoa(qi+1)
		}
		for _, bl := range blobs {
			devX := float64(rx) + (bl.sumX/float64(bl.count))*float64(step)
			devY := float64(ry) + (bl.sumY/float64(bl.count))*float64(step)
			bx := float64(rx + bl.minX*step)
			by := float64(ry + bl.minY*step)
			bw := float64((bl.maxX - bl.minX + 1) * step)
			bh := float64((bl.maxY - bl.minY + 1) * step)
			m := MobileColorMatch{
				Name: label,
				X:    math.Round(devX*10) / 10,
				Y:    math.Round(devY*10) / 10,
				Box:  [4]float64{bx, by, bw, bh},
				Area: bl.count * step * step,
			}
			if meta.ScaleX > 0 && meta.ScaleY > 0 {
				m.ImageX = math.Round(((devX-float64(meta.CropX))/meta.ScaleX)*10) / 10
				m.ImageY = math.Round(((devY-float64(meta.CropY))/meta.ScaleY)*10) / 10
			}
			results = append(results, m)
		}
	}
	return results
}

var (
	reAndroidCurrentFocus = regexp.MustCompile(`mCurrentFocus=Window\{[^\s}]+\s+\S+\s+([A-Za-z0-9._]+/[A-Za-z0-9._$]+)\}`)
	reAndroidFocusedApp   = regexp.MustCompile(`mFocusedApp=.*?\s([A-Za-z0-9._]+/[A-Za-z0-9._$]+)\b`)
	reAndroidResumedAct   = regexp.MustCompile(`(?:mResumedActivity|topResumedActivity).*?\s([A-Za-z0-9._]+/[A-Za-z0-9._$]+)\b`)
)

// parseAndroidCurrentApp extracts the foreground package/activity component from dumpsys output.
func parseAndroidCurrentApp(out string) string {
	for _, re := range []*regexp.Regexp{reAndroidCurrentFocus, reAndroidFocusedApp, reAndroidResumedAct} {
		if m := re.FindStringSubmatch(out); len(m) == 2 {
			return m[1]
		}
	}
	return ""
}

var reNonSafeSerial = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// saveMobileFrame atomically writes the clean full-resolution frame either to an explicit
// validated absolute outputPath or into GBX's managed cache directory
// (<cache>/mobile-frames/<device>-latest.<ext>). When rawPNG already contains the clean
// lossless PNG stream and saveFormat is 'png', it writes rawPNG directly without re-encoding.
func saveMobileFrame(serial, outputPath, saveFormat string, img image.Image, rawPNG []byte) (string, string, int, int, error) {
	if img == nil {
		return "", "", 0, 0, errors.New("cannot save empty mobile frame")
	}
	bnds := img.Bounds()
	w, h := bnds.Dx(), bnds.Dy()
	fmtLower := strings.ToLower(strings.TrimSpace(saveFormat))
	if fmtLower == "" {
		if strings.HasSuffix(strings.ToLower(strings.TrimSpace(outputPath)), ".jpg") || strings.HasSuffix(strings.ToLower(strings.TrimSpace(outputPath)), ".jpeg") {
			fmtLower = "jpeg"
		} else {
			fmtLower = "png"
		}
	}
	if fmtLower != "png" && fmtLower != "jpeg" {
		return "", "", 0, 0, fmt.Errorf("invalid save_format %q (expected 'png' or 'jpeg')", saveFormat)
	}
	ext := ".png"
	mime := "image/png"
	if fmtLower == "jpeg" {
		ext = ".jpg"
		mime = "image/jpeg"
	}

	var target, dir, prefix string
	if strings.TrimSpace(outputPath) != "" {
		cleanPath, err := validateSafeCUAOutputPath(outputPath)
		if err != nil {
			return "", "", 0, 0, err
		}
		target = cleanPath
		dir = filepath.Dir(target)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", "", 0, 0, err
		}
		prefix = filepath.Base(target)
	} else {
		cacheDir, err := paths.CacheDir()
		if err != nil || strings.TrimSpace(cacheDir) == "" {
			cacheDir = filepath.Join(os.TempDir(), "gbx-cache")
		}
		dir = filepath.Join(cacheDir, "mobile-frames")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", "", 0, 0, err
		}
		cleanID := strings.Trim(reNonSafeSerial.ReplaceAllString(strings.TrimSpace(serial), "_"), "._-")
		if cleanID == "" {
			cleanID = "device"
		}
		target = filepath.Join(dir, cleanID+"-latest"+ext)
		prefix = cleanID
	}

	tmpFile, err := os.CreateTemp(dir, prefix+"-*"+ext+".tmp")
	if err != nil {
		return "", "", 0, 0, err
	}
	tmpPath := tmpFile.Name()
	var writeErr error
	if fmtLower == "jpeg" {
		writeErr = jpeg.Encode(tmpFile, img, &jpeg.Options{Quality: 90})
	} else if len(rawPNG) > 8 && bytes.HasPrefix(rawPNG, []byte{0x89, 'P', 'N', 'G'}) {
		_, writeErr = tmpFile.Write(rawPNG)
	} else {
		enc := png.Encoder{CompressionLevel: png.BestSpeed}
		writeErr = enc.Encode(tmpFile, img)
	}
	closeErr := tmpFile.Close()
	if writeErr != nil {
		_ = os.Remove(tmpPath)
		return "", "", 0, 0, writeErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", "", 0, 0, closeErr
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return "", "", 0, 0, err
	}
	return target, mime, w, h, nil
}

// saveMobileFrameTemp atomically writes the full-resolution, unannotated lossless PNG frame
// into GBX's managed cache directory (<cache>/mobile-frames/<device>-latest.png).
func saveMobileFrameTemp(serial string, img image.Image) (string, error) {
	p, _, _, _, err := saveMobileFrame(serial, "", "png", img, nil)
	return p, err
}

// MobileVisualElement is a visually detected UI control, icon, or canvas object
// addressable directly via mobile_act(ref="v1"...) or device/image coordinates.
type MobileVisualElement struct {
	Ref       string     `json:"ref"`                 // "v1", "v2", ...
	X         float64    `json:"x"`                   // centroid X in device pixels
	Y         float64    `json:"y"`                   // centroid Y in device pixels
	ImageX    float64    `json:"image_x,omitempty"`   // centroid X in screenshot image pixels
	ImageY    float64    `json:"image_y,omitempty"`   // centroid Y in screenshot image pixels
	Box       [4]float64 `json:"box,omitempty"`       // [x, y, width, height] in device pixels
	Area      int        `json:"area,omitempty"`      // bounding box area in device px^2
	Roundness float64    `json:"roundness,omitempty"` // 0..1 circularity score (1.0 = circle)
}

// detectVisualBoxes runs a fast pure-Go Sobel edge + morphological dilation + BFS
// connected-component detector on a clean screenshot frame. Used on iOS, cropped
// regions, droidsim, or Android hosts without Google's Android CLI installed.
func detectVisualBoxes(img image.Image, region *MobileRegion, minRound float64, maxBoxes int, meta mobileShotMeta) []MobileVisualElement {
	if img == nil {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 8 || h <= 8 {
		return nil
	}
	if maxBoxes <= 0 {
		maxBoxes = 40
	}
	maxBoxes = clampInt(maxBoxes, 1, 80)
	if minRound < 0 {
		minRound = 0
	} else if minRound > 1 {
		minRound = 1
	}

	vReg, rErr := resolveMobileRegion(region, w, h)
	if rErr != nil {
		vReg = region
	}
	rx, ry, rw, rh := 0, 0, w, h
	if vReg != nil && vReg.Width > 0 && vReg.Height > 0 {
		rx = clampInt(int(math.Round(vReg.X)), 0, w-1)
		ry = clampInt(int(math.Round(vReg.Y)), 0, h-1)
		rw = clampInt(int(math.Round(vReg.Width)), 1, w-rx)
		rh = clampInt(int(math.Round(vReg.Height)), 1, h-ry)
	}

	step := maxInt(1, maxInt(rw, rh)/480)
	gw := rw / step
	gh := rh / step
	if gw < 4 || gh < 4 {
		return nil
	}

	gray := make([]uint8, gw*gh)
	for y := 0; y < gh; y++ {
		sy := b.Min.Y + ry + minInt(rh-1, y*step)
		rowOff := y * gw
		for x := 0; x < gw; x++ {
			sx := b.Min.X + rx + minInt(rw-1, x*step)
			r, g, bv := sampleRGB(img, sx, sy)
			gray[rowOff+x] = uint8((r*77 + g*150 + bv*29) >> 8)
		}
	}

	// 3x3 Sobel gradient magnitude.
	edge := make([]uint8, gw*gh)
	const edgeThresh = 45 * 4
	for y := 1; y < gh-1; y++ {
		r0 := (y - 1) * gw
		r1 := y * gw
		r2 := (y + 1) * gw
		for x := 1; x < gw-1; x++ {
			gx := -int(gray[r0+x-1]) + int(gray[r0+x+1]) -
				2*int(gray[r1+x-1]) + 2*int(gray[r1+x+1]) -
				int(gray[r2+x-1]) + int(gray[r2+x+1])
			gy := -int(gray[r0+x-1]) - 2*int(gray[r0+x]) - int(gray[r0+x+1]) +
				int(gray[r2+x-1]) + 2*int(gray[r2+x]) + int(gray[r2+x+1])
			if gx < 0 {
				gx = -gx
			}
			if gy < 0 {
				gy = -gy
			}
			if gx+gy >= edgeThresh {
				edge[r1+x] = 1
			}
		}
	}

	// 2-pass cross dilation bridges broken edge outlines on icons/buttons.
	mask := edge
	for pass := 0; pass < 2; pass++ {
		nxt := make([]uint8, gw*gh)
		for y := 1; y < gh-1; y++ {
			row := y * gw
			for x := 1; x < gw-1; x++ {
				if mask[row+x] != 0 || mask[row+x-1] != 0 || mask[row+x+1] != 0 ||
					mask[row-gw+x] != 0 || mask[row+gw+x] != 0 {
					nxt[row+x] = 1
				}
			}
		}
		mask = nxt
	}

	type cand struct {
		x, y      float64
		box       [4]float64
		area      int
		roundness float64
	}
	visited := make([]uint8, gw*gh)
	queue := make([]int, 0, 256)
	type pt struct{ x, y int }
	boundary := make([]pt, 0, 128)
	totalArea := rw * rh
	minBoxArea := maxInt(120, step*step*16)
	var cands []cand

	for y := 1; y < gh-1; y++ {
		row := y * gw
		for x := 1; x < gw-1; x++ {
			start := row + x
			if mask[start] == 0 || visited[start] != 0 {
				continue
			}
			visited[start] = 1
			queue = queue[:0]
			queue = append(queue, start)
			boundary = boundary[:0]
			minX, maxX, minY, maxY := x, x, y, y

			for head := 0; head < len(queue); head++ {
				cur := queue[head]
				cx := cur % gw
				cy := cur / gw
				if cx < minX {
					minX = cx
				}
				if cx > maxX {
					maxX = cx
				}
				if cy < minY {
					minY = cy
				}
				if cy > maxY {
					maxY = cy
				}
				neighbors := 0
				if cx > 0 && mask[cur-1] != 0 {
					neighbors++
					if visited[cur-1] == 0 {
						visited[cur-1] = 1
						queue = append(queue, cur-1)
					}
				}
				if cx+1 < gw && mask[cur+1] != 0 {
					neighbors++
					if visited[cur+1] == 0 {
						visited[cur+1] = 1
						queue = append(queue, cur+1)
					}
				}
				if cy > 0 && mask[cur-gw] != 0 {
					neighbors++
					if visited[cur-gw] == 0 {
						visited[cur-gw] = 1
						queue = append(queue, cur-gw)
					}
				}
				if cy+1 < gh && mask[cur+gw] != 0 {
					neighbors++
					if visited[cur+gw] == 0 {
						visited[cur+gw] = 1
						queue = append(queue, cur+gw)
					}
				}
				if neighbors < 4 {
					boundary = append(boundary, pt{x: cx, y: cy})
				}
			}

			bx := rx + minX*step
			by := ry + minY*step
			bw := (maxX - minX + 1) * step
			bh := (maxY - minY + 1) * step
			boxArea := bw * bh
			if bw < 8 || bh < 8 || boxArea < minBoxArea || float64(boxArea) > float64(totalArea)*0.65 {
				continue
			}

			aspect := float64(minInt(bw, bh)) / float64(maxInt(bw, bh))
			roundness := aspect * 0.5
			if len(boundary) >= 8 {
				rcx := float64(minX+maxX) / 2.0
				rcy := float64(minY+maxY) / 2.0
				dists := make([]float64, len(boundary))
				for i, p := range boundary {
					dists[i] = math.Hypot(float64(p.x)-rcx, float64(p.y)-rcy)
				}
				sort.Float64s(dists)
				outer := dists[len(dists)/2:]
				var meanR float64
				for _, d := range outer {
					meanR += d
				}
				meanR /= float64(len(outer))
				if meanR > 0 {
					var sumSq float64
					for _, d := range outer {
						diff := d - meanR
						sumSq += diff * diff
					}
					cv := math.Sqrt(sumSq/float64(len(outer))) / meanR
					if cv*2.5 >= 1.0 {
						roundness = 0
					} else {
						roundness = aspect * (1.0 - cv*2.5)
					}
				}
			}
			if roundness < minRound {
				continue
			}

			cands = append(cands, cand{
				x:         float64(bx) + float64(bw)/2.0,
				y:         float64(by) + float64(bh)/2.0,
				box:       [4]float64{float64(bx), float64(by), float64(bw), float64(bh)},
				area:      boxArea,
				roundness: math.Round(roundness*1000) / 1000,
			})
		}
	}

	// Suppress redundant nested sub-boxes inside compact icons while preserving elements inside large panels.
	sort.Slice(cands, func(i, j int) bool { return cands[i].area > cands[j].area })
	kept := make([]cand, 0, minInt(len(cands), maxBoxes))
	for _, c := range cands {
		redundant := false
		for _, k := range kept {
			if c.box[0] >= k.box[0]-4 && c.box[1] >= k.box[1]-4 &&
				c.box[0]+c.box[2] <= k.box[0]+k.box[2]+4 &&
				c.box[1]+c.box[3] <= k.box[1]+k.box[3]+4 {
				if k.area < 25000 || float64(c.area) > float64(k.area)*0.55 {
					redundant = true
					break
				}
			}
		}
		if !redundant {
			kept = append(kept, c)
		}
	}
	if len(kept) > maxBoxes {
		kept = kept[:maxBoxes]
	}

	// Sort top-to-bottom, left-to-right for natural reading order.
	sort.Slice(kept, func(i, j int) bool {
		ri := int(kept[i].box[1]) / 24
		rj := int(kept[j].box[1]) / 24
		if ri != rj {
			return ri < rj
		}
		return kept[i].box[0] < kept[j].box[0]
	})

	out := make([]MobileVisualElement, 0, len(kept))
	for i, k := range kept {
		el := MobileVisualElement{
			Ref:       "v" + strconv.Itoa(i+1),
			X:         math.Round(k.x*10) / 10,
			Y:         math.Round(k.y*10) / 10,
			Box:       k.box,
			Area:      k.area,
			Roundness: k.roundness,
		}
		if meta.ScaleX > 0 && meta.ScaleY > 0 {
			el.ImageX = math.Round(((k.x-float64(meta.CropX))/meta.ScaleX)*10) / 10
			el.ImageY = math.Round(((k.y-float64(meta.CropY))/meta.ScaleY)*10) / 10
		}
		out = append(out, el)
	}
	return out
}

// drawMobileVisualElements overlays numbered visual bounding boxes (v1, v2...) onto img.
func drawMobileVisualElements(img image.Image, elems []MobileVisualElement, meta mobileShotMeta) *image.RGBA {
	dst := ensureMutableRGBA(img)
	if len(elems) == 0 || meta.ScaleX <= 0 || meta.ScaleY <= 0 {
		return dst
	}
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()
	scale := 1
	if maxInt(w, h) >= 700 {
		scale = 2
	}
	palette := []color.RGBA{
		{R: 0, G: 199, B: 190, A: 255},  // teal
		{R: 255, G: 149, B: 0, A: 255},  // orange
		{R: 255, G: 59, B: 48, A: 255},  // red
		{R: 52, G: 199, B: 89, A: 255},  // green
		{R: 175, G: 82, B: 222, A: 255}, // purple
	}
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	var placedBadges []image.Rectangle

	for i, el := range elems {
		c := palette[i%len(palette)]
		x1 := int(math.Round((el.Box[0] - float64(meta.CropX)) / meta.ScaleX))
		y1 := int(math.Round((el.Box[1] - float64(meta.CropY)) / meta.ScaleY))
		x2 := int(math.Round((el.Box[0] + el.Box[2] - float64(meta.CropX)) / meta.ScaleX))
		y2 := int(math.Round((el.Box[1] + el.Box[3] - float64(meta.CropY)) / meta.ScaleY))
		if el.Box[2] <= 0 || el.Box[3] <= 0 {
			cx := int(math.Round((el.X - float64(meta.CropX)) / meta.ScaleX))
			cy := int(math.Round((el.Y - float64(meta.CropY)) / meta.ScaleY))
			x1, y1, x2, y2 = cx-12, cy-12, cx+12, cy+12
		}
		rect := image.Rect(clampInt(x1, 0, w-1), clampInt(y1, 0, h-1), clampInt(x2, 1, w), clampInt(y2, 1, h))
		if rect.Dx() < 2 || rect.Dy() < 2 {
			continue
		}
		strokeRect(dst, rect, c, maxInt(1, scale))

		runes := []rune(strings.ToUpper(el.Ref))
		pad := scale + 1
		bw := len(runes)*(4*scale) + pad*2
		bh := 5*scale + pad*2
		bx := clampInt(rect.Min.X, 0, maxInt(0, w-bw))
		by := rect.Min.Y - bh
		if by < 0 {
			by = clampInt(rect.Min.Y, 0, maxInt(0, h-bh))
		}
		badge := image.Rect(bx, by, bx+bw, by+bh)
		if overlapsAny(badge, placedBadges) {
			alt := image.Rect(bx, clampInt(rect.Max.Y-bh, 0, maxInt(0, h-bh)), bx+bw, clampInt(rect.Max.Y, bh, h))
			if !overlapsAny(alt, placedBadges) {
				badge = alt
			}
		}
		placedBadges = append(placedBadges, badge)
		fillSolidRect(dst, badge, c)
		drawBitmapText(dst, badge.Min.X+pad, badge.Min.Y+pad, runes, scale, white)
	}
	return dst
}

// ── Host-Native OCR (Apple Vision via desktop helper op="ocr_image") ─────────

// MobileOCRElement is a host-native OCR text box (Apple Vision via the desktop helper's
// op="ocr_image") addressable via mobile_act(ref="t1"...) or device/image coordinates.
type MobileOCRElement struct {
	Ref        string     `json:"ref"`                  // "t1", "t2", ...
	Text       string     `json:"text"`                 // recognized text
	Confidence float64    `json:"confidence,omitempty"` // 0..1
	X          float64    `json:"x"`                    // center X in device pixels
	Y          float64    `json:"y"`                    // center Y in device pixels
	ImageX     float64    `json:"image_x,omitempty"`    // center X in screenshot image pixels
	ImageY     float64    `json:"image_y,omitempty"`    // center Y in screenshot image pixels
	Box        [4]float64 `json:"box"`                  // [x, y, width, height] in device pixels
}

const (
	mobileOCRMaxItems   = 200
	mobileOCRCallBudget = 20 * time.Second
)

var defaultMobileOCRLanguages = []string{"zh-Hans", "en-US"}

const mobileOCRUnavailableMsg = "host OCR requires the GBX desktop computer-use helper (Apple Vision op=\"ocr_image\" on macOS); start gbx mcp-server with computer-use enabled on macOS"

func cleanMobileOCRLanguages(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range in {
		l = strings.TrimSpace(l)
		if l == "" || seen[strings.ToLower(l)] {
			continue
		}
		seen[strings.ToLower(l)] = true
		out = append(out, l)
		if len(out) >= 8 {
			break
		}
	}
	if len(out) == 0 {
		return append([]string(nil), defaultMobileOCRLanguages...)
	}
	return out
}

func cropMobileImage(img image.Image, region *MobileRegion) (image.Image, int, int) {
	if img == nil || region == nil || region.Width <= 0 || region.Height <= 0 {
		return img, 0, 0
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return img, 0, 0
	}
	cReg, rErr := resolveMobileRegion(region, w, h)
	if rErr != nil || cReg == nil {
		cReg = region
	}
	rx := clampInt(int(math.Round(cReg.X)), 0, w-1)
	ry := clampInt(int(math.Round(cReg.Y)), 0, h-1)
	rw := clampInt(int(math.Round(cReg.Width)), 1, w-rx)
	rh := clampInt(int(math.Round(cReg.Height)), 1, h-ry)
	rect := image.Rect(b.Min.X+rx, b.Min.Y+ry, b.Min.X+rx+rw, b.Min.Y+ry+rh)
	if sub, ok := img.(interface {
		SubImage(r image.Rectangle) image.Image
	}); ok {
		return sub.SubImage(rect), rx, ry
	}
	return resizeBilinear(img, rect, rw, rh), rx, ry
}

// runHostOCR sends a clean device-resolution frame (optionally cropped to region in device
// pixels) to the desktop helper's op="ocr_image" and maps boxes back into device pixels.
func (b *defaultMobileBackend) runHostOCR(ctx context.Context, img image.Image, region *MobileRegion, languages []string) ([]MobileOCRElement, string, error) {
	if b.cua == nil {
		return nil, "", errors.New(mobileOCRUnavailableMsg)
	}
	if img == nil {
		return nil, "", errors.New("host OCR requires a captured frame")
	}
	src, offX, offY := cropMobileImage(img, region)
	sb := src.Bounds()
	sentW, sentH := sb.Dx(), sb.Dy()
	if sentW <= 0 || sentH <= 0 {
		return nil, "", errors.New("host OCR frame has empty dimensions")
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: 92}); err != nil {
		return nil, "", fmt.Errorf("encode OCR frame: %w", err)
	}
	callCtx, cancel := context.WithTimeout(ctx, mobileOCRCallBudget)
	defer cancel()
	raw, err := b.cua.Call(callCtx, "ocr_image", map[string]any{
		"image_base64": base64.StdEncoding.EncodeToString(buf.Bytes()),
		"languages":    cleanMobileOCRLanguages(languages),
		"fast":         false,
	})
	if err != nil {
		return nil, "", fmt.Errorf("host OCR (ocr_image) failed: %w", err)
	}
	var resp struct {
		Engine string `json:"engine"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
		Items  []struct {
			Text       string    `json:"text"`
			Confidence float64   `json:"confidence"`
			Box        []float64 `json:"box"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, "", fmt.Errorf("decode host OCR response: %w", err)
	}
	scaleX, scaleY := 1.0, 1.0
	if resp.Width > 0 && resp.Height > 0 && (resp.Width != sentW || resp.Height != sentH) {
		scaleX = float64(sentW) / float64(resp.Width)
		scaleY = float64(sentH) / float64(resp.Height)
	}
	elems := make([]MobileOCRElement, 0, len(resp.Items))
	for _, it := range resp.Items {
		text := strings.TrimSpace(it.Text)
		if text == "" || len(it.Box) != 4 || it.Box[2] <= 0 || it.Box[3] <= 0 {
			continue
		}
		bx := float64(offX) + it.Box[0]*scaleX
		by := float64(offY) + it.Box[1]*scaleY
		bw := it.Box[2] * scaleX
		bh := it.Box[3] * scaleY
		elems = append(elems, MobileOCRElement{
			Text:       truncateMobileText(text, 240),
			Confidence: math.Round(it.Confidence*1000) / 1000,
			X:          round1(bx + bw/2),
			Y:          round1(by + bh/2),
			Box:        [4]float64{round1(bx), round1(by), round1(bw), round1(bh)},
		})
	}
	// Natural reading order: rows top-to-bottom (bucketed by half median line height), then left-to-right.
	rowH := 24.0
	if len(elems) > 0 {
		hs := make([]float64, len(elems))
		for i, e := range elems {
			hs[i] = e.Box[3]
		}
		sort.Float64s(hs)
		if med := hs[len(hs)/2]; med > 4 {
			rowH = med * 0.6
		}
	}
	sort.SliceStable(elems, func(i, j int) bool {
		ri := int(elems[i].Y / rowH)
		rj := int(elems[j].Y / rowH)
		if ri != rj {
			return ri < rj
		}
		return elems[i].X < elems[j].X
	})
	if len(elems) > mobileOCRMaxItems {
		elems = elems[:mobileOCRMaxItems]
	}
	for i := range elems {
		elems[i].Ref = "t" + strconv.Itoa(i+1)
	}
	engine := strings.TrimSpace(resp.Engine)
	if engine == "" {
		engine = "host_ocr"
	}
	return elems, engine, nil
}

// mergeOCRRefs registers OCR text boxes (t1, t2...) into latestRefs without wiping existing
// Accessibility (e1...) or visual (v1...) refs, replacing any prior t* refs.
func (b *defaultMobileBackend) mergeOCRRefs(deviceID, platform string, elems []MobileOCRElement) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.latestRefs[deviceID]
	if m == nil {
		m = map[string]mobileRefEntry{}
		b.latestRefs[deviceID] = m
	}
	for k := range m {
		if strings.HasPrefix(k, "t") && len(k) > 1 && k[1] >= '0' && k[1] <= '9' {
			delete(m, k)
		}
	}
	for _, el := range elems {
		m[el.Ref] = mobileRefEntry{
			DeviceID: deviceID,
			Platform: platform,
			Box:      el.Box,
			CenterX:  el.X,
			CenterY:  el.Y,
		}
	}
}

func normalizeOCRMatchText(s string) string {
	var sb strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsSpace(r) {
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

// matchMobileOCRText finds the best OCR element for a case-insensitive, whitespace-insensitive
// substring query: exact match first, then prefix, then substring; ties prefer higher confidence
// and then reading order.
func matchMobileOCRText(elems []MobileOCRElement, query string) (MobileOCRElement, bool) {
	q := normalizeOCRMatchText(query)
	if q == "" {
		return MobileOCRElement{}, false
	}
	bestRank := 0
	var best MobileOCRElement
	for _, e := range elems {
		t := normalizeOCRMatchText(e.Text)
		rank := 0
		switch {
		case t == q:
			rank = 3
		case strings.HasPrefix(t, q):
			rank = 2
		case strings.Contains(t, q):
			rank = 1
		}
		if rank == 0 {
			continue
		}
		if rank > bestRank || (rank == bestRank && e.Confidence > best.Confidence+0.05) {
			bestRank = rank
			best = e
		}
	}
	return best, bestRank > 0
}

func filterMobileOCRElements(elems []MobileOCRElement, query string) []MobileOCRElement {
	q := normalizeOCRMatchText(query)
	if q == "" {
		return elems
	}
	var out []MobileOCRElement
	for _, e := range elems {
		if strings.Contains(normalizeOCRMatchText(e.Text), q) {
			out = append(out, e)
		}
	}
	return out
}

func summarizeOCRTexts(elems []MobileOCRElement, limit int) string {
	var texts []string
	for _, e := range elems {
		if len(texts) >= limit {
			texts = append(texts, "...")
			break
		}
		texts = append(texts, strconv.Quote(truncateMobileText(e.Text, 40)))
	}
	if len(texts) == 0 {
		return "(no text recognized)"
	}
	return strings.Join(texts, ", ")
}

func ocrMatchDetail(e MobileOCRElement) map[string]any {
	return map[string]any{
		"ref":        e.Ref,
		"text":       e.Text,
		"confidence": e.Confidence,
		"box":        e.Box,
		"x":          e.X,
		"y":          e.Y,
	}
}

// ocrCurrentFrame captures a clean frame, runs host OCR, and registers t1..tN refs.
func (b *defaultMobileBackend) ocrCurrentFrame(ctx context.Context, dev MobileDevice, caps MobileCapabilities, region *MobileRegion, languages []string) (image.Image, string, []MobileOCRElement, error) {
	if b.cua == nil {
		return nil, "", nil, errors.New(mobileOCRUnavailableMsg)
	}
	img, backendName, err := b.captureMobileImage(ctx, dev, caps)
	if err != nil {
		return nil, "", nil, err
	}
	elems, _, err := b.runHostOCR(ctx, img, region, languages)
	if err != nil {
		return img, backendName, nil, err
	}
	b.mergeOCRRefs(dev.DeviceID, dev.Platform, elems)
	return img, backendName, elems, nil
}

// locateMobileOCRText captures + OCRs the current screen and returns the best match for query.
func (b *defaultMobileBackend) locateMobileOCRText(ctx context.Context, dev MobileDevice, caps MobileCapabilities, query string, region *MobileRegion, languages []string) (MobileOCRElement, error) {
	_, _, elems, err := b.ocrCurrentFrame(ctx, dev, caps, region, languages)
	if err != nil {
		return MobileOCRElement{}, err
	}
	if el, ok := matchMobileOCRText(elems, query); ok {
		return el, nil
	}
	return MobileOCRElement{}, fmt.Errorf("ocr_text %q not found on screen; recognized: %s", query, summarizeOCRTexts(elems, 12))
}

// handleMobileOCRWait polls capture + host OCR until wait_for_ocr text is present (or gone).
func (b *defaultMobileBackend) handleMobileOCRWait(ctx context.Context, dev MobileDevice, caps MobileCapabilities, req MobileActRequest, res *MobileActResult) (image.Image, string, error) {
	query := strings.TrimSpace(req.WaitForOCR)
	if b.cua == nil {
		return nil, "", errors.New(mobileOCRUnavailableMsg)
	}
	until := strings.ToLower(strings.TrimSpace(req.WaitUntil))
	if until != "gone" {
		until = "present"
	}
	timeoutMs := req.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 8000
	}
	timeoutMs = clampInt(timeoutMs, 200, 30000)
	pollMs := req.PollMs
	if pollMs <= 0 {
		pollMs = 300
	}
	pollMs = clampInt(pollMs, 50, 2000)

	started := time.Now()
	deadline := started.Add(time.Duration(timeoutMs) * time.Millisecond)
	frames := 0
	consecutiveFailures := 0
	var lastErr error
	var lastElems []MobileOCRElement
	for {
		img, backendName, err := b.captureMobileImage(ctx, dev, caps)
		var elems []MobileOCRElement
		if err == nil {
			elems, _, err = b.runHostOCR(ctx, img, req.Region, req.OCRLanguages)
		}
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
				return nil, "", fmt.Errorf("wait_for_ocr aborted after %d consecutive capture/OCR failures: %w", consecutiveFailures, lastErr)
			}
		} else {
			consecutiveFailures = 0
			frames++
			lastElems = elems
			match, found := matchMobileOCRText(elems, query)
			if (until == "present" && found) || (until == "gone" && !found) {
				b.mergeOCRRefs(dev.DeviceID, dev.Platform, elems)
				res.Method = "wait_ocr"
				res.Detail["matched"] = true
				res.Detail["frames"] = frames
				res.Detail["elapsed_ms"] = time.Since(started).Milliseconds()
				res.Detail["ocr_count"] = len(elems)
				if found {
					res.Detail["ocr_match"] = ocrMatchDetail(match)
				}
				return img, backendName, nil
			}
		}
		if time.Now().After(deadline) {
			if lastErr != nil && frames == 0 {
				return nil, "", fmt.Errorf("timed out waiting for OCR text %q to be %s after %dms: %w", query, until, timeoutMs, lastErr)
			}
			return nil, "", fmt.Errorf("timed out waiting for OCR text %q to be %s after %dms (frames=%d; last recognized: %s)", query, until, timeoutMs, frames, summarizeOCRTexts(lastElems, 8))
		}
		if err := b.sleepContext(ctx, time.Duration(pollMs)*time.Millisecond); err != nil {
			return nil, "", err
		}
	}
}

// ocrToVisualElements adapts OCR boxes for the shared numbered-box overlay renderer.
func ocrToVisualElements(elems []MobileOCRElement) []MobileVisualElement {
	out := make([]MobileVisualElement, 0, len(elems))
	for _, e := range elems {
		out = append(out, MobileVisualElement{Ref: e.Ref, X: e.X, Y: e.Y, Box: e.Box})
	}
	return out
}
