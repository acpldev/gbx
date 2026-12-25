package mcpserver

import (
	"image"
	"image/color"
	"image/draw"
	"math"
	"strconv"
	"strings"
	"unicode"
)

// MobileAnnotatedElement is one entry in the compact legend returned alongside
// an annotated mobile_screenshot (Set-of-Marks overlay).
type MobileAnnotatedElement struct {
	Ref   string     `json:"ref"`
	Role  string     `json:"role"`
	Label string     `json:"label,omitempty"`
	Box   [4]float64 `json:"box"`
}

// MobileMarker renders a crosshair + optional label on mobile_screenshot for
// visual verification of target coordinates.
type MobileMarker struct {
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	Label      string  `json:"label,omitempty"`
	Color      string  `json:"color,omitempty"`
	CoordSpace string  `json:"coord_space,omitempty"` // "image" (default) | "device" | "percent"
}

// MobileGuideLine renders a straight reference segment on mobile_screenshot
// (for verifying geometry, alignment, or swipe trajectories).
type MobileGuideLine struct {
	FromX      float64 `json:"from_x"`
	FromY      float64 `json:"from_y"`
	ToX        float64 `json:"to_x"`
	ToY        float64 `json:"to_y"`
	Color      string  `json:"color,omitempty"`
	CoordSpace string  `json:"coord_space,omitempty"` // "image" (default) | "device" | "percent"
}

