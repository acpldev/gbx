package mcpserver

import (
	"bytes"
	"compress/gzip"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/acpldev/gbx/internal/paths"
)

// MobileColorQuery searches a screenshot for connected regions matching an RGB hex color.
// Useful for locating colored badges, indicators, sliders, icons, or canvas objects on
// UIs where Accessibility trees are sparse.
type MobileColorQuery struct {
	Name       string        `json:"name,omitempty"`
	Hex        string        `json:"hex"`                 // e.g. "#FF3B30" or "FF3B30"
	Tolerance  int           `json:"tolerance,omitempty"` // per-channel Euclidean RGB distance (default 28, range 1..200)
	Region     *MobileRegion `json:"region,omitempty"`    // optional crop in device pixels
	MinArea    int           `json:"min_area,omitempty"`  // minimum connected pixels on analysis grid (default 12)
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

// computeNormalizedFrameDiff returns the mean normalized RGB difference in [0.0, 1.0]
// between two frames inside an optional device-pixel region.
func computeNormalizedFrameDiff(a, b image.Image, region *MobileRegion) float64 {
	if a == nil || b == nil {
		return 1.0
	}
	ba, bb := a.Bounds(), b.Bounds()
	w := minInt(ba.Dx(), bb.Dx())
	h := minInt(ba.Dy(), bb.Dy())
	if w <= 0 || h <= 0 {
		return 1.0
	}
	rx, ry, rw, rh := 0, 0, w, h
	if region != nil && region.Width > 0 && region.Height > 0 {
		rx = clampInt(int(math.Round(region.X)), 0, w-1)
		ry = clampInt(int(math.Round(region.Y)), 0, h-1)
		rw = clampInt(int(math.Round(region.Width)), 1, w-rx)
		rh = clampInt(int(math.Round(region.Height)), 1, h-ry)
	}

	stepX := maxInt(1, rw/160)
	stepY := maxInt(1, rh/160)
	var sum float64
	var count int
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
			sum += float64(dr+dg+db) / (3.0 * 255.0)
			count++
		}
	}
	if count == 0 {
		return 0
	}
	return sum / float64(count)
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

		rx, ry, rw, rh := 0, 0, w, h
		if q.Region != nil && q.Region.Width > 0 && q.Region.Height > 0 {
			rx = clampInt(int(math.Round(q.Region.X)), 0, w-1)
			ry = clampInt(int(math.Round(q.Region.Y)), 0, h-1)
			rw = clampInt(int(math.Round(q.Region.Width)), 1, w-rx)
			rh = clampInt(int(math.Round(q.Region.Height)), 1, h-ry)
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

// saveMobileFrameTemp atomically writes the full-resolution, unannotated lossless PNG frame
// into GBX's managed cache directory (<cache>/mobile-frames/<device>-latest.png).
func saveMobileFrameTemp(serial string, img image.Image) (string, error) {
	if img == nil {
		return "", errors.New("cannot save empty mobile frame")
	}
	cacheDir, err := paths.CacheDir()
	if err != nil || strings.TrimSpace(cacheDir) == "" {
		cacheDir = filepath.Join(os.TempDir(), "gbx-cache")
	}
	dir := filepath.Join(cacheDir, "mobile-frames")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	cleanID := strings.Trim(reNonSafeSerial.ReplaceAllString(strings.TrimSpace(serial), "_"), "._-")
	if cleanID == "" {
		cleanID = "device"
	}
	target := filepath.Join(dir, cleanID+"-latest.png")
	tmpFile, err := os.CreateTemp(dir, cleanID+"-*.png.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	encErr := enc.Encode(tmpFile, img)
	closeErr := tmpFile.Close()
	if encErr != nil {
		_ = os.Remove(tmpPath)
		return "", encErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", closeErr
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return target, nil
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

	rx, ry, rw, rh := 0, 0, w, h
	if region != nil && region.Width > 0 && region.Height > 0 {
		rx = clampInt(int(math.Round(region.X)), 0, w-1)
		ry = clampInt(int(math.Round(region.Y)), 0, h-1)
		rw = clampInt(int(math.Round(region.Width)), 1, w-rx)
		rh = clampInt(int(math.Round(region.Height)), 1, h-ry)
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
