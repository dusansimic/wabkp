package export

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"
	"time"
)

// TestWriteSampleZip writes the fixture export to the file in WABKP_SAMPLE_ZIP,
// with real image and audio data. It is for looking at the HTML in a browser.
func TestWriteSampleZip(t *testing.T) {
	path := os.Getenv("WABKP_SAMPLE_ZIP")
	if path == "" {
		t.Skip("set WABKP_SAMPLE_ZIP=/path/export.zip to write a sample export")
	}
	store := fixtureStore()
	img := image.NewRGBA(image.Rect(0, 0, 240, 160))
	for y := range 160 {
		for x := range 240 {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 160, A: 255})
		}
	}
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, img); err != nil {
		t.Fatal(err)
	}
	store.objects["media/aa/photo"] = pngBytes.Bytes()
	store.objects["media/ee/sticker"] = pngBytes.Bytes()
	// One second of silence, 8 kHz mono 8 bit WAV.
	var wav bytes.Buffer
	wav.WriteString("RIFF")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(36+8000))
	wav.WriteString("WAVEfmt ")
	for _, v := range []any{uint32(16), uint16(1), uint16(1), uint32(8000), uint32(8000), uint16(1), uint16(8)} {
		_ = binary.Write(&wav, binary.LittleEndian, v)
	}
	wav.WriteString("data")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(8000))
	wav.Write(bytes.Repeat([]byte{128}, 8000))
	store.objects["media/bb/voice"] = wav.Bytes()

	b := &Builder{Store: store, Objects: store, Now: func() time.Time { return fixedNow }}
	var out bytes.Buffer
	if _, err := b.Build(context.Background(), Params{Chats: fixtureChats(), Formats: allFormats(), ContentKinds: 255}, &out); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}
