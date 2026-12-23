package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math"
	"os"

	"golang.org/x/image/draw"
)

// Tidy phone photos of paper: straighten, crop to the page, even out the lighting.
// Standard library plus x/image only. Analysis runs on a ~400px copy, so a 12MP photo costs tens of
// milliseconds. Conservative: when unsure it leaves the photo alone.

const (
	smallSide = 400
	maxPixels = 64_000_000
)

// ---------------------------------------------------------------- loading with EXIF orientation
func loadOriented(path string) (*image.RGBA, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if c, _, err := image.DecodeConfig(bytes.NewReader(b)); err != nil {
		return nil, err
	} else if int64(c.Width)*int64(c.Height) > maxPixels { // a tiny file can unpack to gigabytes
		return nil, errors.New("this picture is too large to read")
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return orient(toRGBA(img), exifOrientation(b)), nil
}

func toRGBA(img image.Image) *image.RGBA {
	if r, ok := img.(*image.RGBA); ok && r.Rect.Min == (image.Point{}) {
		return r
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	return dst
}

// exifOrientation reads the EXIF orientation tag (1..8) from JPEG bytes; 1 when absent.
func exifOrientation(b []byte) int {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return 1
	}
	i := 2
	for i+4 < len(b) {
		if b[i] != 0xFF {
			return 1
		}
		marker, n := b[i+1], int(binary.BigEndian.Uint16(b[i+2:]))
		if marker == 0xE1 && i+4+n-2 <= len(b) && n > 14 && string(b[i+4:i+10]) == "Exif\x00\x00" {
			t := b[i+10 : i+2+n]
			var bo binary.ByteOrder = binary.BigEndian
			if string(t[:2]) == "II" {
				bo = binary.LittleEndian
			}
			off := int(bo.Uint32(t[4:]))
			if off+2 > len(t) {
				return 1
			}
			cnt := int(bo.Uint16(t[off:]))
			for k := 0; k < cnt; k++ {
				e := off + 2 + 12*k
				if e+12 > len(t) {
					break
				}
				if bo.Uint16(t[e:]) == 0x0112 {
					if v := int(bo.Uint16(t[e+8:])); v >= 1 && v <= 8 {
						return v
					}
				}
			}
			return 1
		}
		if marker == 0xDA {
			return 1
		}
		i += 2 + n
	}
	return 1
}

func orient(src *image.RGBA, o int) *image.RGBA {
	if o <= 1 || o > 8 {
		return src
	}
	w, h := src.Rect.Dx(), src.Rect.Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var nx, ny int
			switch o {
			case 2:
				nx, ny = w-1-x, y
			case 3:
				nx, ny = w-1-x, h-1-y
			case 4:
				nx, ny = x, h-1-y
			case 5:
				nx, ny = y, x
			case 6:
				nx, ny = h-1-y, x
			case 7:
				nx, ny = h-1-y, w-1-x
			case 8:
				nx, ny = y, w-1-x
			}
			copy(dst.Pix[ny*dst.Stride+nx*4:ny*dst.Stride+nx*4+4], src.Pix[y*src.Stride+x*4:y*src.Stride+x*4+4])
		}
	}
	return dst
}

// ---------------------------------------------------------------- grayscale helpers
type grayImg struct {
	w, h int
	pix  []uint8
}

func grayOf(img *image.RGBA) grayImg {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	g := grayImg{w, h, make([]uint8, w*h)}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			o := y*img.Stride + x*4
			g.pix[y*w+x] = uint8((299*int(img.Pix[o]) + 587*int(img.Pix[o+1]) + 114*int(img.Pix[o+2])) / 1000)
		}
	}
	return g
}

// smallGray: grayscale copy whose longest side is at most smallSide (like PIL's thumbnail).
func smallGray(img *image.RGBA) grayImg {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	k := math.Min(1, float64(smallSide)/float64(maxI(w, h)))
	tw, th := maxI(1, int(math.Round(float64(w)*k))), maxI(1, int(math.Round(float64(h)*k)))
	if tw == w && th == h {
		return grayOf(img)
	}
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Src, nil)
	return grayOf(dst)
}

