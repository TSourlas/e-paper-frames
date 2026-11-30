package main

// The HTML render worker: a separate process and systemd unit (frames-render.service) with
// its own memory limit, so Chromium can never push the main server or the rest of the Pi
// out of memory. One render at a time; each Chromium run is killed after at most 30 s.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const renderTimeout = 30 * time.Second

// Raspberry Pi OS boots with cgroup_disable=memory, so the unit's MemoryMax is not enforced.
// The worker therefore watches Chromium's memory itself and kills it above this.
const renderMemLimitMB = 900

func runWorker(addr, chromium string) error {
	var mu sync.Mutex // one Chromium at a time
	mux := http.NewServeMux()
	mux.HandleFunc("POST /render", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ HTML, URL string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req); err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		target := ""
		dir, err := os.MkdirTemp("", "render-")
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer os.RemoveAll(dir)
		switch {
		case req.URL != "":
			u, err := url.Parse(req.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
				http.Error(w, "only http and https URLs", 400)
				return
			}
			target = u.String()
		case req.HTML != "":
			page := filepath.Join(dir, "page.html")
			if err := os.WriteFile(page, []byte(req.HTML), 0o600); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			target = "file://" + page
		default:
			http.Error(w, "need html or url", 400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		t0 := time.Now()
		shot, peak, err := screenshot(chromium, dir, target)
		slog.Info("render", "target", logTarget(target), "ms", time.Since(t0).Milliseconds(), "peak_mb", peak, "err", errStr(err))
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("X-Peak-MB", strconv.Itoa(peak))
		w.Write(shot)
	})
	slog.Info("render worker listening", "addr", addr)
	return (&http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}).ListenAndServe()
}

func screenshot(chromium, dir, target string) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), renderTimeout)
	defer cancel()
	out := filepath.Join(dir, "shot.png")
	cmd := exec.CommandContext(ctx, chromium,
		"--headless=new", "--no-sandbox", // the systemd unit is the sandbox (see deploy/frames-render.service)
		"--disable-gpu", "--disable-dev-shm-usage", "--disable-extensions", "--no-first-run",
		"--disable-background-networking", "--disable-sync", "--mute-audio", "--hide-scrollbars",
		"--force-device-scale-factor=1", "--window-size=800,480",
		"--user-data-dir="+filepath.Join(dir, "profile"),
		"--virtual-time-budget=8000", // let scripts and fonts settle
		"--timeout=15000",            // ...but take the screenshot after 15 s even if the page is still busy
		"--screenshot="+out, target)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	var msg strings.Builder
	cmd.Stdout, cmd.Stderr = &msg, &msg
	if err := cmd.Start(); err != nil {
		return nil, 0, err
	}
	pgid := cmd.Process.Pid
	// memory watchdog: sum the resident memory of the whole process group
	peak, overLimit := 0, false
	stop := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		t := time.NewTicker(200 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				mb := groupRSSMB(pgid)
				if mb > peak {
					peak = mb
				}
				if mb > renderMemLimitMB {
					overLimit = true
					syscall.Kill(-pgid, syscall.SIGKILL)
					return
				}
			}
		}
	}()
	err := cmd.Wait()
	close(stop)
	<-watched
	// Chromium leaves helper processes behind sometimes: kill the whole group either way.
	syscall.Kill(-pgid, syscall.SIGKILL)
	if overLimit {
		return nil, peak, fmt.Errorf("killed: over %d MB", renderMemLimitMB)
	}
	if ctx.Err() == context.DeadlineExceeded {
		return nil, peak, fmt.Errorf("timed out after %s", renderTimeout)
	}
	data, rerr := os.ReadFile(out)
	if rerr != nil {
		if err == nil {
			err = rerr
		}
		return nil, peak, fmt.Errorf("chromium: %v: %s", err, lastLine(msg.String()))
	}
	return data, peak, nil
}

// groupRSSMB adds up the proportional memory (PSS: shared pages split between the processes
// that share them, so Chromium's shared libraries count once) of a process group.
func groupRSSMB(pgid int) int {
	entries, _ := os.ReadDir("/proc")
	var kb int64
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		// fields after the ")" that ends the command name: state ppid pgrp ...
		i := strings.LastIndexByte(string(stat), ')')
		f := strings.Fields(string(stat[i+1:]))
		if len(f) < 3 || f[2] != strconv.Itoa(pgid) {
			continue
		}
		roll, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "smaps_rollup"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(roll), "\n") {
			if strings.HasPrefix(line, "Pss:") {
				if f := strings.Fields(line); len(f) >= 2 {
					n, _ := strconv.ParseInt(f[1], 10, 64)
					kb += n
				}
				break
			}
		}
	}
	return int(kb >> 10)
}

func logTarget(t string) string {
	if strings.HasPrefix(t, "file://") {
		return "(raw html)"
	}
	return t
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
