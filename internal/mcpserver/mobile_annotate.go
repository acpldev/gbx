package mcpserver

import (
	"image"
	"image/color"
	"image/draw"
	"math"
	"strings"
)

// MobileAnnotatedElement is one entry in the compact legend returned alongside
// an annotated mobile_screenshot (Set-of-Marks overlay).
type MobileAnnotatedElement struct {
	Ref   string     `json:"ref"`
	Role  string     `json:"role"`
	Label string     `json:"label,omitempty"`
	Box   [4]float64 `json:"box"`
}

// 5x7 crisp bitmap font glyphs for Set-of-Marks pill labels (e1, e2, ..., e999).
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
	'e': {0x00, 0x00, 0x0E, 0x11, 0x1F, 0x10, 0x0E},
	'E': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x1F},
	's': {0x00, 0x00, 0x0F, 0x10, 0x0E, 0x01, 0x1E},
	':': {0x00, 0x04, 0x04, 0x00, 0x04, 0x04, 0x00},
	'-': {0x00, 0x00, 0x00, 0x1F, 0x00, 0x00, 0x00},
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
