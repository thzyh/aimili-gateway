package maintenance

import (
	"context"
	"errors"
	"github.com/thzyh/aimili-gateway/internal/adapters/aimili"
)

type recoverySource interface {
	Recovery(context.Context) (aimili.Recovery, error)
	UpdateRecovery(context.Context, aimili.RecoverySettings) (aimili.Recovery, error)
	RetryDedicatedStandby(context.Context, int) error
}

type standbyPromoteSource interface {
	PromoteDedicatedStandby(context.Context, int, bool) (aimili.PromoteStandbyResult, error)
}

type standbySpeedtestSource interface {
	SpeedtestStandby(context.Context, int) (aimili.SpeedtestResult, error)
}

type favoriteSource interface {
	Favorites(context.Context) (aimili.FavoriteList, error)
	SaveFavorite(context.Context, aimili.SaveFavoriteRequest) (aimili.FavoriteNode, error)
	UpdateFavoriteNote(context.Context, string, string) (aimili.FavoriteNode, error)
	DeleteFavorite(context.Context, string) error
}

func recoveryError(err error) error {
	if err == nil {
		return nil
	}
	var adapterError *aimili.AdapterError
	if errors.As(err, &adapterError) {
		switch adapterError.Code {
		case "invalid_request", "invalid_recovery_settings", "recovery_settings_storage_failed", "operation_busy",
			"standby_not_ready", "standby_unhealthy", "standby_promote_failed", "standby_disabled",
			"speedtest_busy", "speedtest_failed", "low_memory", "egress_not_ready", "main_disabled", "slot_not_found",
			"favorites_limit_exceeded", "not_found":
			return &Error{Code: adapterError.Code}
		}
	}
	return &Error{Code: "service_unavailable"}
}

func (s *Service) Recovery(ctx context.Context) (aimili.Recovery, error) {
	source, ok := s.aimili.(recoverySource)
	if !ok {
		return aimili.Recovery{}, &Error{Code: "not_configured"}
	}
	result, err := source.Recovery(ctx)
	return result, recoveryError(err)
}

func (s *Service) UpdateRecovery(ctx context.Context, settings aimili.RecoverySettings) (aimili.Recovery, error) {
	source, ok := s.aimili.(recoverySource)
	if !ok {
		return aimili.Recovery{}, &Error{Code: "not_configured"}
	}
	result, err := source.UpdateRecovery(ctx, settings)
	return result, recoveryError(err)
}

func (s *Service) RetryDedicatedStandby(ctx context.Context, index int) error {
	source, ok := s.aimili.(recoverySource)
	if !ok {
		return &Error{Code: "not_configured"}
	}
	return recoveryError(source.RetryDedicatedStandby(ctx, index))
}

func (s *Service) PromoteDedicatedStandby(ctx context.Context, index int, swap bool) (aimili.PromoteStandbyResult, error) {
	source, ok := s.aimili.(standbyPromoteSource)
	if !ok {
		return aimili.PromoteStandbyResult{}, &Error{Code: "not_configured"}
	}
	result, err := source.PromoteDedicatedStandby(ctx, index, swap)
	return result, recoveryError(err)
}

func (s *Service) SpeedtestDedicatedStandby(ctx context.Context, index int) (aimili.SpeedtestResult, error) {
	source, ok := s.aimili.(standbySpeedtestSource)
	if !ok {
		return aimili.SpeedtestResult{}, &Error{Code: "not_configured"}
	}
	result, err := source.SpeedtestStandby(ctx, index)
	return result, recoveryError(err)
}

func (s *Service) Favorites(ctx context.Context) (aimili.FavoriteList, error) {
	source, ok := s.aimili.(favoriteSource)
	if !ok {
		return aimili.FavoriteList{}, &Error{Code: "not_configured"}
	}
	result, err := source.Favorites(ctx)
	return result, recoveryError(err)
}

func (s *Service) SaveFavorite(ctx context.Context, req aimili.SaveFavoriteRequest) (aimili.FavoriteNode, error) {
	source, ok := s.aimili.(favoriteSource)
	if !ok {
		return aimili.FavoriteNode{}, &Error{Code: "not_configured"}
	}
	result, err := source.SaveFavorite(ctx, req)
	return result, recoveryError(err)
}

func (s *Service) UpdateFavoriteNote(ctx context.Context, id string, note string) (aimili.FavoriteNode, error) {
	source, ok := s.aimili.(favoriteSource)
	if !ok {
		return aimili.FavoriteNode{}, &Error{Code: "not_configured"}
	}
	result, err := source.UpdateFavoriteNote(ctx, id, note)
	return result, recoveryError(err)
}

func (s *Service) DeleteFavorite(ctx context.Context, id string) error {
	source, ok := s.aimili.(favoriteSource)
	if !ok {
		return &Error{Code: "not_configured"}
	}
	return recoveryError(source.DeleteFavorite(ctx, id))
}
