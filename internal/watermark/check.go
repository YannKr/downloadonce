package watermark

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

// UnusableFileError means the source file itself is the problem, so trying
// again cannot help. Its text is written for the person who uploaded the file.
type UnusableFileError struct {
	Message string
	Err     error
}

func (e *UnusableFileError) Error() string { return e.Message }
func (e *UnusableFileError) Unwrap() error { return e.Err }

// CheckSource reports whether an uploaded file can be opened, so that a damaged
// one is refused at upload instead of failing for every recipient later.
func CheckSource(ctx context.Context, path, assetType string) error {
	switch assetType {
	case "video":
		probe, err := Probe(path)
		if err == nil && probe.VideoCodec == "" {
			err = errors.New("no video stream")
		}
		if err != nil {
			return &UnusableFileError{"this video could not be opened; it may be damaged", err}
		}
	case "document":
		tmp, err := os.CreateTemp("", "downloadonce-check-*.pdf")
		if err != nil {
			return err
		}
		tmp.Close()
		defer os.Remove(tmp.Name())
		return preparePDF(ctx, path, tmp.Name())
	default:
		if err := runMagick(ctx, "check", firstFrame(path), "null:"); err != nil {
			return &UnusableFileError{"this image could not be opened; it may be damaged", err}
		}
	}
	return nil
}

// preparePDF writes a copy that pdfcpu can stamp. pdfcpu rejects the /Legal
// attestation that official documents carry (govinfo.gov, for one). It and
// /Perms belong to a digital signature over the untouched file, which stamping
// a name on the pages invalidates in any case.
func preparePDF(c context.Context, inputPath, outputPath string) error {
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	conf.Cmd = model.ADDWATERMARKS

	f, err := os.Open(inputPath)
	if err != nil {
		return err
	}
	defer f.Close()
	ctx, err := api.ReadContext(c, f, conf)
	if errors.Is(err, pdfcpu.ErrWrongPassword) {
		return &UnusableFileError{"this PDF is protected with a password; upload a copy without one", err}
	}
	if err != nil {
		return &UnusableFileError{"this PDF could not be opened; it may be damaged", err}
	}
	root, err := ctx.Catalog()
	if err != nil {
		return &UnusableFileError{"this PDF could not be opened; it may be damaged", err}
	}
	root.Delete("Legal")
	root.Delete("Perms")
	if err := api.ValidateContext(c, ctx); err != nil {
		return &UnusableFileError{"this PDF does not follow the PDF standard and cannot be marked; try saving it again from a PDF reader", err}
	}
	if err := api.WriteContextFile(c, ctx, outputPath); err != nil {
		return fmt.Errorf("prepare pdf: %w", err)
	}
	return nil
}
