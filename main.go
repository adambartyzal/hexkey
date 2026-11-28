package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"hexkey/internal/render"
	"hexkey/internal/web"
)

func main() {
	contentDir := flag.String("dir", "./content", "Path to the Markdown content directory")
	port := flag.Int("port", 8080, "HTTP server port")
	siteName := flag.String("name", "Hexkey", "Site name shown in the top-left header and page title")
	logoPath := flag.String("logo", "", "Optional path to a cover logo image (PNG/JPEG) for PDF export")
	flag.Parse()

	mdRenderer, err := render.NewMarkdownRenderer()
	if err != nil {
		log.Fatalf("failed to initialize renderer: %v", err)
	}

	pdfRenderer, err := render.NewPDFRenderer(mdRenderer, *logoPath)
	if err != nil {
		log.Fatalf("failed to initialize PDF renderer: %v", err)
	}
	defer pdfRenderer.Close()

	srv, err := web.NewServer(*contentDir, *siteName, mdRenderer, pdfRenderer)
	if err != nil {
		log.Fatalf("failed to initialize server for %q: %v", *contentDir, err)
	}
	defer srv.Close()

	addr := fmt.Sprintf(":%d", *port)
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		log.Println("shutting down...")
		_ = httpServer.Close()
	}()

	log.Printf("Hexkey listening on http://localhost:%d (content: %s)", *port, *contentDir)
	if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server error: %v", err)
	}
}
