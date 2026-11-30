package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const keepBackups = 14

// backupLoop runs a backup every night at 03:30 local time.
func (s *Server) backupLoop() {
	for {
		now := s.now()
		next := time.Date(now.Year(), now.Month(), now.Day(), 3, 30, 0, 0, s.loc)
		if !next.After(now) {
			next = next.Add(24 * time.Hour)
		}
		time.Sleep(time.Until(next))
		if err := s.Backup(); err != nil {
			slog.Error("backup failed", "err", err)
		}
	}
}

// Backup writes backups/<date>/frames.db (a consistent SQLite copy) and hard-links the
// originals beside it (no extra space for photos that did not change), then keeps 14 days.
func (s *Server) Backup() error {
	t0 := time.Now()
	day := s.now().Format("2006-01-02")
	dir := filepath.Join(s.cfg.Data, "backups", day)
	os.RemoveAll(dir)
	if err := os.MkdirAll(filepath.Join(dir, "originals"), 0o750); err != nil {
		return err
	}
	dbCopy := filepath.Join(dir, "frames.db")
	if _, err := s.db.Exec(`VACUUM INTO ?`, dbCopy); err != nil {
		return fmt.Errorf("vacuum into: %w", err)
	}
	src := filepath.Join(s.cfg.Data, "originals")
	entries, _ := os.ReadDir(src)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if err := os.Link(filepath.Join(src, e.Name()), filepath.Join(dir, "originals", e.Name())); err != nil {
			return fmt.Errorf("link %s: %w", e.Name(), err)
		}
	}
	// prune: keep the newest 14 dated folders
	all, _ := os.ReadDir(filepath.Join(s.cfg.Data, "backups"))
	var days []string
	for _, e := range all {
		if e.IsDir() && len(e.Name()) == 10 && strings.Count(e.Name(), "-") == 2 {
			days = append(days, e.Name())
		}
	}
	sort.Strings(days)
	for len(days) > keepBackups {
		os.RemoveAll(filepath.Join(s.cfg.Data, "backups", days[0]))
		slog.Info("backup pruned", "day", days[0])
		days = days[1:]
	}
	slog.Info("backup done", "dir", dir, "originals", len(entries), "ms", time.Since(t0).Milliseconds())
	return nil
}
