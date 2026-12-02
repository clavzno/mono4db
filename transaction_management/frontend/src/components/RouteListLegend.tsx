import { useState } from 'react';
import type { Route } from '../api/routes';
import { groupRouteStops } from '../utils/groupRouteStops';
import RefreshButton from './RefreshButton';
import RoutePagination from './RoutePagination';

type Props = {
    routes: Route[];
    onRefresh: () => void;
    isRefreshing: boolean;
    refreshError: string;
};

const routesPerPage = 10;

export default function RouteListLegend({ routes, onRefresh, isRefreshing, refreshError }: Props) {
    const [page, setPage] = useState(1);
    const pageCount = Math.ceil(routes.length / routesPerPage);
    const currentPage = Math.min(page, Math.max(1, pageCount));
    const start = (currentPage - 1) * routesPerPage;
    const visibleRoutes = routes.slice(start, start + routesPerPage);

    return (
        <div className="rounded-lg border border-slate-300 bg-white p-4">
            <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                <h2 className="text-lg font-semibold text-rail-blue">List of Routes</h2>
                <RefreshButton onRefresh={onRefresh} isRefreshing={isRefreshing} />
            </div>
            <RoutePagination currentPage={currentPage} pageCount={pageCount} onPageChange={setPage} />
            <p className="mb-3 text-sm">Showing routes with missing arrival or departure times.</p>
            {refreshError && <p className="mb-3 text-sm text-red-700">{refreshError}</p>}
            {routes.length === 0 && !isRefreshing && !refreshError && <p className="text-sm">No routes with missing times.</p>}
            <div className="space-y-2">
                {/** <details> is for collapsible info  */}
                {visibleRoutes.map((item) => {
                    const { timedStops, untimedStops } = groupRouteStops(item.stops);

                    return (
                        <details key={item.rdtId} className="rounded-md border border-slate-300 bg-background">
                            <summary className="cursor-pointer px-3 py-2 font-medium">{item.rdtId}</summary>
                            <ol className="divide-y divide-slate-200 px-3 text-sm">
                                {timedStops.map((stop) => (
                                    <li key={stop.stopId} className="space-y-1 py-2">
                                        <p className="font-medium">{stop.stationCode}</p>
                                        <p>Arrival: {stop.arrivalTime?.replace('T', ' ') ?? 'Not set'}</p>
                                        <p>Departure: {stop.departureTime?.replace('T', ' ') ?? 'Not set'}</p>
                                    </li>
                                ))}
                            </ol>
                            {untimedStops.length > 0 && (
                                <div className="border-t border-slate-200 px-3 py-2 text-sm">
                                    <p className="font-medium">Stops with no times set</p>
                                    <ul className="mt-1 list-inside list-disc">
                                        {untimedStops.map((stop) => <li key={stop.stopId}>{stop.stationCode}</li>)}
                                    </ul>
                                </div>
                            )}
                        </details>
                    );
                })}
            </div>
        </div>
    );
}
