package pastes

import (
	"bytes"
	_ "embed"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// Paste thumbnails (GET /{id}/thumbnail.png) for link previews: the title, the first five lines in a code panel and
// the Pastefy logo on a dark background with a blue-to-purple glow. The Java server rendered an SVG template with
// Batik; this draws the same layout directly. Sizes and positions are the template's.

var (
	//go:embed assets/PlusJakartaSans.ttf
	plusJakartaSans []byte
	//go:embed assets/JetBrainsMono.ttf
	jetBrainsMono []byte
	//go:embed assets/logo.svg
	logoSVG string
)

const (
	thumbWidth  = 1027
	thumbHeight = 471
)

var (
	gradientFrom = color.NRGBA{0x1D, 0x43, 0xB0, 0xFF}
	gradientTo   = color.NRGBA{0x91, 0x1D, 0x8B, 0xFF}
)

// gradient is the template's linear gradient from (361.947, 204.5) to (1099.25, 521.65).
func gradient(x, y float64) color.NRGBA {
	const x1, y1, x2, y2 = 361.947, 204.5, 1099.25, 521.65
	dx, dy := x2-x1, y2-y1
	t := ((x-x1)*dx + (y-y1)*dy) / (dx*dx + dy*dy)
	t = math.Max(0, math.Min(1, t))
	lerp := func(a, b uint8) uint8 { return uint8(math.Round(float64(a) + (float64(b)-float64(a))*t)) }
	return color.NRGBA{lerp(gradientFrom.R, gradientTo.R), lerp(gradientFrom.G, gradientTo.G), lerp(gradientFrom.B, gradientTo.B), 0xFF}
}

// gradientImage paints the gradient with an extra opacity.
type gradientImage struct{ alpha float64 }

func (g gradientImage) ColorModel() color.Model { return color.NRGBAModel }
func (g gradientImage) Bounds() image.Rectangle { return image.Rect(-1e9, -1e9, 1e9, 1e9) }
func (g gradientImage) At(x, y int) color.Color {
	c := gradient(float64(x)+0.5, float64(y)+0.5)
	c.A = uint8(math.Round(255 * g.alpha))
	return c
}

// thumbnailAssets are parsed once.
type thumbnailAssets struct {
	// The fonts are shared; faces aren't safe for concurrent use, so each thumbnail makes its own
	title, code *opentype.Font
	// background is everything but the text: the glow, the code panel and the logo (the text never overlaps the
	// logo, so drawing it last as the template does gives the same picture)
	background *image.RGBA
}

type logoLayer struct {
	outline, mask []pathCmd
	maskRect      [4]float64 // x, y, w, h
	color         color.NRGBA
}

var (
	assetsOnce sync.Once
	assets     *thumbnailAssets
	assetsErr  error
)

func loadThumbnailAssets() (*thumbnailAssets, error) {
	assetsOnce.Do(func() {
		t := &thumbnailAssets{}
		if t.title, assetsErr = opentype.Parse(plusJakartaSans); assetsErr != nil {
			return
		}
		if t.code, assetsErr = opentype.Parse(jetBrainsMono); assetsErr != nil {
			return
		}
		var logo []logoLayer
		if logo, assetsErr = parseLogo(logoSVG); assetsErr != nil {
			return
		}
		t.background = renderBackground(logo)
		assets = t
	})
	return assets, assetsErr
}

var (
	maskPattern  = regexp.MustCompile(`(?s)<mask id="([^"]+)"[^>]*x="([\d.]+)" y="([\d.]+)" width="([\d.]+)" height="([\d.]+)"[^>]*>.*?<path d="([^"]+)"/>\s*</mask>`)
	layerPattern = regexp.MustCompile(`<path d="([^"]+)" fill="([^"]+)"(?: fill-opacity="([\d.]+)")? mask="url\(#([^)]+)\)"/>`)
)

// parseLogo reads the logo's three layers: each is an outline shape drawn outside the letters (its mask cuts the
// letters out), in pink, blue and white.
func parseLogo(svg string) ([]logoLayer, error) {
	masks := map[string]logoLayer{}
	for _, m := range maskPattern.FindAllStringSubmatch(svg, -1) {
		var l logoLayer
		for i := 0; i < 4; i++ {
			l.maskRect[i], _ = strconv.ParseFloat(m[2+i], 64)
		}
		cmds, err := parsePath(m[6])
		if err != nil {
			return nil, err
		}
		l.mask = cmds
		masks[m[1]] = l
	}
	var out []logoLayer
	for _, m := range layerPattern.FindAllStringSubmatch(svg, -1) {
		l, ok := masks[m[4]]
		if !ok {
			return nil, errors.New("logo: unknown mask " + m[4])
		}
		cmds, err := parsePath(m[1])
		if err != nil {
			return nil, err
		}
		l.outline = cmds
		c := color.NRGBA{0xFF, 0xFF, 0xFF, 0xFF}
		if m[2] != "white" {
			v, err := strconv.ParseUint(strings.TrimPrefix(m[2], "#"), 16, 32)
			if err != nil {
				return nil, err
			}
			c = color.NRGBA{uint8(v >> 16), uint8(v >> 8), uint8(v), 0xFF}
		}
		if m[3] != "" {
			o, _ := strconv.ParseFloat(m[3], 64)
			c.A = uint8(math.Round(255 * o))
		}
		l.color = c
		out = append(out, l)
	}
	if len(out) != 3 {
		return nil, errors.New("logo: expected 3 layers")
	}
	return out, nil
}

// pathCmd is one absolute SVG path command (M, L, C or Z; H and V become L).
type pathCmd struct {
	op  byte
	pts []float64
}

var pathToken = regexp.MustCompile(`[MmLlHhVvCcZz]|-?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]?\d+)?`)

// parsePath reads the absolute commands the logo uses (M, L, H, V, C, Z).
func parsePath(d string) ([]pathCmd, error) {
	var out []pathCmd
	var op byte
	var nums []float64
	var cx, cy float64
	flush := func() error {
		need := map[byte]int{'M': 2, 'L': 2, 'H': 1, 'V': 1, 'C': 6, 'Z': 0}[op]
		if op == 0 {
			return nil
		}
		if op == 'Z' {
			out = append(out, pathCmd{op: 'Z'})
			return nil
		}
		if need == 0 || len(nums)%need != 0 {
			return errors.New("path: bad arguments for " + string(op))
		}
		for i := 0; i < len(nums); i += need {
			a := nums[i : i+need]
			switch op {
			case 'M':
				// Extra pairs after M are line-tos
				o := byte('M')
				if i > 0 {
					o = 'L'
				}
				out = append(out, pathCmd{op: o, pts: []float64{a[0], a[1]}})
				cx, cy = a[0], a[1]
			case 'L':
				out = append(out, pathCmd{op: 'L', pts: []float64{a[0], a[1]}})
				cx, cy = a[0], a[1]
			case 'H':
				out = append(out, pathCmd{op: 'L', pts: []float64{a[0], cy}})
				cx = a[0]
			case 'V':
				out = append(out, pathCmd{op: 'L', pts: []float64{cx, a[0]}})
				cy = a[0]
			case 'C':
				out = append(out, pathCmd{op: 'C', pts: append([]float64{}, a...)})
				cx, cy = a[4], a[5]
			}
		}
		return nil
	}
	for _, tok := range pathToken.FindAllString(d, -1) {
		if c := tok[0]; (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
			if err := flush(); err != nil {
				return nil, err
			}
			if c >= 'a' {
				return nil, errors.New("path: relative commands aren't supported")
			}
			op, nums = c, nil
			continue
		}
		v, err := strconv.ParseFloat(tok, 64)
		if err != nil {
			return nil, err
		}
		nums = append(nums, v)
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}

// rasterize fills a path (with the logo's translate(59, 330) scale(1.5) when logo is set) into an alpha mask the
// size of the thumbnail.
func rasterize(cmds []pathCmd, tx, ty, s float64) *image.Alpha {
	r := vector.NewRasterizer(thumbWidth, thumbHeight)
	p := func(i int, pts []float64) (float32, float32) {
		return float32(tx + s*pts[i]), float32(ty + s*pts[i+1])
	}
	open := false
	for _, c := range cmds {
		switch c.op {
		case 'M':
			if open {
				r.ClosePath()
			}
			r.MoveTo(p(0, c.pts))
			open = true
		case 'L':
			r.LineTo(p(0, c.pts))
		case 'C':
			x1, y1 := p(0, c.pts)
			x2, y2 := p(2, c.pts)
			x3, y3 := p(4, c.pts)
			r.CubeTo(x1, y1, x2, y2, x3, y3)
		case 'Z':
			r.ClosePath()
			open = false
		}
	}
	if open {
		r.ClosePath()
	}
	dst := image.NewAlpha(image.Rect(0, 0, thumbWidth, thumbHeight))
	r.Draw(dst, dst.Bounds(), image.Opaque, image.Point{})
	return dst
}

// roundedRect adds a rounded rectangle to the rasterizer (corners as short line segments), clockwise or, for a
// hole, counter-clockwise.
func roundedRect(r *vector.Rasterizer, x, y, w, h, rad float64, ccw bool) {
	const steps = 16
	var pts [][2]float64
	corners := [][3]float64{ // centre and starting angle of each quarter circle, clockwise from the top right
		{x + w - rad, y + rad, -math.Pi / 2},
		{x + w - rad, y + h - rad, 0},
		{x + rad, y + h - rad, math.Pi / 2},
		{x + rad, y + rad, math.Pi},
	}
	for _, c := range corners {
		for i := 0; i <= steps; i++ {
			t := c[2] + float64(i)/steps*math.Pi/2
			pts = append(pts, [2]float64{c[0] + rad*math.Cos(t), c[1] + rad*math.Sin(t)})
		}
	}
	if ccw {
		for i, j := 0, len(pts)-1; i < j; i, j = i+1, j-1 {
			pts[i], pts[j] = pts[j], pts[i]
		}
	}
	r.MoveTo(float32(pts[0][0]), float32(pts[0][1]))
	for _, p := range pts[1:] {
		r.LineTo(float32(p[0]), float32(p[1]))
	}
	r.ClosePath()
}

// drawGlow paints the template's blurred ellipse (centre (766, 491.5), radii 458 x 325.5, turned -14.0236°, filled
// with the gradient at 90% and blurred with a standard deviation of 150). The blur runs at a quarter of the size.
func drawGlow(dst *image.RGBA) {
	const (
		scale            = 4
		ox, oy           = -400.0, -400.0 // the blurred area reaches well past the picture
		gw, gh           = (thumbWidth + 800) / scale, (thumbHeight + 800) / scale
		cx, cy, rx, ry   = 766.0, 491.5, 458.0, 325.5
		angle            = -14.0236 * math.Pi / 180
		sigma            = 150.0 / scale
		opacity          = 0.9
		boxPasses        = 3
		premultipliedMax = 1.0
	)
	cosA, sinA := math.Cos(-angle), math.Sin(-angle)
	// Premultiplied r, g, b, a planes
	planes := [4][]float64{}
	for i := range planes {
		planes[i] = make([]float64, gw*gh)
	}
	for j := 0; j < gh; j++ {
		for i := 0; i < gw; i++ {
			x := ox + (float64(i)+0.5)*scale
			y := oy + (float64(j)+0.5)*scale
			dx, dy := x-cx, y-cy
			ux := dx*cosA - dy*sinA
			uy := dx*sinA + dy*cosA
			if (ux*ux)/(rx*rx)+(uy*uy)/(ry*ry) > 1 {
				continue
			}
			c := gradient(x, y)
			k := j*gw + i
			planes[0][k] = float64(c.R) / 255 * opacity
			planes[1][k] = float64(c.G) / 255 * opacity
			planes[2][k] = float64(c.B) / 255 * opacity
			planes[3][k] = opacity * premultipliedMax
		}
	}
	// Three box blurs approximate a Gaussian
	box := int(math.Round(math.Sqrt(12*sigma*sigma/boxPasses + 1)))
	if box%2 == 0 {
		box++
	}
	for p := range planes {
		for n := 0; n < boxPasses; n++ {
			boxBlur(planes[p], gw, gh, box/2)
		}
	}
	b := dst.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			fx := (float64(x)+0.5-ox)/scale - 0.5
			fy := (float64(y)+0.5-oy)/scale - 0.5
			var px [4]float64
			for p := range planes {
				px[p] = bilinear(planes[p], gw, gh, fx, fy)
			}
			// Over the existing (opaque) background
			o := dst.PixOffset(x, y)
			for ch := 0; ch < 3; ch++ {
				bg := float64(dst.Pix[o+ch]) / 255
				v := px[ch] + bg*(1-px[3])
				dst.Pix[o+ch] = uint8(math.Round(math.Max(0, math.Min(1, v)) * 255))
			}
		}
	}
}

