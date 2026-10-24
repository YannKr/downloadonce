package handler

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"testing"

	"github.com/YannKr/downloadonce/internal/auth"
)

// countingReader counts how many bytes the handler pulled from the body.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func TestBrandingLogoUploadStopsReadingAnOversizedBody(t *testing.T) {
	h := newTestHandler(t)
	seedAccountAssetRecipient(t, h.DB, "acct-a")

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	hdr := textproto.MIMEHeader{}
	hdr.Set("Content-Disposition", `form-data; name="logo"; filename="logo.png"`)
	hdr.Set("Content-Type", "image/png")
	part, err := mw.CreatePart(hdr)
	if err != nil {
		t.Fatalf("create part: %v", err)
	}
	part.Write(bytes.Repeat([]byte{0}, 10<<20)) // 10 MiB, far over the 500 KB logo limit
	mw.Close()
	total := int64(buf.Len())

	body := &countingReader{r: &buf}
	r := httptest.NewRequest(http.MethodPost, "/settings/branding/logo", body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r = r.WithContext(auth.ContextWithAccountAndRole(r.Context(), "acct-a", "member", "tester"))
	rec := httptest.NewRecorder()
	h.BrandingLogoUpload(rec, r)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 back to settings", rec.Code)
	}
	// ParseMultipartForm's argument only limits memory. Without a cap on
	// the body the whole request is read and spilled to a temp file.
	if body.n >= 2<<20 {
		t.Fatalf("handler read %d of %d bytes, want it to stop near the logo limit", body.n, total)
	}
	if entries, _ := os.ReadDir(filepath.Join(h.Cfg.DataDir, "branding", "acct-a")); len(entries) != 0 {
		t.Fatalf("an oversized logo was written: %v", entries)
	}
}
