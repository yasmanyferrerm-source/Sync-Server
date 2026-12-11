package main

// ---------------------------------------------------------------------------
// Security helpers (security review, December 2026).
//
//   - hostIsLocal: the browser's address bar says localhost, so a web page on
//     another site can't reach the owner tools through DNS rebinding.
//   - codeGuard: wrong pairing codes are counted per caller; after too many the
//     caller is locked out for a while, so the 6-digit code can't be guessed.
//   - unsafeID / validLogo: synced values that end up inside the app's HTML.
//   - blockedUpload: file types Windows would run when someone opens them.
//   - pageHeaders: keep the dashboard out of other sites' frames.
// ---------------------------------------------------------------------------

import (
	"net"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

// hostIsLocal: the request names this PC as localhost (not some other site's name
// that was made to point at 127.0.0.1).
func hostIsLocal(r *http.Request) bool {
	h := r.Host
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	h = strings.ToLower(strings.Trim(h, "[]"))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// ---------------------------------------------------------------- pairing code guessing
const (
	codeFailWindow = 15 * time.Minute
	codeFailPerIP  = 20  // wrong codes from one caller before it is locked out
	codeFailAll    = 300 // wrong codes from everyone before the tunnel is locked out
)

type codeGuard struct {
	mu    sync.Mutex
	fails map[string][]time.Time
	all   []time.Time
	now   func() time.Time
}

var guard = newCodeGuard()

func newCodeGuard() *codeGuard {
	return &codeGuard{fails: map[string][]time.Time{}, now: time.Now}
}

func recent(ts []time.Time, cut time.Time) []time.Time {
	i := 0
	for i < len(ts) && ts[i].Before(cut) {
		i++
	}
	return ts[i:]
}

// locked: this caller may not try a pairing code right now.
func (g *codeGuard) locked(r *http.Request) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	cut := g.now().Add(-codeFailWindow)
	ip := clientIP(r)
	g.fails[ip] = recent(g.fails[ip], cut)
	if len(g.fails[ip]) >= codeFailPerIP {
		return true
	}
	g.all = recent(g.all, cut)
	// Many callers guessing at once: stop taking codes from the internet for a while.
	// Devices on the warehouse network keep working.
	return len(g.all) >= codeFailAll && proxied(r)
}

func (g *codeGuard) fail(r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	ip := clientIP(r)
	g.fails[ip] = append(g.fails[ip], now)
	g.all = append(g.all, now)
	if len(g.fails) > 10000 { // keep memory bounded
		cut := now.Add(-codeFailWindow)
		for k, v := range g.fails {
			if len(recent(v, cut)) == 0 {
				delete(g.fails, k)
			}
		}
	}
}

// ---------------------------------------------------------------- synced values
// Record ids are document numbers ("SH-000123"), plain numbers or a typed PO number.
// < > and " are never part of one and are what turn a value into page markup, so a
// record carrying them is refused. An apostrophe (a PO typed as "O'Neil 44") is kept.
func unsafeID(v any) bool {
	s, ok := v.(string)
	return ok && strings.ContainsAny(s, "<>\"")
}

var logoRx = regexp.MustCompile(`^data:image/(png|jpeg|jpg|gif|webp);base64,[A-Za-z0-9+/=\s]+$`)

// validLogo: the company logo is an image stored inside the data (or empty).
func validLogo(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && (s == "" || logoRx.MatchString(s))
}

// ---------------------------------------------------------------- attachments
var blockedExt = map[string]bool{
	".exe": true, ".bat": true, ".cmd": true, ".com": true, ".scr": true, ".pif": true,
	".msi": true, ".msp": true, ".ps1": true, ".psm1": true, ".vbs": true, ".vbe": true,
	".js": true, ".jse": true, ".wsf": true, ".wsh": true, ".hta": true, ".lnk": true,
	".url": true, ".reg": true, ".cpl": true, ".dll": true, ".jar": true, ".scf": true,
	".inf": true, ".appx": true, ".msix": true, ".appref-ms": true, ".html": true,
	".htm": true, ".xhtml": true, ".svg": true, ".mht": true, ".mhtml": true,
}

// blockedUpload: a file type that runs a program or a script when it is opened.
func blockedUpload(rel string) bool {
	return blockedExt[strings.ToLower(path.Ext(strings.TrimRight(rel, ". ")))]
}

// ---------------------------------------------------------------- pages
func pageHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// sanitizePush drops values from a push that could run code on the other devices:
// records whose id carries HTML characters, and a company logo that isn't an image.
func sanitizePush(req *pushReq) {
	for coll, ch := range req.Changes {
		kept := ch.Up[:0]
		for _, rec := range ch.Up {
			if unsafeID(rec["id"]) {
				continue
			}
			kept = append(kept, rec)
		}
		ch.Up = kept
		req.Changes[coll] = ch
	}
	if v, ok := req.Settings["logo"]; ok && !validLogo(v) {
		delete(req.Settings, "logo")
	}
}