func otsuHist(hist *[256]int) int {
	total, sum := 0, 0
	for i, h := range hist {
		total += h
		sum += i * h
	}
	best, thr, wB, sB := -1.0, 128, 0, 0
	for i, h := range hist {
		wB += h
		if wB == 0 {
			continue
		}
		wF := total - wB
		if wF == 0 {
			break
		}
		sB += i * h
		mB, mF := float64(sB)/float64(wB), float64(sum-sB)/float64(wF)
		if v := float64(wB) * float64(wF) * (mB - mF) * (mB - mF); v > best {
			best, thr = v, i
		}
	}
	return thr
}

func (g grayImg) otsu() int {
	var h [256]int
	for _, v := range g.pix {
		h[v]++
	}
	return otsuHist(&h)
}

// box applies a min or max filter of odd size k (separable).
func (g grayImg) box(k int, max bool) grayImg {
	r := k / 2
	tmp := grayImg{g.w, g.h, make([]uint8, len(g.pix))}
	out := grayImg{g.w, g.h, make([]uint8, len(g.pix))}
	pick := func(a, b uint8) uint8 {
		if max == (a > b) {
			return a
		}
		return b
	}
	for y := 0; y < g.h; y++ {
		for x := 0; x < g.w; x++ {
			v := g.pix[y*g.w+x]
			for d := -r; d <= r; d++ {
				if xx := x + d; xx >= 0 && xx < g.w {
					v = pick(v, g.pix[y*g.w+xx])
				}
			}
			tmp.pix[y*g.w+x] = v
		}
	}
	for y := 0; y < g.h; y++ {
		for x := 0; x < g.w; x++ {
			v := tmp.pix[y*g.w+x]
			for d := -r; d <= r; d++ {
				if yy := y + d; yy >= 0 && yy < g.h {
					v = pick(v, tmp.pix[yy*g.w+x])
				}
			}
			out.pix[y*g.w+x] = v
		}
	}
	return out
}

// rotateGray rotates counter-clockwise by deg about the centre (no expansion), filling with fill.
func (g grayImg) rotate(deg float64, fill uint8) grayImg {
	rad := deg * math.Pi / 180
	cs, sn := math.Cos(rad), math.Sin(rad)
	cx, cy := float64(g.w)/2, float64(g.h)/2
	out := grayImg{g.w, g.h, make([]uint8, len(g.pix))}
	for y := 0; y < g.h; y++ {
		for x := 0; x < g.w; x++ {
			dx, dy := float64(x)+0.5-cx, float64(y)+0.5-cy
			sx, sy := cx+dx*cs-dy*sn-0.5, cy+dx*sn+dy*cs-0.5
			x0, y0 := int(math.Floor(sx)), int(math.Floor(sy))
			if x0 < 0 || y0 < 0 || x0 >= g.w-1 || y0 >= g.h-1 {
				out.pix[y*g.w+x] = fill
				continue
			}
			fx, fy := sx-float64(x0), sy-float64(y0)
			p := func(xx, yy int) float64 { return float64(g.pix[yy*g.w+xx]) }
			v := p(x0, y0)*(1-fx)*(1-fy) + p(x0+1, y0)*fx*(1-fy) + p(x0, y0+1)*(1-fx)*fy + p(x0+1, y0+1)*fx*fy
			out.pix[y*g.w+x] = uint8(v + 0.5)
		}
	}
	return out
}

