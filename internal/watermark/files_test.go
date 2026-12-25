package watermark

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const testFont = "/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf"

func TestPDFWatermarkRoundTrip(t *testing.T) {
	if _, err := os.Stat(testFont); err != nil {
		t.Skip("DejaVu Sans not installed")
	}
	dir := t.TempDir()
	if err := SetupPDF(dir, testFont); err != nil {
		t.Fatal(err)
	}
	if pdfFont == "Helvetica" {
		t.Fatal("the configured font was not installed")
	}

	blank := filepath.Join(dir, "in.pdf")
	if err := os.WriteFile(blank, blankPDF(), 0644); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"Ana Ruiz", "O'Brien, 100% %p", "李雷", "Zoë: a\\b, op:1"} {
		out := filepath.Join(dir, "out.pdf")
		os.Remove(out)
		payload := PayloadHex("token-"+name, "campaign")
		if err := PDFWatermark(PDFParams{InputPath: blank, OutputPath: out, RecipientName: name, ShortID: CopyID("token-" + name), PayloadHex: payload}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := ExtractPDFMetadata(out)
		if err != nil || got != payload {
			t.Fatalf("%s: payload = %q (%v), want %q", name, got, err, payload)
		}
	}
}

func TestImageWatermarkTurnsPhotosUpright(t *testing.T) {
	if _, err := exec.LookPath(imageMagick()); err != nil {
		t.Skip("ImageMagick not installed")
	}
	dir := t.TempDir()
	in, sideways, out := filepath.Join(dir, "in.jpg"), filepath.Join(dir, "side.tiff"), filepath.Join(dir, "out.jpg")
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	f, err := os.Create(in)
	if err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(f, img, nil); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := runMagick(context.Background(), "orient", in, "-orient", "RightTop", sideways); err != nil {
		t.Fatal(err)
	}
	if err := ImageWatermark(context.Background(), ImageParams{InputPath: sideways, OutputPath: out}); err != nil {
		t.Fatal(err)
	}
	r, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	c, err := jpeg.DecodeConfig(r)
	if err != nil {
		t.Fatal(err)
	}
	if c.Width != 100 || c.Height != 200 {
		t.Fatalf("size = %dx%d, want 100x200", c.Width, c.Height)
	}
}

// blankPDF is a one-page A4 document with no content.
func blankPDF() []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	var offsets []int
	for i, obj := range []string{
		"<</Type/Catalog/Pages 2 0 R>>",
		"<</Type/Pages/Kids[3 0 R]/Count 1>>",
		"<</Type/Page/Parent 2 0 R/MediaBox[0 0 595 842]/Resources<<>>>>",
	} {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	xref := b.Len()
	b.WriteString("xref\n0 4\n0000000000 65535 f \n")
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<</Size 4/Root 1 0 R>>\nstartxref\n%d\n%%%%EOF\n", xref)
	return b.Bytes()
}

// A copy whose overlay is missing cannot be traced, so every name has to leave
// visible pixels on an all-black clip.
func TestVideoWatermarkShowsForAwkwardNames(t *testing.T) {
	if _, err := os.Stat(testFont); err != nil {
		t.Skip("DejaVu Sans not installed")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	// Paths go through the same filter string as the text used to.
	dir := filepath.Join(t.TempDir(), "it's, a [dir]: 1;2")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", dir)
	in := filepath.Join(dir, "in.mp4")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=c=black:s=641x361:d=0.2,format=yuv444p", in).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for i, name := range []string{"Ana Ruiz", "O'Brien 100%, Jr: a;b [x]", `back\slash "q" %{pts} %{nope}`, "李雷", "two\nlines"} {
		out := filepath.Join(dir, fmt.Sprintf("out%d.mp4", i))
		if err := VideoWatermark(context.Background(), VideoParams{InputPath: in, OutputPath: out, Text: WatermarkText("tok", name), FontPath: testFont}); err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		// Only the centre, where one of the two overlays is.
		px, err := exec.Command("ffmpeg", "-v", "error", "-i", out, "-frames:v", "1", "-vf", "crop=300:40", "-f", "rawvideo", "-pix_fmt", "gray", "-").Output()
		if err != nil {
			t.Fatal(err)
		}
		bright := 0
		for _, v := range px {
			if v > 8 {
				bright++
			}
		}
		if bright < 100 {
			t.Errorf("%q: %d marked pixels in the centre, want at least 100", name, bright)
		}
	}
}

func TestVideoWatermarkRefusesATruncatedFile(t *testing.T) {
	if _, err := os.Stat(testFont); err != nil {
		t.Skip("DejaVu Sans not installed")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	whole, cut := filepath.Join(dir, "whole.mp4"), filepath.Join(dir, "cut.mp4")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=320x180:r=12:d=10",
		"-f", "lavfi", "-i", "sine=d=10", "-shortest", "-c:v", "libx264", "-c:a", "aac", "-movflags", "+faststart", whole).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	data, err := os.ReadFile(whole)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cut, data[:len(data)/2], 0644); err != nil {
		t.Fatal(err)
	}
	for in, wantErr := range map[string]bool{whole: false, cut: true} {
		err := VideoWatermark(context.Background(), VideoParams{InputPath: in, OutputPath: filepath.Join(dir, "out.mp4"), Text: "x", FontPath: testFont})
		var unusable *UnusableFileError
		if got := errors.As(err, &unusable); got != wantErr || (err != nil && !wantErr) {
			t.Errorf("%s: err = %v, want refusal: %v", filepath.Base(in), err, wantErr)
		}
	}
}
