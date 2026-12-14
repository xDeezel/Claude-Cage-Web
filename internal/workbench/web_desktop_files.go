package workbench

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

const WebDesktopFileLimit = 128 << 20

func desktopFileName(name string) bool {
	return browserFileName(name) && !strings.HasPrefix(name, ".") && !strings.ContainsAny(name, ":/\\") && !strings.ContainsFunc(name, unicode.IsControl)
}

// Resolve each project directory component through its already-open parent.
// A replaced path, including a symlink introduced after catalog validation,
// must never bind the transfer to a different directory.
func openDesktopProject(path string) (*os.Root, error) {
	if !filepath.IsAbs(path) {
		return nil, os.ErrInvalid
	}
	base := filepath.VolumeName(path) + string(filepath.Separator)
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Split(strings.TrimPrefix(path, base), string(filepath.Separator)) {
		before, err := root.Lstat(name)
		if err != nil || !before.IsDir() {
			root.Close()
			return nil, os.ErrPermission
		}
		next, err := root.OpenRoot(name)
		root.Close()
		if err != nil {
			return nil, err
		}
		after, err := next.Stat(".")
		if err != nil || !os.SameFile(before, after) {
			next.Close()
			return nil, os.ErrPermission
		}
		root = next
	}
	return root, nil
}

func (s *Server) webDesktopFile(w http.ResponseWriter, r *http.Request) {
	if !s.webDesktopReady() {
		http.Error(w, "XFCE desktop unavailable", http.StatusConflict)
		return
	}
	name := r.URL.Query().Get("name")
	if !desktopFileName(name) {
		http.Error(w, "Invalid file name", http.StatusBadRequest)
		return
	}
	path, err := s.desktopProject(r.PathValue("project"))
	if err != nil {
		http.Error(w, "Project unavailable", http.StatusForbidden)
		return
	}
	root, err := openDesktopProject(path)
	if err != nil {
		http.Error(w, "Project unavailable", http.StatusForbidden)
		return
	}
	defer root.Close()
	switch r.Method {
	case http.MethodGet:
		serveDesktopFile(w, r, root, name)
	case http.MethodPost:
		if r.ContentLength > WebDesktopFileLimit {
			http.Error(w, "File too large", http.StatusRequestEntityTooLarge)
			return
		}
		err := saveDesktopFile(r.Context(), root, name, r.Body)
		switch {
		case errors.Is(err, os.ErrExist):
			http.Error(w, "File already exists", http.StatusConflict)
		case errors.Is(err, errDesktopFileSize):
			http.Error(w, "File too large", http.StatusRequestEntityTooLarge)
		case err != nil:
			http.Error(w, "File could not be saved", http.StatusBadRequest)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

func serveDesktopFile(w http.ResponseWriter, r *http.Request, root *os.Root, name string) {
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	file, err := openDesktopRegular(root, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(before, info) {
		http.NotFound(w, r)
		return
	}
	if info.Size() > WebDesktopFileLimit {
		http.Error(w, "File too large", http.StatusRequestEntityTooLarge)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	http.ServeContent(w, r, name, time.Time{}, io.NewSectionReader(file, 0, info.Size()))
}

var errDesktopFileSize = errors.New("desktop file exceeds the transfer limit")

func saveDesktopFile(ctx context.Context, root *os.Root, name string, body io.Reader) error {
	temporary := ".cage-upload-" + rand.Text()
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(temporary)
	size, err := io.Copy(file, io.LimitReader(body, WebDesktopFileLimit+1))
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if size > WebDesktopFileLimit {
		return errDesktopFileSize
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// A hard link publishes a completed file atomically and refuses any
	// existing destination, including symlinks.
	return root.Link(temporary, name)
}
