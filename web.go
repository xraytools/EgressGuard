package main

import (
	"embed"
	"html/template"
	"net/http"
	"time"
)

//go:embed web/templates/*.html web/assets/app.css web/assets/*.js
var webFiles embed.FS

const revisionPreviewLength = 10

var webTemplates = template.Must(template.New("web").Funcs(template.FuncMap{
	"date":           formatDashboardDate,
	"minutes":        func(seconds int) int { return seconds / 60 },
	"shortRevision":  shortRevision,
	"revisionSuffix": revisionSuffix,
	"applyStatus":    applyStatus,
}).ParseFS(webFiles, "web/templates/*.html"))

func formatDashboardDate(timestamp int64) string {
	if timestamp == 0 {
		return "—"
	}
	return time.Unix(timestamp, 0).UTC().Format("2006-01-02 15:04:05 UTC")
}

func shortRevision(revision string) string {
	return revision[:min(len(revision), revisionPreviewLength)]
}

func revisionSuffix(revision string) string {
	return revision[min(len(revision), revisionPreviewLength):]
}

func applyStatus(active bool, lastError, appliedRevision, desiredRevision string) string {
	switch {
	case !active:
		return "Revoked"
	case lastError != "":
		return "Error"
	case appliedRevision == desiredRevision:
		return "Applied"
	default:
		return "Pending"
	}
}

func registerWebAssets(mux *http.ServeMux) {
	mux.HandleFunc("GET /assets/app.css", serveWebAsset("web/assets/app.css", "text/css; charset=utf-8"))
	mux.HandleFunc("GET /assets/theme.js", serveWebAsset("web/assets/theme.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /assets/dashboard.js", serveWebAsset("web/assets/dashboard.js", "text/javascript; charset=utf-8"))
}

func serveWebAsset(path, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		http.ServeFileFS(w, r, webFiles, path)
	}
}