// ---------------------------------------------------------------- skew and page box
// skewAngle: degrees to rotate counter-clockwise so text lines run level (0 when unsure).
// Projection profile: with lines level, row means alternate strongly, so their variance peaks.
func skewAngle(img *image.RGBA) float64 {
	small := smallGray(img)
	thr := small.otsu()
	ink := grayImg{small.w, small.h, make([]uint8, len(small.pix))}
	any := false
	for i, v := range small.pix {
		if int(v) < thr {
			ink.pix[i] = 255
			any = true
		}
	}
	if !any {
		return 0
	}
	ink = ink.box(3, true)
	score := func(a float64) float64 {
		r := ink.rotate(a, 0)
		rows := make([]float64, r.h)
		mean := 0.0
		for y := 0; y < r.h; y++ {
			s := 0.0
			for x := 0; x < r.w; x++ {
				s += float64(r.pix[y*r.w+x])
			}
			rows[y] = s / float64(r.w)
			mean += rows[y]
		}
		mean /= float64(r.h)
		v := 0.0
		for _, x := range rows {
			v += (x - mean) * (x - mean)
		}
		return v
	}
	base := score(0)
	bestA, bestS := 0.0, base
	for a := -8; a <= 8; a++ {
		if s := score(float64(a)); s > bestS {
			bestA, bestS = float64(a), s
		}
	}
	for _, step := range []float64{0.5, 0.25} {
		c := bestA
		for _, a := range []float64{c - step, c + step} {
			if s := score(a); s > bestS {
				bestA, bestS = a, s
			}
		}
	}
	if math.Abs(bestA) < 0.6 || bestS < base*1.08 {
		return 0
	}
	return bestA
}

// pageBox: bounding box of the bright page against a darker background, in full-size pixels.
func pageBox(img *image.RGBA) (image.Rectangle, bool) {
	small := smallGray(img)
	thr := small.otsu()
	mask := grayImg{small.w, small.h, make([]uint8, len(small.pix))}
	for i, v := range small.pix {
		if int(v) > thr {
			mask.pix[i] = 255
		}
	}
	mask = mask.box(5, false).box(5, true)
	minX, minY, maxX, maxY := small.w, small.h, -1, -1
	for y := 0; y < mask.h; y++ {
		for x := 0; x < mask.w; x++ {
			if mask.pix[y*mask.w+x] != 0 {
				minX, maxX = minI(minX, x), maxI(maxX, x+1)
				minY, maxY = minI(minY, y), maxI(maxY, y+1)
			}
		}
	}
	if maxX < 0 {
		return image.Rectangle{}, false
	}
	frac := float64((maxX-minX)*(maxY-minY)) / float64(small.w*small.h)
	if frac < 0.35 || frac > 0.97 {
		return image.Rectangle{}, false
	}
	on, tot := 0, 0
	for j := 0; j < 40; j++ {
		for i := 0; i < 40; i++ {
			x := minX + (maxX-minX)*i/40
			y := minY + (maxY-minY)*j/40
			tot++
			if mask.pix[y*mask.w+x] != 0 {
				on++
			}
		}
	}
	if float64(on)/float64(tot) < 0.7 {
		return image.Rectangle{}, false
	}
	k := float64(img.Rect.Dx()) / float64(small.w)
	pad := 6.0
	r := image.Rect(
		maxI(0, int((float64(minX)-pad)*k)), maxI(0, int((float64(minY)-pad)*k)),
		minI(img.Rect.Dx(), int((float64(maxX)+pad)*k)), minI(img.Rect.Dy(), int((float64(maxY)+pad)*k)))
	return r, true
}

// ---------------------------------------------------------------- cleaning
func rotateRGBA(img *image.RGBA, deg float64) *image.RGBA {
	rad := deg * math.Pi / 180
	cs, sn := math.Cos(rad), math.Sin(rad)
	w, h := img.Rect.Dx(), img.Rect.Dy()
	cx, cy := float64(w)/2, float64(h)/2
	out := image.NewRGBA(img.Rect)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dx, dy := float64(x)+0.5-cx, float64(y)+0.5-cy
			sx, sy := cx+dx*cs-dy*sn-0.5, cy+dx*sn+dy*cs-0.5
			x0, y0 := int(math.Floor(sx)), int(math.Floor(sy))
			o := y*out.Stride + x*4
			if x0 < 0 || y0 < 0 || x0 >= w-1 || y0 >= h-1 {
				out.Pix[o], out.Pix[o+1], out.Pix[o+2], out.Pix[o+3] = 255, 255, 255, 255
				continue
			}
			fx, fy := sx-float64(x0), sy-float64(y0)
			for c := 0; c < 3; c++ {
				p := func(xx, yy int) float64 { return float64(img.Pix[yy*img.Stride+xx*4+c]) }
				v := p(x0, y0)*(1-fx)*(1-fy) + p(x0+1, y0)*fx*(1-fy) + p(x0, y0+1)*(1-fx)*fy + p(x0+1, y0+1)*fx*fy
				out.Pix[o+c] = uint8(v + 0.5)
			}
			out.Pix[o+3] = 255
		}
	}
	return out
}

