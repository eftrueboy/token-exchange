import { adminFetch } from './client'
import type {
    Overview,
    TimeseriesPoint,
    RequestLog,
    UsageEvent,
    ModelAlias,
    ModelPrice,
    Provider,
} from '../types/admin'

export { adminLogin, adminLogout, checkAdminSession } from './client'

export function fetchOverview() {
    return adminFetch<Overview>('/admin/overview')
}

export function fetchTimeseries(hours = 24) {
    return adminFetch<{ data: TimeseriesPoint[] | null }>(`/admin/timeseries?hours=${hours}`)
}

export function fetchRequests(limit = 20) {
    return adminFetch<{ data: RequestLog[] | null }>(`/admin/requests?limit=${limit}`)
}

export function fetchUsageEvents(limit = 20) {
    return adminFetch<{ data: UsageEvent[] | null }>(`/admin/usage/events?limit=${limit}`)
}

export function fetchModels() {
    return adminFetch<{ aliases: ModelAlias[] | null; prices: ModelPrice[] | null }>('/admin/models')
}

export function fetchProviders() {
    return adminFetch<{ data: Provider[] | null }>('/admin/providers')
}