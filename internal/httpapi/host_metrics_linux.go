//go:build linux

package httpapi

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

func readHostResourceMetrics() hostResourceMetrics {
	m := hostResourceMetrics{CPUCount: runtime.NumCPU()}
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		var swapFree uint64
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			val, parseErr := strconv.ParseUint(fields[1], 10, 64)
			if parseErr != nil {
				continue
			}
			switch fields[0] {
			case "MemTotal:":
				m.MemoryTotalBytes = val * 1024
			case "MemAvailable:":
				m.MemoryAvailableBytes = val * 1024
			case "SwapTotal:":
				m.SwapTotalBytes = val * 1024
			case "SwapFree:":
				swapFree = val * 1024
			}
		}
		if m.SwapTotalBytes >= swapFree {
			m.SwapUsedBytes = m.SwapTotalBytes - swapFree
		}
		if m.MemoryTotalBytes > 0 {
			m.Available = true
		}
	}
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		if fields := strings.Fields(string(data)); len(fields) > 0 {
			if load1, parseErr := strconv.ParseFloat(fields[0], 64); parseErr == nil {
				m.Load1 = load1
			}
		}
	}
	if data, err := os.ReadFile("/proc/sys/net/netfilter/nf_conntrack_count"); err == nil {
		if v, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil {
			m.ConntrackCount = v
		}
	}
	if data, err := os.ReadFile("/proc/sys/net/netfilter/nf_conntrack_max"); err == nil {
		if v, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil {
			m.ConntrackMax = v
		}
	}
	if entries, err := os.ReadDir("/proc/self/fd"); err == nil {
		m.FDCount = len(entries)
	}
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl); err == nil {
		m.FDLimit = rl.Cur
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err == nil && st.Bsize > 0 {
		m.DiskTotalBytes = st.Blocks * uint64(st.Bsize)
		m.DiskFreeBytes = st.Bavail * uint64(st.Bsize)
	}
	return m
}
