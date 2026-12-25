package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/YannKr/downloadonce/internal/auth"
	"github.com/YannKr/downloadonce/internal/db"
	"github.com/YannKr/downloadonce/internal/model"
	"github.com/YannKr/downloadonce/internal/safehttp"
	"github.com/YannKr/downloadonce/internal/watermark"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type assetUploadData struct {
	URLValue string // repopulate URL field on error
}

func (h *Handler) AssetList(w http.ResponseWriter, r *http.Request) {
	accountID := auth.AccountFromContext(r.Context())
	assets, err := db.ListAssets(h.DB, accountID, auth.IsAdmin(r.Context()))
	if err != nil {
		slog.Error("list assets", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}
	h.renderAuth(w, r, "assets.html", "Assets", assets)
}

func (h *Handler) AssetUploadForm(w http.ResponseWriter, r *http.Request) {
	h.renderAuth(w, r, "asset_upload.html", "Upload Asset", assetUploadData{})
}

func (h *Handler) AssetUploadSubmit(w http.ResponseWriter, r *http.Request) {
	accountID := auth.AccountFromContext(r.Context())

	r.Body = http.MaxBytesReader(w, r.Body, h.Cfg.MaxUploadBytes)
	if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
		h.renderAuth(w, r, "asset_upload.html", "Upload Assets", nil)
		return
	}

	files := r.MultipartForm.File["files"]
	if len(files) == 0 {
		h.render(w, r, "asset_upload.html", PageData{
			Title: "Upload Assets", Authenticated: true,
			IsAdmin: auth.IsAdmin(r.Context()), UserName: auth.NameFromContext(r.Context()),
			Error: "No files selected.",
		})
		return
	}

	uploaded := 0
	var lastErr string
	for _, fh := range files {
		if err := h.processOneUpload(accountID, fh); err != nil {
			slog.Warn("upload failed", "file", fh.Filename, "error", err)
			lastErr = fmt.Sprintf("Failed to upload %s: %v", fh.Filename, err)
		} else {
			uploaded++
		}
	}

	if uploaded == 0 && lastErr != "" {
		h.render(w, r, "asset_upload.html", PageData{
			Title: "Upload Assets", Authenticated: true,
			IsAdmin: auth.IsAdmin(r.Context()), UserName: auth.NameFromContext(r.Context()),
			Error: lastErr,
		})
		return
	}
	if lastErr != "" {
		setFlash(w, fmt.Sprintf("%d of %d files uploaded. %s", uploaded, len(files), lastErr))
	}

	http.Redirect(w, r, "/assets", http.StatusSeeOther)
}

func (h *Handler) AssetFetchURL(w http.ResponseWriter, r *http.Request) {
	accountID := auth.AccountFromContext(r.Context())

	if err := r.ParseForm(); err != nil {
		h.renderAuth(w, r, "asset_upload.html", "Upload Asset", assetUploadData{})
		return
	}

	rawURL := strings.TrimSpace(r.FormValue("url"))
	if rawURL == "" {
		h.renderAuth(w, r, "asset_upload.html", "Upload Asset", assetUploadData{URLValue: rawURL})
		return
	}

	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		h.render(w, r, "asset_upload.html", PageData{
			Title: "Upload Asset", Authenticated: true,
			IsAdmin: auth.IsAdmin(r.Context()), UserName: auth.NameFromContext(r.Context()),
			Error: "Invalid URL — must start with http:// or https://",
			Data:  assetUploadData{URLValue: rawURL},
		})
		return
	}

	if err := safehttp.ValidateURL(rawURL); err != nil {
		h.render(w, r, "asset_upload.html", PageData{
			Title: "Upload Asset", Authenticated: true,
			IsAdmin: auth.IsAdmin(r.Context()), UserName: auth.NameFromContext(r.Context()),
			Error: "URL rejected: " + err.Error(),
			Data:  assetUploadData{URLValue: rawURL},
		})
		return
	}

	client := safehttp.Client(30 * time.Minute)
	resp, err := client.Get(rawURL)
	if err != nil {
		h.render(w, r, "asset_upload.html", PageData{
			Title: "Upload Asset", Authenticated: true,
			IsAdmin: auth.IsAdmin(r.Context()), UserName: auth.NameFromContext(r.Context()),
			Error: fmt.Sprintf("Failed to fetch URL: %v", err),
			Data:  assetUploadData{URLValue: rawURL},
		})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		h.render(w, r, "asset_upload.html", PageData{
			Title: "Upload Asset", Authenticated: true,
			IsAdmin: auth.IsAdmin(r.Context()), UserName: auth.NameFromContext(r.Context()),
			Error: fmt.Sprintf("Remote server returned %d", resp.StatusCode),
			Data:  assetUploadData{URLValue: rawURL},
		})
		return
	}

	// Derive filename: prefer Content-Disposition, fall back to URL path
	originalName := filepath.Base(parsed.Path)
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			if fn := params["filename"]; fn != "" {
				originalName = fn
			}
		}
	}
	if originalName == "" || originalName == "." || originalName == "/" {
		originalName = "download"
	}

	body := io.LimitReader(resp.Body, h.Cfg.MaxUploadBytes)
	if err := h.processAssetFromReader(accountID, body, originalName); err != nil {
		h.render(w, r, "asset_upload.html", PageData{
			Title: "Upload Asset", Authenticated: true,
			IsAdmin: auth.IsAdmin(r.Context()), UserName: auth.NameFromContext(r.Context()),
			Error: fmt.Sprintf("Import failed: %v", err),
			Data:  assetUploadData{URLValue: rawURL},
		})
		return
	}

	setFlash(w, "Asset imported from URL.")
	http.Redirect(w, r, "/assets", http.StatusSeeOther)
}

