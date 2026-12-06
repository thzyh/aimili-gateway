package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/thzyh/aimili-gateway/internal/adapters"
	"github.com/thzyh/aimili-gateway/internal/buildinfo"
	"github.com/thzyh/aimili-gateway/internal/domain"
	"github.com/thzyh/aimili-gateway/internal/orchestrator"
)

type syncStatusProvider interface {
	SyncStatus() orchestrator.SyncStatus
}

type layerHealth struct {
	Status  string `json:"status"`
	Summary string `json:"summary"`
	Detail  string `json:"detail,omitempty"`
}

type hostResourceMetrics struct {
	MemoryTotalBytes     uint64  `json:"memoryTotalBytes"`
	MemoryAvailableBytes uint64  `json:"memoryAvailableBytes"`
	SwapTotalBytes       uint64  `json:"swapTotalBytes"`
	SwapUsedBytes        uint64  `json:"swapUsedBytes"`
	CPUCount             int     `json:"cpuCount"`
	Load1                float64 `json:"load1"`
	ConntrackCount       int64   `json:"conntrackCount"`
	ConntrackMax         int64   `json:"conntrackMax"`
	FDCount              int     `json:"fdCount"`
	FDLimit              uint64  `json:"fdLimit"`
	DiskTotalBytes       uint64  `json:"diskTotalBytes"`
	DiskFreeBytes        uint64  `json:"diskFreeBytes"`
	Available            bool    `json:"available"`
}

type systemMonitorResponse struct {
	SampledAt   time.Time                   `json:"sampledAt"`
	Version     string                      `json:"version"`
	Layers      map[string]layerHealth      `json:"layers"`
	Exits       monitorExitCounts           `json:"exits"`
	Resources   hostResourceMetrics         `json:"resources"`
	Sync        *orchestrator.SyncStatus    `json:"sync,omitempty"`
	Events      []orchestrator.RuntimeEvent `json:"events"`
}

type monitorExitCounts struct {
	ActiveTotal    int `json:"activeTotal"`
	ActiveReady    int `json:"activeReady"`
	ActiveDegraded int `json:"activeDegraded"`
	StandbyTotal   int `json:"standbyTotal"`
	StandbyReady   int `json:"standbyReady"`
	StandbyManual  int `json:"standbyManual"`
	PoolCandidates int `json:"poolCandidates"`
}

func (s *server) handleSystemMonitor(response http.ResponseWriter, request *http.Request) {
	if _, ok := s.authenticateOrWrite(response, request); !ok {
		return
	}
	now := s.now().UTC()
	ctx, cancel := context.WithTimeout(request.Context(), 6*time.Second)
	defer cancel()

	metrics := readHostResourceMetrics()
	counts := monitorExitCounts{}
	layers := map[string]layerHealth{
		"publicEntrance": {
			Status:  "unverified",
			Summary: "公网入口未验证",
			Detail:  "服务端内部链路正常不代表客户端公网直连可达；需由独立外部客户端或外部观测点验证。",
		},
		"proxyService": {
			Status:  "unknown",
			Summary: "未检测",
		},
		"vpnTunnel": {
			Status:  "unknown",
			Summary: "未检测",
		},
		"realEgress": {
			Status:  "unknown",
			Summary: "未检测",
		},
	}

	if s.xuiProbe != nil {
		probe := s.xuiProbe.Probe(ctx)
		switch probe.Health {
		case adapters.HealthHealthy:
			layers["proxyService"] = layerHealth{Status: "healthy", Summary: "3x-ui / Xray 正常", Detail: probe.Version}
		case adapters.HealthDegraded:
			layers["proxyService"] = layerHealth{Status: "degraded", Summary: "代理服务降级", Detail: probe.ErrorCode}
		default:
			layers["proxyService"] = layerHealth{Status: "unavailable", Summary: "代理服务不可用", Detail: probe.ErrorCode}
		}
	}

	if s.proxyManager != nil {
		if groups, err := s.proxyManager.Pool(ctx); err == nil {
			for _, group := range groups {
				if group.EgressSource == domain.EgressSourceMain || (group.Status != domain.ProxyGroupStandby && group.AimiliSlot >= 0) {
					counts.ActiveTotal++
					if group.Status == domain.ProxyGroupReady {
						counts.ActiveReady++
					} else {
						counts.ActiveDegraded++
					}
				} else if group.Status == domain.ProxyGroupStandby {
					counts.PoolCandidates++
				}
			}
			if counts.ActiveTotal > 0 {
				if counts.ActiveDegraded == 0 {
					layers["vpnTunnel"] = layerHealth{Status: "healthy", Summary: "全部运行隧道在线"}
					layers["realEgress"] = layerHealth{Status: "healthy", Summary: "全部活动出口实测通过"}
				} else if counts.ActiveReady > 0 {
					layers["vpnTunnel"] = layerHealth{Status: "degraded", Summary: "部分出口异常或恢复中"}
					layers["realEgress"] = layerHealth{Status: "degraded", Summary: "部分真实出口未就绪"}
				} else {
					layers["vpnTunnel"] = layerHealth{Status: "unavailable", Summary: "运行隧道不可用"}
					layers["realEgress"] = layerHealth{Status: "unavailable", Summary: "无可用真实出口"}
				}
			}
		}
	}

	if standbySvc, ok := s.maintenance.(DedicatedStandbyService); ok {
		if standbys, err := standbySvc.DedicatedStandbys(ctx); err == nil {
			for _, sb := range standbys {
				if sb.Status == "disabled" {
					continue
				}
				counts.StandbyTotal++
				if sb.Status == "ready" && sb.EgressOK {
					counts.StandbyReady++
				} else if sb.Status == "waiting_manual" {
					counts.StandbyManual++
				}
			}
		}
	}

	if capSvc, ok := s.maintenance.(CapacityService); ok {
		if capSummary, err := capSvc.Capacity(ctx); err == nil {
			if metrics.MemoryTotalBytes == 0 && capSummary.Limits.MemoryTotalBytes > 0 {
				metrics.MemoryTotalBytes = uint64(capSummary.Limits.MemoryTotalBytes)
				metrics.MemoryAvailableBytes = uint64(capSummary.Limits.MemoryAvailableBytes)
				metrics.CPUCount = capSummary.Limits.CPUCount
				metrics.Load1 = capSummary.Limits.Load1
				metrics.Available = true
			}
		}
	}

	var syncSnap *orchestrator.SyncStatus
	events := []orchestrator.RuntimeEvent{}
	if sp, ok := s.proxyManager.(syncStatusProvider); ok {
		snap := sp.SyncStatus()
		syncSnap = &snap
		if len(snap.RecentEvents) > 0 {
			events = snap.RecentEvents
		}
	}

	writeJSON(response, http.StatusOK, systemMonitorResponse{
		SampledAt: now,
		Version:   buildinfo.Current().Version,
		Layers:    layers,
		Exits:     counts,
		Resources: metrics,
		Sync:      syncSnap,
		Events:    events,
	})
}
