package main

import (
	"encoding/base64"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"hexkey/internal/auth"
	"hexkey/internal/gitsync"
	"hexkey/internal/render"
	"hexkey/internal/store"
	"hexkey/internal/web"
)

func main() {
	contentDir := flag.String("dir", "./content", "Path to the Markdown content directory")
	port := flag.Int("port", 8080, "HTTP server port")
	siteName := flag.String("name", "Hexkey", "Site name shown in the top-left header and page title")
	dbPath := flag.String("db", "", "Optional SQLite database path; enables login, user permissions, and admin UI")
	createAdmin := flag.String("create-admin", "", "Create or update an admin account as username:password (requires -db) and exit")
	flag.Parse()

	var (
		st      *store.Store
		authMgr *auth.Manager
		syncer  *gitsync.Syncer
	)

	if *createAdmin != "" && *dbPath == "" {
		log.Fatalf("-create-admin requires -db (e.g. -db ./hexkey.db -create-admin admin:secret)")
	}

	if *dbPath != "" {
		var err error
		st, err = store.Open(*dbPath)
		if err != nil {
			log.Fatalf("failed to open database: %v", err)
		}
		defer st.Close()

		if *createAdmin != "" {
			user, pass, ok := strings.Cut(*createAdmin, ":")
			if !ok || strings.TrimSpace(user) == "" || pass == "" {
				log.Fatalf("invalid -create-admin format, expected username:password")
			}
			if err := st.UpsertAdmin(user, pass); err != nil {
				log.Fatalf("failed to create admin %q: %v", user, err)
			}
			log.Printf("Admin user %q ready in %s", strings.TrimSpace(user), *dbPath)
			return
		}

		secret, err := st.GetOrCreateSecret()
		if err != nil {
			log.Fatalf("failed to initialize session secret: %v", err)
		}
		authMgr = auth.NewManager(secret)
		syncer = gitsync.NewSyncer()
	}

	mdRenderer, err := render.NewMarkdownRenderer()
	if err != nil {
		log.Fatalf("failed to initialize renderer: %v", err)
	}

	pdfRenderer, err := render.NewPDFRenderer(mdRenderer)
	if err != nil {
		log.Fatalf("failed to initialize PDF renderer: %v", err)
	}
	defer pdfRenderer.Close()

	if st != nil {
		if b64, err := st.GetSetting("pdf_logo"); err == nil && b64 != "" {
			if raw, err := base64.StdEncoding.DecodeString(b64); err == nil {
				_ = pdfRenderer.SetLogo(raw)
			}
		}
	}

	srv, err := web.NewServer(web.Config{
		ContentDir: *contentDir,
		SiteName:   *siteName,
		Renderer:   mdRenderer,
		PDF:        pdfRenderer,
		Store:      st,
		Auth:       authMgr,
		Syncer:     syncer,
	})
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

	mode := "open (no auth)"
	if st != nil {
		mode = "auth enabled (" + *dbPath + ")"
	}
	log.Printf("Hexkey listening on http://localhost:%d (content: %s, %s)", *port, *contentDir, mode)
	if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server error: %v", err)
	}
}
