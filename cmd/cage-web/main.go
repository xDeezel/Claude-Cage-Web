// cage-web serves the browser console for a local Cage workload.
package main

import (
	"crypto/tls"
	"encoding/hex"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:18443", "HTTPS listen address")
	authority := flag.String("host", "", "exact browser Host, including a non-default port")
	config := flag.String("config", os.Getenv("CLAUDE_CAGE_CONFIG"), "absolute path to the Cage workload config")
	cert := flag.String("tls-cert", "", "PEM certificate chain")
	privateKey := flag.String("tls-key", "", "private PEM key file")
	accessKey := flag.String("access-key-file", "", "private file containing a random 64-character hex access key")
	webDir := flag.String("web-dir", "", "directory built by npm --prefix ui run build:web")
	flag.Parse()
	*authority = strings.ToLower(*authority)
	if !filepath.IsAbs(*config) || !regexp.MustCompile(`^[a-zA-Z0-9.:[\]-]+$`).MatchString(*authority) || *cert == "" || *privateKey == "" || *accessKey == "" || *webDir == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if _, _, err := net.SplitHostPort(*listen); err != nil {
		log.Fatal("invalid listen address")
	}
	if err := host.CheckPrivateFile(*privateKey); err != nil {
		log.Fatal("TLS key must be a private regular file")
	}
	key, err := readAccessKey(*accessKey)
	if err != nil {
		log.Fatal(err)
	}

	root, err := os.OpenRoot(*webDir)
	if err != nil {
		log.Fatal("could not open web asset directory")
	}
	defer root.Close()
	for _, page := range []string{"web-app.html", "web-login.html", "web-browser.html", "web-desktop.html"} {
		info, err := root.Stat(page)
		if err != nil || !info.Mode().IsRegular() {
			log.Fatal("web assets missing; run npm --prefix ui run build:web")
		}
	}

	server := newWebServer(*listen, webHandler(*authority, key, 12*time.Hour, workbench.WebBackend{ConfigPath: *config}, root.FS()))
	log.Printf("Starting Cage Web on %s", *listen)
	log.Fatal(server.ListenAndServeTLS(*cert, *privateKey))
}

func newWebServer(address string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              address,
		Handler:           handler,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      55 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

func readAccessKey(path string) (string, error) {
	if err := host.CheckPrivateFile(path); err != nil {
		return "", errors.New("access key must be a private regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", errors.New("could not open access key file")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 67))
	key := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if err != nil || len(key) != 64 {
		return "", errors.New("access key must be 64 hexadecimal characters")
	}
	if _, err := hex.DecodeString(key); err != nil {
		return "", errors.New("access key must be 64 hexadecimal characters")
	}
	return key, nil
}
