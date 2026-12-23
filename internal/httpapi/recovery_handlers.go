package httpapi

import (
	"context"
	"github.com/thzyh/aimili-gateway/internal/adapters/aimili"
	"net/http"
	"regexp"
	"strconv"
)

var favoriteIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)

type StandbyPromoteService interface {
	PromoteDedicatedStandby(context.Context, int, bool) (aimili.PromoteStandbyResult, error)
}

type StandbySpeedtestService interface {
	SpeedtestDedicatedStandby(context.Context, int) (aimili.SpeedtestResult, error)
}

type proxySpeedtester interface {
	Speedtest(context.Context, string) (aimili.SpeedtestResult, error)
}

type FavoriteService interface {
	Favorites(context.Context) (aimili.FavoriteList, error)
	SaveFavorite(context.Context, aimili.SaveFavoriteRequest) (aimili.FavoriteNode, error)
	UpdateFavoriteNote(context.Context, string, string) (aimili.FavoriteNode, error)
	DeleteFavorite(context.Context, string) error
}

type runtimeSyncer interface {
	SyncRuntimeOnce(context.Context) bool
}

type RecoveryService interface {
	Recovery(context.Context) (aimili.Recovery, error)
	UpdateRecovery(context.Context, aimili.RecoverySettings) (aimili.Recovery, error)
	RetryDedicatedStandby(context.Context, int) error
}

func (s *server) handleRecovery(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if _, ok := s.authenticateOrWrite(w, r); !ok {
			return
		}
	} else if _, ok := s.authorizeSessionMutation(w, r); !ok {
		return
	}
	service, ok := s.maintenance.(RecoveryService)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "not_configured")
		return
	}
	if r.Method == http.MethodGet {
		result, err := service.Recovery(r.Context())
		writeMaintenanceResult(w, result, err)
		return
	}
	var input struct {
		Settings *aimili.RecoverySettings `json:"settings"`
	}
	if decodeJSON(r, &input) != nil || input.Settings == nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	result, err := service.UpdateRecovery(r.Context(), *input.Settings)
	writeMaintenanceResult(w, result, err)
}

func (s *server) handleRetryDedicatedStandby(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authorizeSessionMutation(w, r); !ok {
		return
	}
	service, ok := s.maintenance.(RecoveryService)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "not_configured")
		return
	}
	index, err := strconv.Atoi(r.PathValue("index"))
	var input struct{}
	if err != nil || index < 0 || index > 64 || decodeJSON(r, &input) != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	writeMaintenanceResult(w, struct{}{}, service.RetryDedicatedStandby(r.Context(), index))
}

func (s *server) handlePromoteDedicatedStandby(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authorizeSessionMutation(w, r); !ok {
		return
	}
	service, ok := s.maintenance.(StandbyPromoteService)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "not_configured")
		return
	}
	index, err := strconv.Atoi(r.PathValue("index"))
	var input struct {
		Swap bool `json:"swap"`
	}
	if err != nil || index < 0 || index > 64 || decodeJSON(r, &input) != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	result, promoteErr := service.PromoteDedicatedStandby(r.Context(), index, input.Swap)
	if promoteErr != nil {
		writeMaintenanceResult(w, result, promoteErr)
		return
	}
	if syncer, ok := s.proxyManager.(runtimeSyncer); ok {
		_ = syncer.SyncRuntimeOnce(r.Context())
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *server) handleSpeedtestDedicatedStandby(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authorizeSessionMutation(w, r); !ok {
		return
	}
	service, ok := s.maintenance.(StandbySpeedtestService)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "not_configured")
		return
	}
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || index < 0 || index > 64 {
		writeAPIError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	result, testErr := service.SpeedtestDedicatedStandby(r.Context(), index)
	writeMaintenanceResult(w, result, testErr)
}

func (s *server) handleFavorites(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if _, ok := s.authenticateOrWrite(w, r); !ok {
			return
		}
	} else if _, ok := s.authorizeSessionMutation(w, r); !ok {
		return
	}
	service, ok := s.maintenance.(FavoriteService)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "not_configured")
		return
	}
	if r.Method == http.MethodGet {
		result, err := service.Favorites(r.Context())
		writeMaintenanceResult(w, result, err)
		return
	}
	var input aimili.SaveFavoriteRequest
	if decodeJSON(r, &input) != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	result, err := service.SaveFavorite(r.Context(), input)
	if err != nil {
		writeMaintenanceResult(w, result, err)
		return
	}
	writeJSON(w, http.StatusCreated, result)
}

func (s *server) handleFavoriteByID(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authorizeSessionMutation(w, r); !ok {
		return
	}
	service, ok := s.maintenance.(FavoriteService)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "not_configured")
		return
	}
	id := r.PathValue("id")
	if !favoriteIDPattern.MatchString(id) {
		writeAPIError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if r.Method == http.MethodDelete {
		if err := service.DeleteFavorite(r.Context(), id); err != nil {
			writeMaintenanceResult(w, struct{}{}, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var input struct {
		Note *string `json:"note"`
	}
	if decodeJSON(r, &input) != nil || input.Note == nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	result, err := service.UpdateFavoriteNote(r.Context(), id, *input.Note)
	writeMaintenanceResult(w, result, err)
}
