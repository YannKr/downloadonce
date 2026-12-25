package handler

import (
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/YannKr/downloadonce/internal/auth"
	"github.com/YannKr/downloadonce/internal/db"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// detectExtensions are the file types the leak check accepts: everything a
// campaign can deliver, plus the containers a leaked video tends to turn up in.
var detectExtensions = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".tif": true, ".tiff": true,
	".mp4": true, ".mkv": true, ".avi": true, ".mov": true, ".webm": true,
	".pdf": true,
}

func (h *Handler) DetectForm(w http.ResponseWriter, r *http.Request) {
	h.renderAuth(w, r, "detect.html", "Detect Watermark", nil)
}

func (h *Handler) DetectSubmit(w http.ResponseWriter, r *http.Request) {
	accountID := auth.AccountFromContext(r.Context())

	r.Body = http.MaxBytesReader(w, r.Body, h.Cfg.MaxUploadBytes)
	if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
		h.render(w, r, "detect.html", PageData{
			Title: "Detect Watermark", Authenticated: true,
			IsAdmin: auth.IsAdmin(r.Context()), UserName: auth.NameFromContext(r.Context()),
			Error: "Failed to parse upload.",
		})
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		h.render(w, r, "detect.html", PageData{
			Title: "Detect Watermark", Authenticated: true,
			IsAdmin: auth.IsAdmin(r.Context()), UserName: auth.NameFromContext(r.Context()),
			Error: "No file selected.",
		})
		return
	}
	defer file.Close()

	// Validate file extension
	ext := strings.ToLower(filepath.Ext(header.Filename))
	if !detectExtensions[ext] {
		h.render(w, r, "detect.html", PageData{
			Title: "Detect Watermark", Authenticated: true,
			IsAdmin: auth.IsAdmin(r.Context()), UserName: auth.NameFromContext(r.Context()),
			Error: "Unsupported file type. Please upload an image (JPEG/PNG/WebP/TIFF), a PDF or a video (MP4/MKV/AVI/MOV/WebM).",
		})
		return
	}

	jobID := uuid.New().String()

	// Save uploaded file
	detectDir := filepath.Join(h.Cfg.DataDir, "detect", jobID)
	if err := os.MkdirAll(detectDir, 0755); err != nil {
		slog.Error("create detect dir", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}

	inputPath := filepath.Join(detectDir, "input"+ext)
	dst, err := os.Create(inputPath)
	if err != nil {
		slog.Error("create detect file", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}
	defer dst.Close()

	if _, err := io.Copy(dst, file); err != nil {
		slog.Error("save detect file", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}

	// Enqueue detection job
	if err := db.EnqueueDetectJob(h.DB, jobID, accountID, inputPath, "detect"); err != nil {
		slog.Error("enqueue detect job", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}

	http.Redirect(w, r, "/detect/"+jobID, http.StatusSeeOther)
}

func (h *Handler) DetectResult(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "id")

	job, err := db.GetJob(h.DB, jobID)
	if err != nil {
		slog.Error("get detect job", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}
	if job == nil {
		http.Error(w, "Not found", 404)
		return
	}
	// EnqueueDetectJob stores the submitting account in campaign_id, which is
	// how APIDetectGet checks ownership. This page never checked at all.
	if job.CampaignID != auth.AccountFromContext(r.Context()) && !auth.IsAdmin(r.Context()) {
		http.Error(w, "Not found", 404)
		return
	}

	h.renderAuth(w, r, "detect_result.html", "Detection Result", job)
}
