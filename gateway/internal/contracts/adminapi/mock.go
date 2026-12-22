package adminapi

import (
	"context"
	"errors"
)

type MockRepository struct {
	ListRecentRequestsFunc func(context.Context, int) ([]RequestLogView, error)
	GetOverviewFunc        func(context.Context) (Overview, error)
	GetTimeseriesFunc      func(context.Context, int) ([]TimeseriesPoint, error)
	ListUsageEventsFunc    func(context.Context, int) ([]UsageEventView, error)
	ListModelsFunc         func(context.Context) ([]ModelAliasView, []ModelPriceView, error)
	ListProvidersFunc      func(context.Context) ([]ProviderView, error)
}

func (m *MockRepository) ListRecentRequests(ctx context.Context, limit int) ([]RequestLogView, error) {
	if m.ListRecentRequestsFunc == nil {
		return nil, errors.New("ListRecentRequests is not configured")
	}
	return m.ListRecentRequestsFunc(ctx, limit)
}

func (m *MockRepository) GetOverview(ctx context.Context) (Overview, error) {
	if m.GetOverviewFunc == nil {
		return Overview{}, errors.New("GetOverview is not configured")
	}
	return m.GetOverviewFunc(ctx)
}

func (m *MockRepository) GetTimeseries(ctx context.Context, hours int) ([]TimeseriesPoint, error) {
	if m.GetTimeseriesFunc == nil {
		return nil, errors.New("GetTimeseries is not configured")
	}
	return m.GetTimeseriesFunc(ctx, hours)
}

func (m *MockRepository) ListUsageEvents(ctx context.Context, limit int) ([]UsageEventView, error) {
	if m.ListUsageEventsFunc == nil {
		return nil, errors.New("ListUsageEvents is not configured")
	}
	return m.ListUsageEventsFunc(ctx, limit)
}

func (m *MockRepository) ListModels(ctx context.Context) ([]ModelAliasView, []ModelPriceView, error) {
	if m.ListModelsFunc == nil {
		return nil, nil, errors.New("ListModels is not configured")
	}
	return m.ListModelsFunc(ctx)
}

func (m *MockRepository) ListProviders(ctx context.Context) ([]ProviderView, error) {
	if m.ListProvidersFunc == nil {
		return nil, errors.New("ListProviders is not configured")
	}
	return m.ListProvidersFunc(ctx)
}
