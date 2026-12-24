package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"time"
)

// Shared incompressible 32 KiB chunk reused across browser <-> VPS speedtests (zero heap churn).
var nettestChunk = func() []byte {
	buf := make([]byte, 32*1024)
	var x uint32 = 0x9e3779b9
	for i := range buf {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		buf[i] = byte(x)
	}
	return buf
}()

func (s *Server) handleNettestPing(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"server_time": time.Now().UTC().UnixMilli(),
		"client_ip":   extractClientIP(r),
	})
}

func (s *Server) handleNettestDown(w http.ResponseWriter, r *http.Request) {
	size := int64(3 * 1024 * 1024) // Default 3 MiB
	if raw := r.URL.Query().Get("bytes"); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed > 0 {
			size = parsed
		}
	}
	if size > 8*1024*1024 {
		size = 8 * 1024 * 1024
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)

	rem := size
	for rem > 0 {
		if r.Context().Err() != nil {
			return
		}
		n := int64(len(nettestChunk))
		if n > rem {
			n = rem
		}
		if _, err := w.Write(nettestChunk[:n]); err != nil {
			return
		}
		rem -= n
	}
}

func (s *Server) handleNettestUp(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	n, err := io.Copy(io.Discard, io.LimitReader(r.Body, 4*1024*1024))
	if err != nil && n == 0 {
		writeErr(w, http.StatusBadRequest, "读取上传测速流失败")
		return
	}
	dur := time.Since(start)
	if dur <= 0 {
		dur = time.Millisecond
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bytes_received": n,
		"duration_ms":    dur.Milliseconds(),
		"mbps":           (float64(n) * 8.0) / (dur.Seconds() * 1000.0 * 1000.0),
	})
}

// handleWSProxy forwards Cloudflare CDN / direct WebSocket VLESS connections on :443 (/ws/slot-N)
// directly to the corresponding slot's loopback sing-box VLESS+WS listener (authenticated by VLESS UUID).
func (s *Server) handleWSProxy(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Inbound == nil {
		http.Error(w, "inbound unavailable", http.StatusServiceUnavailable)
		return
	}
	slotID := r.PathValue("id")
	wsPort, ok := s.cfg.Inbound.WSPortForSlot(slotID)
	if !ok {
		http.NotFound(w, r)
		return
	}
	target, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", wsPort))
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	proxy.ErrorHandler = func(rw http.ResponseWriter, req *http.Request, err error) {
		http.Error(rw, "upstream ws unavailable", http.StatusBadGateway)
	}
	proxy.ServeHTTP(w, r)
}