// MobileActiveTouch describes a finger pointer currently held down on the device.
type MobileActiveTouch struct {
	PointerID int     `json:"pointer_id"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	ImageX    float64 `json:"image_x,omitempty"`
	ImageY    float64 `json:"image_y,omitempty"`
}

// 5x7 crisp bitmap font glyphs for Set-of-Marks badges, coordinate ticks, and markers.
var miniFont5x7 = map[rune][7]uint8{
	'0': {0x0E, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0E},
	'1': {0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'2': {0x0E, 0x11, 0x01, 0x06, 0x08, 0x10, 0x1F},
	'3': {0x1E, 0x01, 0x01, 0x0E, 0x01, 0x01, 0x1E},
	'4': {0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02},
	'5': {0x1F, 0x10, 0x1E, 0x01, 0x01, 0x11, 0x0E},
	'6': {0x0E, 0x10, 0x1E, 0x11, 0x11, 0x11, 0x0E},
	'7': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8': {0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E},
	'9': {0x0E, 0x11, 0x11, 0x0F, 0x01, 0x02, 0x1C},
	'A': {0x0E, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'B': {0x1E, 0x11, 0x11, 0x1E, 0x11, 0x11, 0x1E},
	'C': {0x0E, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0E},
	'D': {0x1C, 0x12, 0x11, 0x11, 0x11, 0x12, 0x1C},
	'E': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x1F},
	'F': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x10},
	'G': {0x0E, 0x11, 0x10, 0x17, 0x11, 0x11, 0x0F},
	'H': {0x11, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'I': {0x0E, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'J': {0x07, 0x02, 0x02, 0x02, 0x12, 0x12, 0x0C},
	'K': {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11},
	'L': {0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1F},
	'M': {0x11, 0x1B, 0x15, 0x15, 0x11, 0x11, 0x11},
	'N': {0x11, 0x19, 0x15, 0x13, 0x11, 0x11, 0x11},
	'O': {0x0E, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'P': {0x1E, 0x11, 0x11, 0x1E, 0x10, 0x10, 0x10},
	'Q': {0x0E, 0x11, 0x11, 0x11, 0x15, 0x12, 0x0D},
	'R': {0x1E, 0x11, 0x11, 0x1E, 0x14, 0x12, 0x11},
	'S': {0x0F, 0x10, 0x10, 0x0E, 0x01, 0x01, 0x1E},
	'T': {0x1F, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'U': {0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'V': {0x11, 0x11, 0x11, 0x11, 0x11, 0x0A, 0x04},
	'W': {0x11, 0x11, 0x11, 0x15, 0x15, 0x1B, 0x11},
	'X': {0x11, 0x11, 0x0A, 0x04, 0x0A, 0x11, 0x11},
	'Y': {0x11, 0x11, 0x0A, 0x04, 0x04, 0x04, 0x04},
	'Z': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x10, 0x1F},
	'e': {0x00, 0x00, 0x0E, 0x11, 0x1F, 0x10, 0x0E},
	's': {0x00, 0x00, 0x0F, 0x10, 0x0E, 0x01, 0x1E},
	':': {0x00, 0x04, 0x04, 0x00, 0x04, 0x04, 0x00},
	'-': {0x00, 0x00, 0x00, 0x1F, 0x00, 0x00, 0x00},
	'+': {0x00, 0x04, 0x04, 0x1F, 0x04, 0x04, 0x00},
	'.': {0x00, 0x00, 0x00, 0x00, 0x00, 0x0C, 0x0C},
	',': {0x00, 0x00, 0x00, 0x00, 0x04, 0x04, 0x08},
	'/': {0x01, 0x02, 0x02, 0x04, 0x08, 0x08, 0x10},
	' ': {0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
}

func mobileBadgeColor(n MobileNode) color.RGBA {
	role := strings.ToLower(n.Role)
	if n.Editable || n.Secure || strings.Contains(role, "textfield") || strings.Contains(role, "edittext") || strings.Contains(role, "search") {
		return color.RGBA{R: 0, G: 122, B: 255, A: 255} // Blue
	}
	if strings.Contains(role, "switch") || strings.Contains(role, "check") || strings.Contains(role, "toggle") || strings.Contains(role, "slider") || strings.Contains(role, "popup") {
		return color.RGBA{R: 36, G: 174, B: 80, A: 255} // Green
	}
	if strings.Contains(role, "tab") || strings.Contains(role, "cell") || strings.Contains(role, "link") {
		return color.RGBA{R: 154, G: 62, B: 220, A: 255} // Purple
	}
	return color.RGBA{R: 240, G: 58, B: 46, A: 255} // Red-Orange
}

func ensureMutableRGBA(img image.Image) *image.RGBA {
	if rgba, ok := img.(*image.RGBA); ok {
		return rgba
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	return dst
}

// drawMobileAnnotations renders color-coded Set-of-Marks bounding boxes and
// high-contrast numbered pill badges (e1, e2, ...) onto a mobile screenshot.
func drawMobileAnnotations(img image.Image, nodes []MobileNode, meta mobileShotMeta) (*image.RGBA, []MobileAnnotatedElement) {
	dst := ensureMutableRGBA(img)
	w := dst.Bounds().Dx()
	h := dst.Bounds().Dy()
	if w <= 0 || h <= 0 || len(nodes) == 0 || meta.ScaleX <= 0 || meta.ScaleY <= 0 {
		return dst, nil
	}

	glyphScale := 2
	if w < 420 {
		glyphScale = 1
	}
	charW := 5 * glyphScale
	charH := 7 * glyphScale
	charGap := glyphScale
	padX := 3 * glyphScale
	padY := 2 * glyphScale
	borderThick := 2

	var placedPills []image.Rectangle
	var legend []MobileAnnotatedElement

	for _, n := range nodes {
		relX := n.Box[0] - float64(meta.CropX)
		relY := n.Box[1] - float64(meta.CropY)
		px := int(math.Round(relX / meta.ScaleX))
		py := int(math.Round(relY / meta.ScaleY))
		pw := int(math.Round(n.Box[2] / meta.ScaleX))
		ph := int(math.Round(n.Box[3] / meta.ScaleY))
		if pw < 6 || ph < 6 {
			continue
		}
		x0 := clampInt(px, 0, w-1)
		y0 := clampInt(py, 0, h-1)
		x1 := clampInt(px+pw, 0, w)
		y1 := clampInt(py+ph, 0, h)
		if x1-x0 < 5 || y1-y0 < 5 {
			continue
		}

		c := mobileBadgeColor(n)
		// Subtle tinted interior fill + crisp border.
		blendFillRect(dst, image.Rect(x0, y0, x1, y1), c, 20)
		strokeRect(dst, image.Rect(x0, y0, x1, y1), c, borderThick)

		runes := []rune(n.Ref)
		textW := len(runes)*charW + maxInt(0, len(runes)-1)*charGap
		pillW := textW + padX*2
		pillH := charH + padY*2

		pillX := clampInt(x0, 1, maxInt(1, w-pillW-1))
		// For thin single-line controls (such as text inputs), place the badge just above
		// the top border when space allows so the label/placeholder text stays uncovered.
		pillY := y0
		if (y1-y0) < pillH*2 && y0-pillH-1 >= 1 {
			pillY = y0 - pillH - 1
		}
		pillY = clampInt(pillY, 1, maxInt(1, h-pillH-1))
		pillRect := image.Rect(pillX, pillY, minInt(w-1, pillX+pillW), minInt(h-1, pillY+pillH))
		for attempt := 0; attempt < 4; attempt++ {
			if !overlapsAny(pillRect, placedPills) {
				break
			}
			if pillX+pillW+2 < w-1 {
				pillX += pillW + 2
			} else if pillY+pillH+2 < h-1 {
				pillY += pillH + 2
			} else {
				break
			}
			pillRect = image.Rect(pillX, pillY, minInt(w-1, pillX+pillW), minInt(h-1, pillY+pillH))
		}
		placedPills = append(placedPills, pillRect)

		fillSolidRect(dst, pillRect, c)
		drawBitmapText(dst, pillRect.Min.X+padX, pillRect.Min.Y+padY, runes, glyphScale, color.RGBA{R: 255, G: 255, B: 255, A: 255})

		label := firstNonEmptyStr(n.Text, n.Description, n.Placeholder, n.Value, n.ResourceID)
		legend = append(legend, MobileAnnotatedElement{
			Ref:   n.Ref,
			Role:  n.Role,
			Label: label,
			Box:   n.Box,
		})
	}
	return dst, legend
}

func overlapsAny(r image.Rectangle, list []image.Rectangle) bool {
	for _, o := range list {
		if r.Overlaps(o) {
			return true
		}
	}
	return false
}

func blendFillRect(dst *image.RGBA, r image.Rectangle, c color.RGBA, alpha uint8) {
	r = r.Intersect(dst.Bounds())
	if r.Empty() {
		return
	}
	a := int(alpha)
	inv := 255 - a
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := (y - dst.Rect.Min.Y) * dst.Stride
		for x := r.Min.X; x < r.Max.X; x++ {
			i := row + (x-dst.Rect.Min.X)*4
			dst.Pix[i+0] = uint8((int(dst.Pix[i+0])*inv + int(c.R)*a) / 255)
			dst.Pix[i+1] = uint8((int(dst.Pix[i+1])*inv + int(c.G)*a) / 255)
			dst.Pix[i+2] = uint8((int(dst.Pix[i+2])*inv + int(c.B)*a) / 255)
			dst.Pix[i+3] = 255
		}
	}
}

func fillSolidRect(dst *image.RGBA, r image.Rectangle, c color.RGBA) {
	r = r.Intersect(dst.Bounds())
	if r.Empty() {
		return
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := (y - dst.Rect.Min.Y) * dst.Stride
		for x := r.Min.X; x < r.Max.X; x++ {
			i := row + (x-dst.Rect.Min.X)*4
			dst.Pix[i+0] = c.R
			dst.Pix[i+1] = c.G
			dst.Pix[i+2] = c.B
			dst.Pix[i+3] = 255
		}
	}
}

func strokeRect(dst *image.RGBA, r image.Rectangle, c color.RGBA, thick int) {
	fillSolidRect(dst, image.Rect(r.Min.X, r.Min.Y, r.Max.X, r.Min.Y+thick), c)
	fillSolidRect(dst, image.Rect(r.Min.X, r.Max.Y-thick, r.Max.X, r.Max.Y), c)
	fillSolidRect(dst, image.Rect(r.Min.X, r.Min.Y, r.Min.X+thick, r.Max.Y), c)
	fillSolidRect(dst, image.Rect(r.Max.X-thick, r.Min.Y, r.Max.X, r.Max.Y), c)
}

func drawBitmapText(dst *image.RGBA, startX, startY int, runes []rune, scale int, c color.RGBA) {
	curX := startX
	for _, r := range runes {
		glyph, ok := miniFont5x7[r]
		if !ok {
			glyph, ok = miniFont5x7[unicode.ToUpper(r)]
		}
		if !ok {
			curX += 5*scale + scale
			continue
		}
		for row := 0; row < 7; row++ {
			bits := glyph[row]
			for col := 0; col < 5; col++ {
				if (bits & (1 << uint(4-col))) != 0 {
					px := curX + col*scale
					py := startY + row*scale
					fillSolidRect(dst, image.Rect(px, py, px+scale, py+scale), c)
				}
			}
		}
		curX += 5*scale + scale
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func chooseGridStep(w, h, requested int) int {
	if requested > 0 {
		if requested < 20 {
			return 20
		}
		if requested > 500 {
			return 500
		}
		return requested
	}
	longest := w
	if h > longest {
		longest = h
	}
	switch {
	case longest <= 450:
		return 50
	case longest <= 1350:
		return 100
	case longest <= 1850:
		return 150
	default:
		return 200
	}
}

func parseOverlayColor(name string, fallback color.RGBA) color.RGBA {
	s := strings.ToLower(strings.TrimSpace(name))
	switch s {
	case "":
		return fallback
	case "red":
		return color.RGBA{R: 255, G: 59, B: 48, A: 255}
	case "green":
		return color.RGBA{R: 48, G: 209, B: 88, A: 255}
	case "blue":
		return color.RGBA{R: 10, G: 132, B: 255, A: 255}
	case "yellow":
		return color.RGBA{R: 255, G: 214, B: 10, A: 255}
	case "cyan":
		return color.RGBA{R: 0, G: 230, B: 255, A: 255}
	case "magenta", "pink":
		return color.RGBA{R: 255, G: 45, B: 170, A: 255}
	case "orange":
		return color.RGBA{R: 255, G: 149, B: 0, A: 255}
	case "white":
		return color.RGBA{R: 255, G: 255, B: 255, A: 255}
	}
	if strings.HasPrefix(s, "#") && len(s) == 7 {
		if v, err := strconv.ParseUint(s[1:], 16, 32); err == nil {
			return color.RGBA{
				R: uint8((v >> 16) & 0xFF),
				G: uint8((v >> 8) & 0xFF),
				B: uint8(v & 0xFF),
				A: 255,
			}
		}
	}
	return fallback
}

func resolveOverlayPoint(x, y float64, space string, meta mobileShotMeta) (int, int) {
	switch strings.ToLower(strings.TrimSpace(space)) {
	case "device":
		if meta.ScaleX > 0 && meta.ScaleY > 0 {
			return int(math.Round((x - float64(meta.CropX)) / meta.ScaleX)),
				int(math.Round((y - float64(meta.CropY)) / meta.ScaleY))
		}
		return int(math.Round(x)), int(math.Round(y))
	case "percent":
		px, py := x, y
		if px > 1.0 || py > 1.0 {
			px /= 100.0
			py /= 100.0
		}
		return int(math.Round(px * float64(meta.ImageWidth))),
			int(math.Round(py * float64(meta.ImageHeight)))
	case "fraction":
		return int(math.Round(x * float64(meta.ImageWidth))),
			int(math.Round(y * float64(meta.ImageHeight)))
	default: // "image"
		return int(math.Round(x)), int(math.Round(y))
	}
}

// drawMobileGrid renders a semi-transparent coordinate grid and edge tick labels
// in image pixel coordinates (matching coord_space='image').
func drawMobileGrid(img image.Image, step int) *image.RGBA {
	dst := ensureMutableRGBA(img)
	w := dst.Bounds().Dx()
	h := dst.Bounds().Dy()
	if w <= 0 || h <= 0 || step <= 0 {
		return dst
	}

	majorLine := color.RGBA{R: 0, G: 235, B: 255, A: 255}
	minorTick := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	pillBG := color.RGBA{R: 12, G: 16, B: 24, A: 255}
	pillFG := color.RGBA{R: 255, G: 255, B: 255, A: 255}

	half := step / 2
	if half >= 25 {
		for x := half; x < w; x += step {
			blendFillRect(dst, image.Rect(x, 0, x+1, minInt(h, 8)), minorTick, 160)
			blendFillRect(dst, image.Rect(x, 0, x+1, h), minorTick, 32)
		}
		for y := half; y < h; y += step {
			blendFillRect(dst, image.Rect(0, y, minInt(w, 8), y+1), minorTick, 160)
			blendFillRect(dst, image.Rect(0, y, w, y+1), minorTick, 32)
		}
	}

	scale := 1
	if w >= 900 || h >= 900 {
		scale = 2
	}
	charW := 5 * scale
	charH := 7 * scale
	charGap := scale
	padX := 2 * scale
	padY := scale

	for x := step; x < w; x += step {
		blendFillRect(dst, image.Rect(x, 0, x+1, h), majorLine, 96)
		runes := []rune(strconv.Itoa(x))
		tw := len(runes)*charW + maxInt(0, len(runes)-1)*charGap
		pw := tw + padX*2
		ph := charH + padY*2
		px := clampInt(x-pw/2, 1, maxInt(1, w-pw-1))
		r := image.Rect(px, 1, minInt(w-1, px+pw), minInt(h-1, 1+ph))
		blendFillRect(dst, r, pillBG, 200)
		drawBitmapText(dst, r.Min.X+padX, r.Min.Y+padY, runes, scale, pillFG)
	}

	for y := step; y < h; y += step {
		blendFillRect(dst, image.Rect(0, y, w, y+1), majorLine, 96)
		runes := []rune(strconv.Itoa(y))
		tw := len(runes)*charW + maxInt(0, len(runes)-1)*charGap
		pw := tw + padX*2
		ph := charH + padY*2
		py := clampInt(y-ph/2, 1, maxInt(1, h-ph-1))
		r := image.Rect(1, py, minInt(w-1, 1+pw), minInt(h-1, py+ph))
		blendFillRect(dst, r, pillBG, 200)
		drawBitmapText(dst, r.Min.X+padX, r.Min.Y+padY, runes, scale, pillFG)
	}
	return dst
}

func drawThickLine(dst *image.RGBA, x0, y0, x1, y1 int, c color.RGBA, radius int) {
	dx := x1 - x0
	if dx < 0 {
		dx = -dx
	}
	dy := y1 - y0
	if dy < 0 {
		dy = -dy
	}
	sx := -1
	if x0 < x1 {
		sx = 1
	}
	sy := -1
	if y0 < y1 {
		sy = 1
	}
	err := dx - dy
	for {
		fillSolidRect(dst, image.Rect(x0-radius, y0-radius, x0+radius+1, y0+radius+1), c)
		if x0 == x1 && y0 == y1 {
			break
		}
		e2 := 2 * err
		if e2 > -dy {
			err -= dy
			x0 += sx
		}
		if e2 < dx {
			err += dx
			y0 += sy
		}
	}
}

func drawMobileGuideLines(img image.Image, lines []MobileGuideLine, meta mobileShotMeta) *image.RGBA {
	dst := ensureMutableRGBA(img)
	if len(lines) == 0 {
		return dst
	}
	halo := color.RGBA{R: 0, G: 0, B: 0, A: 255}
	defColor := color.RGBA{R: 255, G: 214, B: 10, A: 255}
	for _, ln := range lines {
		x0, y0 := resolveOverlayPoint(ln.FromX, ln.FromY, ln.CoordSpace, meta)
		x1, y1 := resolveOverlayPoint(ln.ToX, ln.ToY, ln.CoordSpace, meta)
		c := parseOverlayColor(ln.Color, defColor)
		drawThickLine(dst, x0, y0, x1, y1, halo, 2)
		drawThickLine(dst, x0, y0, x1, y1, c, 1)
	}
	return dst
}

func drawCrosshair(dst *image.RGBA, cx, cy int, c color.RGBA, label string) {
	w := dst.Bounds().Dx()
	h := dst.Bounds().Dy()
	if cx < -20 || cy < -20 || cx > w+20 || cy > h+20 {
		return
	}
	halo := color.RGBA{R: 0, G: 0, B: 0, A: 255}
	arm := 12
	// Dark halo behind crosshair arms for contrast on any surface.
	fillSolidRect(dst, image.Rect(cx-arm-1, cy-2, cx+arm+2, cy+3), halo)
	fillSolidRect(dst, image.Rect(cx-2, cy-arm-1, cx+3, cy+arm+2), halo)
	// Crisp colored crosshair arms + small center square.
	fillSolidRect(dst, image.Rect(cx-arm, cy-1, cx+arm+1, cy+2), c)
	fillSolidRect(dst, image.Rect(cx-1, cy-arm, cx+2, cy+arm+1), c)
	strokeRect(dst, image.Rect(cx-5, cy-5, cx+6, cy+6), c, 1)

	lbl := strings.TrimSpace(label)
	if lbl == "" {
		return
	}
	if len([]rune(lbl)) > 16 {
		lbl = string([]rune(lbl)[:16])
	}
	scale := 1
	if w >= 800 || h >= 800 {
		scale = 2
	}
	runes := []rune(lbl)
	charW := 5 * scale
	charH := 7 * scale
	charGap := scale
	padX := 2 * scale
	padY := scale
	tw := len(runes)*charW + maxInt(0, len(runes)-1)*charGap
	pw := tw + padX*2
	ph := charH + padY*2
	px := clampInt(cx+8, 1, maxInt(1, w-pw-1))
	py := clampInt(cy-ph-4, 1, maxInt(1, h-ph-1))
	pillRect := image.Rect(px, py, minInt(w-1, px+pw), minInt(h-1, py+ph))
	fillSolidRect(dst, pillRect, c)
	drawBitmapText(dst, pillRect.Min.X+padX, pillRect.Min.Y+padY, runes, scale, color.RGBA{R: 255, G: 255, B: 255, A: 255})
}

func drawMobileMarkersAndTouches(img image.Image, markers []MobileMarker, touches []MobileActiveTouch, showTouches bool, meta mobileShotMeta) *image.RGBA {
	dst := ensureMutableRGBA(img)
	defMarker := color.RGBA{R: 255, G: 59, B: 48, A: 255}
	for _, m := range markers {
		cx, cy := resolveOverlayPoint(m.X, m.Y, m.CoordSpace, meta)
		drawCrosshair(dst, cx, cy, parseOverlayColor(m.Color, defMarker), m.Label)
	}
	if showTouches {
		touchColor := color.RGBA{R: 255, G: 45, B: 170, A: 255}
		for _, t := range touches {
			cx, cy := resolveOverlayPoint(t.X, t.Y, "device", meta)
			drawCrosshair(dst, cx, cy, touchColor, "T"+strconv.Itoa(t.PointerID))
		}
	}
	return dst
}
