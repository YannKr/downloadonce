package watermark

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

// PDFParams holds parameters for PDF watermarking.
type PDFParams struct {
	InputPath     string
	OutputPath    string
	RecipientName string
	ShortID       string // 8-char hex identifier
	PayloadHex    string // full 16-byte payload hex for metadata
	Date          string // ISO date for footer text
}

// PDFWatermark applies visible watermarks and metadata to a PDF file.
// It adds:
// 1. Diagonal text overlay on every page (recipient name + short ID)
// 2. Footer text on every page (confidential notice)
// 3. Custom metadata fields with the watermark payload
func PDFWatermark(params PDFParams) error {
	if params.Date == "" {
		params.Date = time.Now().UTC().Format("2006-01-02")
	}

	ctx := context.Background()
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed

	// Step 1: Add diagonal watermark text on every page
	diagonalText := fmt.Sprintf("%s — %s", params.RecipientName, params.ShortID)
	diagonalWM, err := api.TextWatermark(ctx, diagonalText, "fo:DejaVu Sans, scalefactor:1.0, ro:45, op:0.08, c:0.5 0.5 0.5, mo:1", true, false, types.POINTS, conf)
	if err != nil {
		return fmt.Errorf("create diagonal watermark: %w", err)
	}

	if err := api.AddWatermarksFile(ctx, params.InputPath, params.OutputPath, nil, diagonalWM, conf); err != nil {
		return fmt.Errorf("apply diagonal watermark: %w", err)
	}

	// Step 2: Add footer text as a second watermark pass
	footerText := fmt.Sprintf("Confidential — Prepared for %s — %s", params.RecipientName, params.Date)
	footerWM, err := api.TextWatermark(ctx, footerText, "fo:DejaVu Sans, points:6, scalefactor:1.0, ro:0, op:0.06, c:0.5 0.5 0.5, pos:bc, off:0 5, mo:1", true, false, types.POINTS, conf)
	if err != nil {
		return fmt.Errorf("create footer watermark: %w", err)
	}

	// Apply footer to the already-watermarked output
	if err := api.AddWatermarksFile(ctx, params.OutputPath, "", nil, footerWM, conf); err != nil {
		return fmt.Errorf("apply footer watermark: %w", err)
	}

	// Step 3: Embed payload in PDF metadata
	if err := embedPDFMetadata(params.OutputPath, params.PayloadHex, conf); err != nil {
		// Non-fatal: watermark is still applied even if metadata fails
		fmt.Printf("warning: failed to embed PDF metadata: %v\n", err)
	}

	return nil
}

// embedPDFMetadata adds custom metadata fields to the PDF for detection.
func embedPDFMetadata(pdfPath, payloadHex string, conf *model.Configuration) error {
	properties := map[string]string{
		"X-DownloadOnce-Payload": payloadHex,
		"X-DownloadOnce-Version": "1",
	}
	return api.AddPropertiesFile(context.Background(), pdfPath, "", properties, conf)
}

// PDFPageCount returns the number of pages in a PDF file.
func PDFPageCount(pdfPath string) (int, error) {
	return api.PageCountFile(context.Background(), pdfPath)
}

// ExtractPDFMetadata reads the X-DownloadOnce-Payload from PDF properties.
// Returns empty string if not found.
func ExtractPDFMetadata(pdfPath string) (string, error) {
	f, err := os.Open(pdfPath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	props, err := api.Properties(context.Background(), f, conf)
	if err != nil {
		return "", err
	}
	if payload, ok := props["X-DownloadOnce-Payload"]; ok {
		return payload, nil
	}
	return "", nil
}

// ExtractPDFThumbnail renders page 1 of a PDF as a JPEG thumbnail.
// Uses ImageMagick's convert/magick command which can handle PDFs.
func ExtractPDFThumbnail(inputPath, outputPath string) error {
	// pdfcpu doesn't render to images. Use ImageMagick which handles PDFs
	// via Ghostscript. The [0] suffix selects the first page.
	return ExtractImageThumbnail(context.Background(), inputPath+"[0]", outputPath)
}
