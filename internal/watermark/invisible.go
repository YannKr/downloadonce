package watermark

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
)

// InvisibleImageEmbed applies an invisible DWT-DCT watermark to an image
// using the Python invisible-watermark library.
func InvisibleImageEmbed(ctx context.Context, inputPath, outputPath, payloadHex, pythonPath, scriptPath string, jpegQuality int) error {
	args, _ := json.Marshal(map[string]interface{}{
		"input_path":   inputPath,
		"output_path":  outputPath,
		"payload_hex":  payloadHex,
		"jpeg_quality": jpegQuality,
	})

	cmd := exec.CommandContext(ctx, pythonPath, scriptPath, string(args))
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("invisible embed: %w\noutput: %s", err, string(output))
	}

	var result struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return fmt.Errorf("invisible embed: failed to parse output: %s", string(output))
	}
	if result.Status != "ok" {
		return fmt.Errorf("invisible embed: %s", result.Message)
	}
	return nil
}

// InvisibleImageDetect extracts an invisible DWT-DCT watermark from an image.
// Returns the hex-encoded payload.
func InvisibleImageDetect(ctx context.Context, inputPath, pythonPath, scriptPath string, payloadLength int) (string, error) {
	args, _ := json.Marshal(map[string]interface{}{
		"input_path":     inputPath,
		"payload_length": payloadLength,
	})

	cmd := exec.CommandContext(ctx, pythonPath, scriptPath, string(args))
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("invisible detect: %w\noutput: %s", err, string(output))
	}

	var result struct {
		Status     string `json:"status"`
		PayloadHex string `json:"payload_hex"`
		Message    string `json:"message"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return "", fmt.Errorf("invisible detect: failed to parse output: %s", string(output))
	}
	if result.Status != "ok" {
		return "", fmt.Errorf("invisible detect: %s", result.Message)
	}
	return result.PayloadHex, nil
}
