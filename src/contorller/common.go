package contorller

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
)

func isSafeLinkName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func getenv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// statusFor is 403 for a path outside the allowed roots, 400 for anything else
// wrong with a link request.
func statusFor(err error) int {
	if errors.Is(err, errPathNotAllowed) {
		return http.StatusForbidden
	}
	return http.StatusBadRequest
}
