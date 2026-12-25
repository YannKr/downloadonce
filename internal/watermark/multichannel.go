package watermark

// Multi-channel DWT-DCT-SVD watermarking (enhanced mode).
//
// Embeds the same payload redundantly in both Y (luminance) and U (chrominance)
// channels. Detection uses majority-vote across channels for improved robustness.
//
// Scale factors:
//   - Y channel: 24 (lower to minimize visible artifacts in luminance)
//   - U channel: 36 (current standard value)
//
// Detection majority-vote:
//   - If Y and U agree on a bit → use that value
//   - If they disagree → use U (higher scale = stronger embedding)
//   - If CRC fails, fall back to each channel independently

import (
	"context"
	"encoding/hex"
	"fmt"
)

const (
	// wmScaleY is the embedding strength for the Y (luminance) channel.
	// Lower than U to minimize visible artifacts in the more perceptually
	// important luminance channel.
	wmScaleY = 24.0
	// wmScaleU is the embedding strength for the U (chrominance) channel.
	// Same as the standard single-channel scale.
	wmScaleU = 36.0
)

// GoEnhancedImageEmbed embeds a DWT-DCT-SVD watermark in both Y and U channels
// for improved robustness against attacks.
func GoEnhancedImageEmbed(ctx context.Context, inputPath, outputPath, payloadHex string, jpegQuality int) error {
	bits, err := hexToBits(payloadHex)
	if err != nil {
		return fmt.Errorf("enhanced embed: invalid payload hex: %w", err)
	}
	wmLen := len(bits)

	img, err := loadImageNRGBA(inputPath)
	if err != nil {
		return fmt.Errorf("enhanced embed: load image: %w", err)
	}

	bounds := img.Bounds()
	fullH := bounds.Dy()
	fullW := bounds.Dx()
	h := (fullH / 4) * 4
	w := (fullW / 4) * 4
	if h < 8 || w < 8 {
		return fmt.Errorf("enhanced embed: image too small (%dx%d)", fullH, fullW)
	}

	numBlocks := (h / 2 / wmBlockSize) * (w / 2 / wmBlockSize)
	if numBlocks < wmLen {
		return fmt.Errorf("enhanced embed: image too small, only %d blocks for %d bits", numBlocks, wmLen)
	}

	// The Y channel gets the lower scale, U the standard one.
	if err := embedBands(img, h, w, bits, wmScaleY, wmScaleU); err != nil {
		return fmt.Errorf("enhanced embed: %w", err)
	}

	return saveImage(img, outputPath, jpegQuality)
}

// GoEnhancedImageDetect extracts a watermark using multi-channel majority vote.
// Tries Y+U majority vote first, then falls back to individual channels.
func GoEnhancedImageDetect(ctx context.Context, inputPath string, payloadLengthBytes int) (string, error) {
	wmLen := payloadLengthBytes * 8

	img, err := loadImageNRGBA(inputPath)
	if err != nil {
		return "", fmt.Errorf("enhanced detect: load image: %w", err)
	}

	bounds := img.Bounds()
	fullH := bounds.Dy()
	fullW := bounds.Dx()
	h := (fullH / 4) * 4
	w := (fullW / 4) * 4
	if h < 8 || w < 8 {
		return "", fmt.Errorf("enhanced detect: image too small")
	}

	yBits, uBits := detectBands(img, h, w, wmLen, wmScaleY, wmScaleU)
	voted := majorityVoteBits(yBits, uBits)

	// Majority vote first, then U alone (stronger embedding), then Y alone.
	for _, bits := range [][]int{voted, uBits, yBits} {
		payload := bitsToBytes(bits)
		if _, _, valid := ParsePayload(payload); valid {
			return hex.EncodeToString(payload), nil
		}
	}

	// No valid CRC found — return the majority-voted result anyway
	// (caller can try fuzzy matching)
	return hex.EncodeToString(bitsToBytes(voted)), nil
}

// majorityVoteBits combines two bit extractions using majority vote.
// When Y and U disagree, U wins (higher scale = stronger embedding).
func majorityVoteBits(yBits, uBits []int) []int {
	n := len(yBits)
	if len(uBits) < n {
		n = len(uBits)
	}
	result := make([]int, n)
	for i := 0; i < n; i++ {
		if yBits[i] == uBits[i] {
			result[i] = yBits[i]
		} else {
			// Disagree → U wins (stronger embedding)
			result[i] = uBits[i]
		}
	}
	return result
}
