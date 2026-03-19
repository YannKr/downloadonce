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
	"image"
	"image/draw"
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

	yPlane, uPlane, vPlane := extractYUVPlanes(img, h, w)

	// Embed in Y channel with lower scale
	modifiedY, err := embedChannelDwtDctSvd(yPlane, bits, wmLen, wmScaleY)
	if err != nil {
		return fmt.Errorf("enhanced embed Y: %w", err)
	}

	// Embed in U channel with standard scale
	modifiedU, err := embedChannelDwtDctSvd(uPlane, bits, wmLen, wmScaleU)
	if err != nil {
		return fmt.Errorf("enhanced embed U: %w", err)
	}

	// Reconstruct with both modified channels
	out := image.NewNRGBA(bounds)
	draw.Draw(out, bounds, img, bounds.Min, draw.Src)
	putYUVPlanes(out, modifiedY, modifiedU, vPlane, h, w)

	return saveImage(out, outputPath, jpegQuality)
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

	yPlane, uPlane, _ := extractYUVPlanes(img, h, w)

	// Extract from Y channel
	yBits, yErr := detectChannelDwtDctSvd(yPlane, wmLen, wmScaleY)
	// Extract from U channel
	uBits, uErr := detectChannelDwtDctSvd(uPlane, wmLen, wmScaleU)

	// Try majority-vote combination first
	if yErr == nil && uErr == nil {
		votedBits := majorityVoteBits(yBits, uBits)
		payload := bitsToBytes(votedBits)
		payloadHex := hex.EncodeToString(payload)

		// Verify CRC
		payloadBytes, decErr := hex.DecodeString(payloadHex)
		if decErr == nil {
			_, _, valid := ParsePayload(payloadBytes)
			if valid {
				return payloadHex, nil
			}
		}
	}

	// Fallback: try U channel alone (stronger embedding)
	if uErr == nil {
		payload := bitsToBytes(uBits)
		payloadHex := hex.EncodeToString(payload)
		payloadBytes, decErr := hex.DecodeString(payloadHex)
		if decErr == nil {
			_, _, valid := ParsePayload(payloadBytes)
			if valid {
				return payloadHex, nil
			}
		}
	}

	// Fallback: try Y channel alone
	if yErr == nil {
		payload := bitsToBytes(yBits)
		payloadHex := hex.EncodeToString(payload)
		payloadBytes, decErr := hex.DecodeString(payloadHex)
		if decErr == nil {
			_, _, valid := ParsePayload(payloadBytes)
			if valid {
				return payloadHex, nil
			}
		}
	}

	// No valid CRC found — return the majority-voted result anyway
	// (caller can try fuzzy matching)
	if yErr == nil && uErr == nil {
		votedBits := majorityVoteBits(yBits, uBits)
		payload := bitsToBytes(votedBits)
		return hex.EncodeToString(payload), nil
	}
	if uErr == nil {
		payload := bitsToBytes(uBits)
		return hex.EncodeToString(payload), nil
	}
	if yErr == nil {
		payload := bitsToBytes(yBits)
		return hex.EncodeToString(payload), nil
	}

	return "", fmt.Errorf("enhanced detect: both channels failed: Y=%v, U=%v", yErr, uErr)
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
