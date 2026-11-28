// Package captcha draws distorted digit images. Storage and checking live in the caller (Redis).
package captcha

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"math/big"
	mrand "math/rand/v2"
)

const (
	Digits     = 5
	capW, capH = 240, 80
)

// 5x7 bitmap font for the digits
var digitFont = [10][7]string{
	{"01110", "10001", "10011", "10101", "11001", "10001", "01110"},
	{"00100", "01100", "00100", "00100", "00100", "00100", "01110"},
	{"01110", "10001", "00001", "00010", "00100", "01000", "11111"},
	{"11110", "00001", "00001", "01110", "00001", "00001", "11110"},
	{"00010", "00110", "01010", "10010", "11111", "00010", "00010"},
	{"11111", "10000", "11110", "00001", "00001", "10001", "01110"},
	{"00110", "01000", "10000", "11110", "10001", "10001", "01110"},
	{"11111", "00001", "00010", "00100", "01000", "01000", "01000"},
	{"01110", "10001", "10001", "01110", "10001", "10001", "01110"},
	{"01110", "10001", "10001", "01111", "00001", "00010", "01100"},
}

// New returns a random answer and its PNG as a data URL.
func New() (answer, dataURL string) {
	b := make([]byte, Digits)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(10))
		if err != nil {
			panic(err)
		}
		b[i] = byte('0' + n.Int64())
	}
	answer = string(b)
	return answer, "data:image/png;base64," + base64.StdEncoding.EncodeToString(render(answer))
}

func render(text string) []byte {
	img := image.NewRGBA(image.Rect(0, 0, capW, capH))
	bg := color.RGBA{13, 27, 61, 255}
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = bg.R, bg.G, bg.B, 255
	}
	inks := []color.RGBA{{0, 170, 255, 255}, {52, 211, 153, 255}, {251, 191, 36, 255}, {226, 232, 240, 255}, {192, 132, 252, 255}}
	set := func(x, y int, c color.RGBA) {
		if x >= 0 && y >= 0 && x < capW && y < capH {
			img.SetRGBA(x, y, c)
		}
	}
	// background speckles
	for i := 0; i < 500; i++ {
		c := inks[mrand.IntN(len(inks))]
		c.A = 255
		set(mrand.IntN(capW), mrand.IntN(capH), color.RGBA{c.R / 2, c.G / 2, c.B / 2, 255})
	}
	// digits: each one scaled, sheared and shifted a little differently
	const cell = 6
	x0 := 14 + mrand.IntN(8)
	for _, ch := range text {
		glyph := digitFont[ch-'0']
		ink := inks[mrand.IntN(len(inks))]
		shear := mrand.Float64()*0.4 - 0.2
		dy := 10 + mrand.IntN(20)
		for row := 0; row < 7; row++ {
			for col := 0; col < 5; col++ {
				if glyph[row][col] != '1' {
					continue
				}
				for py := 0; py < cell; py++ {
					for px := 0; px < cell; px++ {
						y := dy + row*cell + py
						x := x0 + col*cell + px + int(shear*float64(row*cell+py))
						if mrand.IntN(20) != 0 { // a few holes in the strokes
							set(x, y, ink)
						}
					}
				}
			}
		}
		x0 += 5*cell + 10 + mrand.IntN(5)
	}
	// lines across the text
	for i := 0; i < 3; i++ {
		ink := inks[mrand.IntN(len(inks))]
		xa, ya, xb, yb := mrand.IntN(capW/3), mrand.IntN(capH), capW-mrand.IntN(capW/3), mrand.IntN(capH)
		for s := 0; s <= capW; s++ {
			t := float64(s) / capW
			x, y := xa+int(t*float64(xb-xa)), ya+int(t*float64(yb-ya))
			set(x, y, ink)
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	return buf.Bytes()
}
