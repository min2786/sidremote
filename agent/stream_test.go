package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"image/png"
	"math/rand"
	"testing"
)

// 인코더 결과가 [type][x][y][w][h][이미지] 형식이고, PNG 는 원본과 픽셀이 똑같은지
func TestTileMessages(t *testing.T) {
	pix, w, _ := benchScreen()
	tiles := []Rect{{0, 0, 128, 128}, {1792, 1024, 128, 56}}
	enc := newTileEncoder()
	for _, c := range []struct {
		out   [][]byte
		typ   byte
		exact bool
	}{{enc.Encode(pix, w*4, tiles, 70), msgTile, false}, {enc.EncodePNG(pix, w*4, tiles), msgTilePNG, true}} {
		for i, m := range c.out {
			tl := tiles[i]
			if m[0] != c.typ {
				t.Fatalf("type %d, want %d", m[0], c.typ)
			}
			got := Rect{int(binary.LittleEndian.Uint16(m[1:])), int(binary.LittleEndian.Uint16(m[3:])), int(binary.LittleEndian.Uint16(m[5:])), int(binary.LittleEndian.Uint16(m[7:]))}
			if got != tl {
				t.Fatalf("header %v, want %v", got, tl)
			}
			var img image.Image
			var err error
			if c.typ == msgTilePNG {
				img, err = png.Decode(bytes.NewReader(m[tileHdr:]))
			} else {
				img, err = jpeg.Decode(bytes.NewReader(m[tileHdr:]))
			}
			if err != nil {
				t.Fatal(err)
			}
			if img.Bounds().Dx() != tl.W || img.Bounds().Dy() != tl.H {
				t.Fatalf("size %v, want %dx%d", img.Bounds(), tl.W, tl.H)
			}
			if c.exact {
				for y := 0; y < tl.H; y++ {
					for x := 0; x < tl.W; x++ {
						r, g, b, _ := img.At(x, y).RGBA()
						o := (tl.Y+y)*w*4 + (tl.X+x)*4
						if byte(r>>8) != pix[o+2] || byte(g>>8) != pix[o+1] || byte(b>>8) != pix[o] {
							t.Fatalf("pixel %d,%d differs", x, y)
						}
					}
				}
			}
		}
	}
}

// 1920×1080 BGRA 화면: 글자처럼 잘게 바뀌는 무늬
func benchScreen() ([]byte, int, int) {
	w, h := 1920, 1080
	pix := make([]byte, w*h*4)
	r := rand.New(rand.NewSource(1))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := (y*w + x) * 4
			v := byte(230)
			if (x/7+y/11)%5 == 0 || r.Intn(40) == 0 {
				v = byte(r.Intn(90))
			}
			pix[i], pix[i+1], pix[i+2], pix[i+3] = v, v, byte(int(v)*3/4), 255
		}
	}
	return pix, w, h
}

func allTiles(w, h int) []Rect {
	var t []Rect
	for y := 0; y < h; y += tileSize {
		for x := 0; x < w; x += tileSize {
			t = append(t, Rect{x, y, min(tileSize, w-x), min(tileSize, h-y)})
		}
	}
	return t
}

// 화면 전체를 JPEG 타일로 (화면이 크게 바뀔 때)
func BenchmarkEncodeJPEGFull(b *testing.B) {
	pix, w, h := benchScreen()
	tiles := allTiles(w, h)
	enc := newTileEncoder()
	b.ReportAllocs()
	for b.Loop() {
		enc.Encode(pix, w*4, tiles, 70)
	}
}

// 멈춘 부분 선명하게 (한 번에 최대 24타일)
func BenchmarkEncodePNGRefine(b *testing.B) {
	pix, w, h := benchScreen()
	tiles := allTiles(w, h)[:24]
	enc := newTileEncoder()
	b.ReportAllocs()
	for b.Loop() {
		enc.EncodePNG(pix, w*4, tiles)
	}
}

// 바뀐 곳 찾기 (거의 안 바뀐 화면)
func BenchmarkDiffTilesIdle(b *testing.B) {
	pix, w, h := benchScreen()
	prev := make([]byte, len(pix))
	copy(prev, pix)
	pix[500*w*4+900*4] ^= 1
	b.ReportAllocs()
	for b.Loop() {
		diffTiles(pix, w*4, prev, w, h, false)
		prev[500*w*4+900*4] ^= 1
	}
}