func boxBlur(p []float64, w, h, r int) {
	tmp := make([]float64, len(p))
	n := float64(2*r + 1)
	for y := 0; y < h; y++ {
		row := p[y*w : (y+1)*w]
		sum := 0.0
		for i := -r; i <= r; i++ {
			sum += row[clampInt(i, 0, w-1)]
		}
		for x := 0; x < w; x++ {
			tmp[y*w+x] = sum / n
			sum += row[clampInt(x+r+1, 0, w-1)] - row[clampInt(x-r, 0, w-1)]
		}
	}
	for x := 0; x < w; x++ {
		sum := 0.0
		for i := -r; i <= r; i++ {
			sum += tmp[clampInt(i, 0, h-1)*w+x]
		}
		for y := 0; y < h; y++ {
			p[y*w+x] = sum / n
			sum += tmp[clampInt(y+r+1, 0, h-1)*w+x] - tmp[clampInt(y-r, 0, h-1)*w+x]
		}
	}
}

func clampInt(v, lo, hi int) int { return max(lo, min(hi, v)) }

func bilinear(p []float64, w, h int, x, y float64) float64 {
	x0, y0 := int(math.Floor(x)), int(math.Floor(y))
	fx, fy := x-float64(x0), y-float64(y0)
	at := func(i, j int) float64 { return p[clampInt(j, 0, h-1)*w+clampInt(i, 0, w-1)] }
	top := at(x0, y0)*(1-fx) + at(x0+1, y0)*fx
	bottom := at(x0, y0+1)*(1-fx) + at(x0+1, y0+1)*fx
	return top*(1-fy) + bottom*fy
}

