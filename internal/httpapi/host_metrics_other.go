//go:build !linux

package httpapi

import "runtime"

func readHostResourceMetrics() hostResourceMetrics {
	return hostResourceMetrics{
		CPUCount:  runtime.NumCPU(),
		Available: false,
	}
}