func (h *Handler) processOneUpload(accountID string, header *multipart.FileHeader) error {
	file, err := header.Open()
	if err != nil {
		return err
	}
	defer file.Close()
	return h.processAssetFromReader(accountID, file, header.Filename)
}

func (h *Handler) processAssetFromReader(accountID string, r io.Reader, originalName string) error {
	// Detect MIME type from first 512 bytes, then prepend them back via MultiReader
	var sniff [512]byte
	n, _ := io.ReadFull(r, sniff[:])
	mimeType := http.DetectContentType(sniff[:n])
	r = io.MultiReader(bytes.NewReader(sniff[:n]), r)

	// Check allowed types
	origExt := strings.ToLower(filepath.Ext(originalName))
	ext, ok := watermark.MimeToExt[mimeType]
	if !ok {
		found := false
		for _, e := range watermark.MimeToExt {
			if e == origExt {
				ext = origExt
				for m, x := range watermark.MimeToExt {
					if x == origExt {
						mimeType = m
						break
					}
				}
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("unsupported file type: %s", mimeType)
		}
	}

	assetType := watermark.MimeToAssetType[mimeType]
	assetID := uuid.New().String()

	assetDir := filepath.Join(h.Cfg.DataDir, "originals", assetID)
	if err := os.MkdirAll(assetDir, 0755); err != nil {
		return fmt.Errorf("create asset dir: %w", err)
	}

	srcPath := filepath.Join(assetDir, "source"+ext)

	dst, err := os.Create(srcPath)
	if err != nil {
		os.RemoveAll(assetDir)
		return fmt.Errorf("create file: %w", err)
	}

	hasher := sha256.New()
	written, err := io.Copy(dst, io.TeeReader(r, hasher))
	dst.Close()
	if err != nil {
		os.RemoveAll(assetDir)
		return fmt.Errorf("write file: %w", err)
	}

	sha256Hex := hex.EncodeToString(hasher.Sum(nil))

	if err := watermark.CheckSource(context.Background(), srcPath, assetType); err != nil {
		os.RemoveAll(assetDir)
		return err
	}

	var duration *float64
	var width, height *int64
	var pageCount *int
	if assetType == "video" {
		probe, err := watermark.Probe(srcPath)
		if err != nil {
			slog.Warn("ffprobe failed", "error", err)
		} else {
			duration = &probe.DurationSecs
			w64 := int64(probe.Width)
			h64 := int64(probe.Height)
			width = &w64
			height = &h64
		}
	} else {
		probe, err := watermark.Probe(srcPath)
		if err == nil && probe.Width > 0 {
			w64 := int64(probe.Width)
			h64 := int64(probe.Height)
			width = &w64
			height = &h64
		}
	}

	// PDF-specific: get page count
	if assetType == "document" {
		if pc, err := watermark.PDFPageCount(srcPath); err == nil && pc > 0 {
			pageCount = &pc
		}
	}

	thumbPath := filepath.Join(assetDir, "thumb.jpg")
	ctx := context.Background()
	if assetType == "video" {
		seekSec := 1.0
		if duration != nil && *duration > 10 {
			seekSec = *duration * 0.1
		}
		if err := watermark.ExtractVideoThumbnail(ctx, srcPath, thumbPath, seekSec); err != nil {
			slog.Warn("thumbnail extraction failed", "error", err)
		}
	} else if assetType == "document" {
		if err := watermark.ExtractPDFThumbnail(srcPath, thumbPath); err != nil {
			slog.Warn("pdf thumbnail extraction failed", "error", err)
		}
	} else {
		if err := watermark.ExtractImageThumbnail(ctx, srcPath, thumbPath); err != nil {
			slog.Warn("thumbnail extraction failed", "error", err)
		}
	}

	asset := &model.Asset{
		ID:           assetID,
		AccountID:    accountID,
		OriginalName: originalName,
		AssetType:    assetType,
		OriginalPath: filepath.Join("originals", assetID, "source"+ext),
		FileSize:     written,
		SHA256:       sha256Hex,
		MimeType:     mimeType,
		Duration:     duration,
		Width:        width,
		Height:       height,
		PageCount:    pageCount,
	}

	if err := db.CreateAsset(h.DB, asset); err != nil {
		os.RemoveAll(assetDir)
		return fmt.Errorf("insert asset: %w", err)
	}

	return nil
}

func (h *Handler) AssetThumbnail(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	accountID := auth.AccountFromContext(r.Context())

	asset, err := db.GetAsset(h.DB, id)
	if err != nil || asset == nil || (asset.AccountID != accountID && !auth.IsAdmin(r.Context())) {
		http.NotFound(w, r)
		return
	}

	thumbPath := filepath.Join(h.Cfg.DataDir, "originals", id, "thumb.jpg")
	if _, err := os.Stat(thumbPath); os.IsNotExist(err) {
		// PDFs only get a thumbnail where Ghostscript is installed.
		w.Header().Set("Content-Type", "image/svg+xml")
		io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 60 40"><rect width="60" height="40" fill="#e9ecef"/><path d="M22 7h11l6 6v20H22z" fill="#fff" stroke="#868e96"/><path d="M26 18h9M26 22h9M26 26h6" stroke="#868e96"/></svg>`)
		return
	}
	http.ServeFile(w, r, thumbPath)
}

func (h *Handler) AssetDownload(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	accountID := auth.AccountFromContext(r.Context())

	asset, err := db.GetAsset(h.DB, id)
	if err != nil || asset == nil || (asset.AccountID != accountID && !auth.IsAdmin(r.Context())) {
		http.NotFound(w, r)
		return
	}

	fullPath := filepath.Join(h.Cfg.DataDir, asset.OriginalPath)
	w.Header().Set("Content-Disposition", attachment(asset.OriginalName))
	http.ServeFile(w, r, fullPath)
}

func (h *Handler) AssetRename(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	accountID := auth.AccountFromContext(r.Context())

	asset, err := db.GetAsset(h.DB, id)
	if err != nil || asset == nil || (asset.AccountID != accountID && !auth.IsAdmin(r.Context())) {
		http.NotFound(w, r)
		return
	}

	newName := strings.TrimSpace(r.FormValue("name"))
	if newName == "" {
		setFlash(w, "Name cannot be empty.")
		http.Redirect(w, r, "/assets", http.StatusSeeOther)
		return
	}

	if err := db.RenameAsset(h.DB, id, newName); err != nil {
		slog.Error("rename asset", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}

	http.Redirect(w, r, "/assets", http.StatusSeeOther)
}

func (h *Handler) AssetDelete(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	accountID := auth.AccountFromContext(r.Context())

	asset, err := db.GetAsset(h.DB, id)
	if err != nil || asset == nil || (asset.AccountID != accountID && !auth.IsAdmin(r.Context())) {
		http.NotFound(w, r)
		return
	}

	db.DeleteAsset(h.DB, id)
	os.RemoveAll(filepath.Join(h.Cfg.DataDir, "originals", id))

	db.InsertAuditLog(h.DB, auth.AccountFromContext(r.Context()), "asset_deleted", "asset", id, "", r.RemoteAddr)

	setFlash(w, "Asset deleted.")
	http.Redirect(w, r, "/assets", http.StatusSeeOther)
}
