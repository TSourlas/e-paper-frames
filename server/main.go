// frames: the control server for the e-ink frames.
//
//	frames serve                     run the server (frames.service)
//	frames render-worker             run the HTML renderer (frames-render.service)
//	frames add-frame <id> <name>     add a frame (or give it a new token); prints the token once
//	frames backup                    back up now
//
// Settings come from the environment (/etc/frames/frames.env under systemd).
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"
)

type Config struct {
	Data          string   // FRAMES_DATA
	PublicAddr    string   // FRAMES_PUBLIC_ADDR: frame API, reached only through the tunnel
	AdminAddrs    []string // FRAMES_ADMIN_ADDRS: comma separated (localhost and the Tailscale IP)
	PublicURL     string   // FRAMES_PUBLIC_URL
	AdminPassword string   // FRAMES_ADMIN_PASSWORD
	SessionKey    string   // FRAMES_SESSION_KEY
	RenderURL     string   // FRAMES_RENDER_URL
	RenderAddr    string   // FRAMES_RENDER_ADDR (worker side)
	Chromium      string   // FRAMES_CHROMIUM
	TZ            string   // FRAMES_TZ
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func loadConfig() Config {
	return Config{
		Data:          env("FRAMES_DATA", "/var/lib/frames"),
		PublicAddr:    env("FRAMES_PUBLIC_ADDR", "127.0.0.1:8470"),
		AdminAddrs:    strings.Split(env("FRAMES_ADMIN_ADDRS", "127.0.0.1:8471"), ","),
		PublicURL:     strings.TrimRight(env("FRAMES_PUBLIC_URL", ""), "/"),
		AdminPassword: os.Getenv("FRAMES_ADMIN_PASSWORD"),
		SessionKey:    os.Getenv("FRAMES_SESSION_KEY"),
		RenderURL:     env("FRAMES_RENDER_URL", "http://127.0.0.1:8472"),
		RenderAddr:    env("FRAMES_RENDER_ADDR", "127.0.0.1:8472"),
		Chromium:      env("FRAMES_CHROMIUM", "/usr/bin/chromium"),
		TZ:            env("FRAMES_TZ", "Europe/Athens"),
	}
}

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil))) // journald keeps it
	cfg := loadConfig()
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(cfg)
	case "render-worker":
		err = runWorker(cfg.RenderAddr, cfg.Chromium)
	case "add-frame":
		err = addFrame(cfg, os.Args[2:])
	case "backup":
		err = backupNow(cfg)
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "frames:", err)
		os.Exit(1)
	}
}

func openAll(cfg Config) (*DB, *Renderer, *Server, error) {
	if err := os.MkdirAll(cfg.Data, 0o750); err != nil {
		return nil, nil, nil, err
	}
	db, err := OpenDB(filepath.Join(cfg.Data, "frames.db"))
	if err != nil {
		return nil, nil, nil, err
	}
	r := NewRenderer(db, cfg.Data, cfg.RenderURL)
	s, err := NewServer(db, r, cfg)
	return db, r, s, err
}

func serve(cfg Config) error {
	if cfg.PublicURL == "" {
		return errors.New("set FRAMES_PUBLIC_URL (the https address the frames reach, e.g. https://frames.example.com)")
	}
	if len(cfg.SessionKey) < 32 || cfg.AdminPassword == "" {
		return fmt.Errorf("FRAMES_SESSION_KEY (32+ chars) and FRAMES_ADMIN_PASSWORD must be set")
	}
	// soft memory ceiling for the Go heap (the unit's MemoryMax is not enforced on Pi OS)
	debug.SetMemoryLimit(180 << 20)
	_, _, s, err := openAll(cfg)
	if err != nil {
		return err
	}
	go s.flushLoop()
	go s.backupLoop()
	go s.alertLoop()
	if s.mail.Enabled() {
		slog.Info("email on", "smtp", s.mail.Host, "from", s.mail.From, "admin", s.mail.Admin)
	} else {
		slog.Info("email off: no FRAMES_SMTP_HOST; notifications are logged and listed only")
	}

	pub := &http.Server{Addr: cfg.PublicAddr, Handler: s.PublicHandler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 15 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 8 << 10}
	go func() {
		slog.Info("frame API listening", "addr", cfg.PublicAddr, "public_url", cfg.PublicURL)
		if err := pub.ListenAndServe(); err != nil {
			slog.Error("frame API stopped", "err", err)
			os.Exit(1)
		}
	}()
	admin := s.AdminHandler()
	for _, a := range cfg.AdminAddrs {
		go listenRetry(strings.TrimSpace(a), admin)
	}
	select {}
}

// listenRetry keeps trying to bind: the Tailscale address only exists once tailscaled is up.
func listenRetry(addr string, h http.Handler) {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 2 * time.Minute,
		WriteTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	for wait := time.Second; ; {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			slog.Warn("admin listen", "addr", addr, "err", err, "retry_s", int(wait.Seconds()))
			time.Sleep(wait)
			if wait < time.Minute {
				wait *= 2
			}
			continue
		}
		slog.Info("admin listening", "addr", addr)
		err = srv.Serve(ln)
		slog.Error("admin listener stopped", "addr", addr, "err", err)
		time.Sleep(5 * time.Second)
	}
}

func addFrame(cfg Config, args []string) error {
	if len(args) != 2 || !reFrame.MatchString(args[0]) {
		return fmt.Errorf("usage: frames add-frame <id: a-z 0-9 _ -> <name>")
	}
	db, err := OpenDB(filepath.Join(cfg.Data, "frames.db"))
	if err != nil {
		return err
	}
	b := make([]byte, 32)
	rand.Read(b)
	tok := base64.RawURLEncoding.EncodeToString(b)
	if err := db.UpsertFrame(args[0], args[1], tok); err != nil {
		return err
	}
	fmt.Printf("frame %s (%s) token: %s\n", args[0], args[1], tok)
	fmt.Println("This is shown once. Put it on the frame with: provision <id> <token> <server url>")
	return nil
}

func backupNow(cfg Config) error {
	_, _, s, err := openAll(cfg)
	if err != nil {
		return err
	}
	return s.Backup()
}

var _ = context.Background