// thumbnailLines returns the first five lines as the template shows them (tabs as one space, as Batik drew them).
func thumbnailLines(content string) []string {
	lines := strings.Split(content, "\n")
	// Java's split drops trailing empty strings
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > 5 {
		lines = lines[:5]
	}
	for i, l := range lines {
		lines[i] = strings.NewReplacer("\r", "", "\t", " ").Replace(l)
	}
	return lines
}

// renderBackground draws the parts of the thumbnail that don't change.
func renderBackground(logo []logoLayer) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, thumbWidth, thumbHeight))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	drawGlow(img)

	// The code panel and its gradient border
	r := vector.NewRasterizer(thumbWidth, thumbHeight)
	roundedRect(r, 399, 169, 916, 504, 23, false)
	r.Draw(img, img.Bounds(), image.NewUniform(color.NRGBA{0x2C, 0x2C, 0x2C, 179}), image.Point{})
	r = vector.NewRasterizer(thumbWidth, thumbHeight)
	roundedRect(r, 399, 169, 916, 504, 23, false)
	roundedRect(r, 401, 171, 912, 500, 21, true)
	r.Draw(img, img.Bounds(), gradientImage{alpha: 0.95}, image.Point{})

	// The logo: each outline layer, with the letters cut out by its mask
	for _, l := range logo {
		outline := rasterize(l.outline, 59, 330, 1.5)
		letters := rasterize(l.mask, 59, 330, 1.5)
		mx0, my0 := 59+1.5*l.maskRect[0], 330+1.5*l.maskRect[1]
		mx1, my1 := mx0+1.5*l.maskRect[2], my0+1.5*l.maskRect[3]
		mask := image.NewAlpha(img.Bounds())
		for y := 0; y < thumbHeight; y++ {
			for x := 0; x < thumbWidth; x++ {
				fx, fy := float64(x)+0.5, float64(y)+0.5
				if fx < mx0 || fx > mx1 || fy < my0 || fy > my1 {
					continue
				}
				o := outline.AlphaAt(x, y).A
				cut := letters.AlphaAt(x, y).A
				mask.SetAlpha(x, y, color.Alpha{uint8(uint32(o) * uint32(255-cut) / 255)})
			}
		}
		draw.DrawMask(img, img.Bounds(), image.NewUniform(l.color), image.Point{}, mask, image.Point{}, draw.Over)
	}
	return img
}

