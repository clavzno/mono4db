import { useEffect, useState } from 'react';
import { fetchRoutes, type Route } from '../api/routes';

import RefreshButton from '../components/RefreshButton';
import RoutePagination from '../components/RoutePagination';
import RouteInformationTable from '../components/RouteInformationTable';
import ExpandedRouteInformation from '../components/ExpandedRouteInformation';

const routesPerPage = 10;

export const RouteInfo = () => {
    const [page, setPage] = useState(1);
    const [search, setSearch] = useState('');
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

    const query = search.trim();
    const matchingRoutes = query ? routes.filter((route) => String(route.rdtId).includes(query)) : routes;
    const pageCount = Math.ceil(matchingRoutes.length / routesPerPage);
    const currentPage = Math.min(page, Math.max(1, pageCount));
    const start = (currentPage - 1) * routesPerPage;
    const routeSummaries = matchingRoutes.slice(start, start + routesPerPage).map((route) => {
        let origin = 'Not set';
        let destination = 'Not set';
        let earliestDeparture = Infinity;
        let latestArrival = -Infinity;

        // use known times to find the endpoint candidates
        for (const stop of route.stops) {
            const departure = Date.parse(stop.departureTime ?? '');
            if (departure < earliestDeparture) {
                earliestDeparture = departure;
                origin = stop.stationCode;
            }

            const arrival = Date.parse(stop.arrivalTime ?? '');
            if (arrival > latestArrival) {
                latestArrival = arrival;
                destination = stop.stationCode;
            }
        }

        return {
            rdtId: route.rdtId,
            stopCount: route.stops.length,
            origin,
            destination,
        };
    });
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
        <section className="mx-auto grid max-w-6xl items-start gap-6 px-4 py-6 sm:px-8 lg:grid-cols-5 xl:max-w-7xl">
            {/** route info (clickable) */}
            <div className="min-w-0 lg:col-span-2">
                <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
                    <h1 className="text-2xl font-bold text-rail-blue">Route Information</h1>
                    <RefreshButton label="Refresh Routes" onRefresh={refreshRoutes} isRefreshing={isRefreshing} />
                </div>
                {refreshError && !selectedStops && <p className="mb-4 text-sm text-red-700">{refreshError}</p>}
                <label className="mb-3 block text-sm font-medium">
                    Search by route ID
                    <input
                        type="search"
                        inputMode="numeric"
                        value={search}
                        onChange={(event) => {
                            setSearch(event.target.value);
                            setPage(1);
                        }}
                        className="mt-1 block w-full rounded-md border border-slate-300 bg-white px-3 py-2 text-sm"
                    />
                </label>
                {routeSummaries.length > 0 ? (
                    <>
                        <p className="mb-4">Click a <strong>route ID</strong> (rdt_id) to view stop information.</p>
                        <RoutePagination currentPage={currentPage} pageCount={pageCount} onPageChange={setPage} />
                        <RouteInformationTable routes={routeSummaries} onSelectRoute={setSelectedRouteId} />
                    </>
                ) : !refreshError && (
                    <p>
                        {isRefreshing ? 'Loading routes…' : query ? 'No matching routes.' : 'No routes found.'}
                    </p>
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