func crop(img *image.RGBA, r image.Rectangle) *image.RGBA {
	r = r.Intersect(img.Bounds())
	out := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(out, out.Bounds(), img, r.Min, draw.Src)
	return out
}

// autocontrast stretches levels on luminance (1% cutoff each end) and applies the same scale to every
// channel, which lifts a dim page while keeping colours true.
func autocontrast(img *image.RGBA, cutoff float64) {
	var hist [256]int
	n := img.Rect.Dx() * img.Rect.Dy()
	for i := 0; i < len(img.Pix); i += 4 {
		hist[(299*int(img.Pix[i])+587*int(img.Pix[i+1])+114*int(img.Pix[i+2]))/1000]++
	}
	cut := int(float64(n) * cutoff / 100)
	lo, hi, acc := 0, 255, 0
	for i := 0; i < 256; i++ {
		if acc += hist[i]; acc > cut {
			lo = i
			break
		}
	}
	acc = 0
	for i := 255; i >= 0; i-- {
		if acc += hist[i]; acc > cut {
			hi = i
			break
		}
	}
	if hi <= lo {
		return
	}
	scale := 255.0 / float64(hi-lo)
	var lut [256]uint8
	for i := range lut {
		v := (float64(i) - float64(lo)) * scale
		lut[i] = uint8(math.Max(0, math.Min(255, v)))
	}
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2] = lut[img.Pix[i]], lut[img.Pix[i+1]], lut[img.Pix[i+2]]
	}
}

// sharpen: a light unsharp mask (3x3 box blur twice ~ gaussian radius 1.2, amount 60%, threshold 3).
func sharpen(img *image.RGBA) {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	blur := make([]uint8, len(img.Pix))
	copy(blur, img.Pix)
	tmp := make([]uint8, len(img.Pix))
	for pass := 0; pass < 2; pass++ {
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				for c := 0; c < 3; c++ {
					s, n := 0, 0
					for d := -1; d <= 1; d++ {
						if xx := x + d; xx >= 0 && xx < w {
							s += int(blur[y*img.Stride+xx*4+c])
							n++
						}
					}
					tmp[y*img.Stride+x*4+c] = uint8(s / n)
				}
			}
		}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				for c := 0; c < 3; c++ {
					s, n := 0, 0
					for d := -1; d <= 1; d++ {
						if yy := y + d; yy >= 0 && yy < h {
							s += int(tmp[yy*img.Stride+x*4+c])
							n++
						}
					}
					blur[y*img.Stride+x*4+c] = uint8(s / n)
				}
			}
		}
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			for c := 0; c < 3; c++ {
				i := y*img.Stride + x*4 + c
				d := int(img.Pix[i]) - int(blur[i])
				if d >= 3 || d <= -3 {
					v := float64(img.Pix[i]) + 0.6*float64(d)
					img.Pix[i] = uint8(math.Max(0, math.Min(255, v)))
				}
			}
		}
	}
}

// cleanPhoto writes a tidied JPEG to dest.
func cleanPhoto(src, dest string) error {
	img, err := loadOriented(src)
	if err != nil {
		return err
	}
	if a := skewAngle(img); a != 0 {
		img = rotateRGBA(img, a)
		m := int(0.012 * float64(minI(img.Rect.Dx(), img.Rect.Dy())))
		img = crop(img, image.Rect(m, m, img.Rect.Dx()-m, img.Rect.Dy()-m))
	}
	if r, ok := pageBox(img); ok {
		img = crop(img, r)
	}
	autocontrast(img, 1)
	sharpen(img)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 88}); err != nil {
		return err
	}
	return os.WriteFile(dest, buf.Bytes(), 0o644)
}

var _ = color.RGBA{}