// RenderThumbnail draws a thumbnail for a title and the first lines of a paste and encodes it as PNG.
func RenderThumbnail(title string, lines []string) ([]byte, error) {
	as, err := loadThumbnailAssets()
	if err != nil {
		return nil, err
	}
	titleFace, err := opentype.NewFace(as.title, &opentype.FaceOptions{Size: 60, DPI: 72, Hinting: font.HintingNone})
	if err != nil {
		return nil, err
	}
	defer titleFace.Close()
	codeFace, err := opentype.NewFace(as.code, &opentype.FaceOptions{Size: 40, DPI: 72, Hinting: font.HintingNone})
	if err != nil {
		return nil, err
	}
	defer codeFace.Close()
	img := image.NewRGBA(as.background.Bounds())
	copy(img.Pix, as.background.Pix)

	white := image.NewUniform(color.White)
	text := func(face font.Face, src image.Image, x, y float64, s string) {
		d := &font.Drawer{Dst: img, Src: src, Face: face, Dot: fixed.Point26_6{X: fixed.Int26_6(x * 64), Y: fixed.Int26_6(y * 64)}}
		d.DrawString(s)
	}
	// The template asks for weight 700; the embedded variable font only has its default instance, so the title is
	// drawn three times, slightly shifted, to come close to the Java server's bolder title
	for _, dx := range []float64{0, 0.7, 1.4} {
		text(titleFace, white, 56+dx, 100.044, title)
	}
	dim := image.NewUniform(color.NRGBA{0xFF, 0xFF, 0xFF, 77})
	for i := 0; i < 5; i++ {
		y := 240 + float64(i)*50
		text(codeFace, dim, 437, y, strconv.Itoa(i+1))
		if i < len(lines) {
			text(codeFace, white, 480, y, lines[i])
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// thumbnail is GET /{id}/thumbnail.png. Private and encrypted pastes have none (the web app's routes answer).
func thumbnail(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		p := a.Store.PasteByKey(c.Param("id"))
		if p == nil || p.IsPrivate() || p.IsEncrypted() {
			return nil, httpx.ErrNext
		}
		var content string
		if p.IsFile() {
			if f := a.Store.PasteFileFor(p.Key); f != nil {
				content = "File: " + store.Deref(f.FileName) + "\n" + config.HumanSize(store.Deref(f.Size))
			}
		} else {
			content = a.Store.Content(p, true)
		}
		png, err := RenderThumbnail(store.Deref(p.Title), thumbnailLines(content))
		if err != nil {
			log.Printf("rendering the thumbnail of paste %s failed: %v", p.Key, err)
			return nil, err
		}
		return httpx.Raw{ContentType: "image/png", Body: png}, nil
	}
}
