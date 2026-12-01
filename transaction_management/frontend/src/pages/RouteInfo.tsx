import { useEffect, useState } from 'react';
import { fetchRoutes, type Route } from '../api/routes';

import RefreshButton from '../components/RefreshButton';
import RouteInformationTable from '../components/RouteInformationTable';
import ExpandedRouteInformation from '../components/ExpandedRouteInformation';

export const RouteInfo = () => {
    const [selectedRouteId, setSelectedRouteId] = useState<number | null>(null);
    {/** related to the refresh button */}
    const [routes, setRoutes] = useState<Route[]>([]);
    const [isRefreshing, setIsRefreshing] = useState(true);
    const [refreshError, setRefreshError] = useState('');

    useEffect(() => {
        const controller = new AbortController();

        async function loadRoutes() {
            try {
                const data = await fetchRoutes(controller.signal);
                if (!controller.signal.aborted) setRoutes(data);
            } catch (error) {
                if (!controller.signal.aborted) {
                    setRefreshError(error instanceof Error ? error.message : 'Could not load routes. Try again.');
                }
            } finally {
                if (!controller.signal.aborted) setIsRefreshing(false);
            }
        }

        void loadRoutes();
        return () => controller.abort();
    }, []);

    const routeSummaries = routes.map((route) => ({
        rdtId: route.rdtId,
        stopCount: route.stops.length,
        origin: route.stops[0]?.stationCode ?? 'Not set',
        destination: route.stops.at(-1)?.stationCode ?? 'Not set',
    }));
    const selectedStops = routes.find((route) => route.rdtId === selectedRouteId)?.stops;

    async function refreshRoutes() {
        if (isRefreshing) return;

        setIsRefreshing(true);
        setRefreshError('');

        try {
            const updatedRoutes = await fetchRoutes();
            setRoutes(updatedRoutes);
            setSelectedRouteId((id) => updatedRoutes.some((route) => route.rdtId === id) ? id : null);
        } catch (error) {
            setRefreshError(error instanceof Error ? error.message : 'Could not refresh routes. Try again.');
        } finally {
            setIsRefreshing(false);
        }
    }
    {/** END related to the refresh button */}

    return (
        <section className="mx-auto grid max-w-6xl items-start gap-6 px-4 py-6 sm:px-8 lg:grid-cols-2">
            {/** route info (clickable) */}
            <div className="min-w-0">
                <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
                    <h1 className="text-2xl font-bold text-rail-blue">Route Information</h1>
                    {!selectedStops && <RefreshButton onRefresh={refreshRoutes} isRefreshing={isRefreshing} />}
                </div>
                {refreshError && !selectedStops && <p className="mb-4 text-sm text-red-700">{refreshError}</p>}
                {routeSummaries.length > 0 ? (
                    <>
                        <p className="mb-4">Click a <strong>route ID</strong> (rdt_id) to view stop information.</p>
                        <RouteInformationTable routes={routeSummaries} onSelectRoute={setSelectedRouteId} />
                    </>
                ) : !refreshError && (
                    <p>{isRefreshing ? 'Loading routes…' : 'No routes found.'}</p>
                )}
            </div>

            {/** expanded route info, should appear when a route is clicked. */}
            {selectedRouteId !== null && selectedStops && (
                <ExpandedRouteInformation
                    rdtId={selectedRouteId}
                    stops={selectedStops}
                    onRefresh={refreshRoutes}
                    isRefreshing={isRefreshing}
                    refreshError={refreshError}
                />
            )}
        </section>
    );
};