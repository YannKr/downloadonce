package watermark

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
)

type ImageParams struct {
	InputPath  string
	OutputPath string
	Text       string // empty converts the image without the visible overlay
	FontPath   string
}

// imageMagick returns the ImageMagick command. Version 7 installs "magick";
// version 6, still shipped by Ubuntu 24.04 and Debian 12, only has "convert".
var imageMagick = sync.OnceValue(func() string {
	if _, err := exec.LookPath("magick"); err != nil {
		if _, err := exec.LookPath("convert"); err == nil {
			return "convert"
		}
	}
	return "magick"
})

// escapeMagickText makes a string literal for -annotate, which otherwise
// expands % and backslash sequences and reads a file for a leading @.
func escapeMagickText(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `%%`).Replace(s)
}

func ImageWatermark(ctx context.Context, p ImageParams) error {
	// A phone photo is often stored sideways with an orientation tag. The tag
	// does not survive the watermark, so the pixels are turned upright here.
	args := []string{firstFrame(p.InputPath), "-auto-orient"}
	if p.Text != "" {
		text := escapeMagickText(p.Text)
		args = append(args,
			"-font", p.FontPath,
			"-pointsize", "24",
			"-fill", "rgba(255,255,255,0.15)",
			"-gravity", "SouthEast",
			"-annotate", "+20+20", text,
			"-gravity", "NorthWest",
			"-annotate", "+20+20", text,
			"-fill", "rgba(255,255,255,0.08)",
			"-gravity", "Center",
			"-pointsize", "32",
			"-annotate", "+0+0", text,
		)
	}
	args = append(args, "-quality", "92", p.OutputPath)
	return runMagick(ctx, "watermark", args...)
}

// firstFrame selects the first picture of a file. TIFFs often hold a thumbnail
// as well, and ImageMagick would write one numbered output file for each.
func firstFrame(path string) string {
	return path + "[0]"
}

// ConvertImage writes the input in the format given by the output's extension.
func ConvertImage(ctx context.Context, inputPath, outputPath string) error {
	return runMagick(ctx, "convert", firstFrame(inputPath), "-quality", "92", outputPath)
}

func runMagick(ctx context.Context, what string, args ...string) error {
	output, err := exec.CommandContext(ctx, imageMagick(), args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("imagemagick %s: %w\noutput: %s", what, err, string(output))
	}
	return nil
}
