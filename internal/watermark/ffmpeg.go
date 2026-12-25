package watermark

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

type VideoParams struct {
	InputPath  string
	OutputPath string
	Text       string
	FontPath   string
}

// VideoWatermark burns the visible text into a re-encoded copy of a video.
//
// The text holds a recipient's name, so it reaches ffmpeg through a file with
// expansion off. Inside the filter string an apostrophe ends the quoting and
// %{...} is evaluated: the first fails the job, the second can leave the copy
// without any mark.
func VideoWatermark(ctx context.Context, p VideoParams) error {
	textFile, err := os.CreateTemp("", "downloadonce-text-*.txt")
	if err != nil {
		return fmt.Errorf("ffmpeg watermark: %w", err)
	}
	defer os.Remove(textFile.Name())
	_, err = textFile.WriteString(strings.Join(strings.Fields(p.Text), " "))
	if closeErr := textFile.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("ffmpeg watermark: write text: %w", err)
	}
	source := fmt.Sprintf("textfile=%s:expansion=none:fontfile=%s",
		escapeFilterValue(textFile.Name()), escapeFilterValue(p.FontPath))

	cornerFilter := "drawtext=" + source + ":fontcolor=white@0.15:fontsize=11:" +
		"x='if(lt(mod(t\\,60)\\,30)\\,w-text_w-20\\,20)':" +
		"y='if(lt(mod(t\\,60)\\,30)\\,h-text_h-20\\,20)'"

	centerFilter := "drawtext=" + source + ":fontcolor=white@0.08:fontsize=14:" +
		"x=(w-text_w)/2:y=(h-text_h)/2"

	// 4:2:2 and 4:4:4 masters (ProRes, for one) stay that way in HEVC, which most
	// browsers and TVs cannot play, so the picture ends in the nearest 4:2:0 format.
	// That needs even dimensions, so an odd row or column is cut off first.
	vf := cornerFilter + "," + centerFilter +
		",crop=trunc(iw/2)*2:trunc(ih/2)*2,format=yuv420p|yuv420p10le"

	// The same goes for sound that MP4 can hold but players do not expect there.
	audio := []string{"-c:a", "aac", "-b:a", "256k"}
	var duration float64
	if probe, err := Probe(p.InputPath); err == nil {
		duration = probe.DurationSecs
		switch probe.AudioCodec {
		case "aac", "mp3", "ac3", "eac3", "alac":
			audio = []string{"-c:a", "copy"}
		}
	}

	args := []string{
		"-i", p.InputPath,
		"-vf", vf,
		"-c:v", "libx265",
		"-crf", "22",
		"-preset", "medium",
		"-tag:v", "hvc1",
	}
	args = append(args, audio...)
	args = append(args, "-movflags", "+faststart", "-f", "mp4", "-y", p.OutputPath)
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)

	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ffmpeg watermark: %w\noutput: %s", err, string(output))
	}

	// ffmpeg reports success for a file whose upload or export broke off: the
	// header promises the whole film and the data stops halfway.
	result, err := Probe(p.OutputPath)
	if err != nil {
		return fmt.Errorf("ffmpeg watermark: check output: %w", err)
	}
	if missing := duration - result.DurationSecs; missing > 2 && missing > duration/20 {
		return &UnusableFileError{Message: fmt.Sprintf(
			"this video breaks off after %.0f of %.0f seconds; export or upload it again", result.DurationSecs, duration)}
	}
	return nil
}

// escapeFilterValue escapes a file path for use as an option value in an
// ffmpeg filter graph, once for the option parser and once for the graph.
func escapeFilterValue(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `'`, `\'`, `:`, `\:`).Replace(s)
	return strings.NewReplacer(`\`, `\\`, `'`, `\'`, `,`, `\,`, `;`, `\;`, `[`, `\[`, `]`, `\]`).Replace(s)
}
