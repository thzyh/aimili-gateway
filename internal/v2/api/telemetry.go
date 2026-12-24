package api

import (
	"bufio"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// HostTelemetry exposes real Linux VPS and gateway process resource metrics for the UI header & monitor.
type HostTelemetry struct {
	Available       bool    `json:"available"`
	MemTotalMiB     float64 `json:"mem_total_mib"`
	MemAvailableMiB float64 `json:"mem_available_mib"`
	MemUsedMiB      float64 `json:"mem_used_mib"`
	SwapTotalMiB    float64 `json:"swap_total_mib"`
	SwapUsedMiB     float64 `json:"swap_used_mib"`
	ProcessRSSMiB   float64 `json:"process_rss_mib"`
	ProcessSwapMiB  float64 `json:"process_swap_mib"`
	HeapInuseMiB    float64 `json:"heap_inuse_mib"`
	Goroutines      int     `json:"goroutines"`
	Load1           float64 `json:"load1"`
	UptimeSeconds   int64   `json:"uptime_seconds"`
}

// ReadHostTelemetry collects real Linux /proc telemetry without fabricating values on non-Linux hosts.
func ReadHostTelemetry(startedAt time.Time) HostTelemetry {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	t := HostTelemetry{
		HeapInuseMiB:  float64(ms.HeapInuse) / (1024 * 1024),
		Goroutines:    runtime.NumGoroutine(),
		UptimeSeconds: int64(time.Since(startedAt).Seconds()),
	}
	if runtime.GOOS != "linux" {
		return t
	}
	t.Available = true

	if f, err := os.Open("/proc/meminfo"); err == nil {
		sc := bufio.NewScanner(f)
		var memTotal, memAvail, swapTotal, swapFree float64
		for sc.Scan() {
			line := sc.Text()
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			val, _ := strconv.ParseFloat(fields[1], 64)
			switch {
			case strings.HasPrefix(line, "MemTotal:"):
				memTotal = val / 1024.0
			case strings.HasPrefix(line, "MemAvailable:"):
				memAvail = val / 1024.0
			case strings.HasPrefix(line, "SwapTotal:"):
				swapTotal = val / 1024.0
			case strings.HasPrefix(line, "SwapFree:"):
				swapFree = val / 1024.0
			}
		}
		_ = f.Close()
		t.MemTotalMiB = memTotal
		t.MemAvailableMiB = memAvail
		if memTotal >= memAvail {
			t.MemUsedMiB = memTotal - memAvail
		}
		t.SwapTotalMiB = swapTotal
		if swapTotal >= swapFree {
			t.SwapUsedMiB = swapTotal - swapFree
		}
	}

	if f, err := os.Open("/proc/self/status"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := sc.Text()
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			val, _ := strconv.ParseFloat(fields[1], 64)
			if strings.HasPrefix(line, "VmRSS:") {
				t.ProcessRSSMiB = val / 1024.0
			} else if strings.HasPrefix(line, "VmSwap:") {
				t.ProcessSwapMiB = val / 1024.0
			}
		}
		_ = f.Close()
	}

	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(b))
		if len(fields) >= 1 {
			t.Load1, _ = strconv.ParseFloat(fields[0], 64)
		}
	}
	return t
}
