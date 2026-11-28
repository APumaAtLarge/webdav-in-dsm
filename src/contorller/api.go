package contorller

import "net/http"

// NewMux returns the HTTP routes for the WebDAV API service.
func NewMux() *http.ServeMux {
	return newMux(webDAVDataRoot)
}

func newMux(dataRoot string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/symlink", handleCreateSymlink)
	mux.HandleFunc("/hardlink", handleCreateHardlink)
	mux.HandleFunc("/register", handleRegisterUser)
	randomFiles := newRandomFileCache(dataRoot)
	mux.HandleFunc("/", randomFiles.serveHTTP)
	return mux
}
