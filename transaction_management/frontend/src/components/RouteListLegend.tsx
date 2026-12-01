import { RefreshCw } from 'lucide-react';

type Stop = {
    stopId: number;
    stationCode: string;
    arrivalTime: string | null;
    departureTime: string | null;
};

export type Route = {
    rdtId: number;
    stops: Stop[];
};

type Props = {
    routes: Route[];
    onRefresh: () => void;
    isRefreshing: boolean;
    refreshError: string;
};

export default function RouteListLegend({ routes, onRefresh, isRefreshing, refreshError }: Props) {
    return (
        <div className="rounded-lg border border-slate-300 bg-white p-4">
            <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                <h2 className="text-lg font-semibold text-rail-blue">List of Routes</h2>
                <button
                    type="button"
                    onClick={onRefresh}
                    disabled={isRefreshing}
                    className="flex cursor-pointer items-center gap-2 rounded-md border border-slate-300 px-3 py-2 text-sm font-semibold text-rail-blue hover:bg-background disabled:cursor-not-allowed disabled:opacity-60"
                >
                    <RefreshCw size={16} />
                    {isRefreshing ? 'Refreshing…' : 'Refresh'}
                </button>
            </div>
            {refreshError && <p className="mb-3 text-sm text-red-700">{refreshError}</p>}
            <div className="space-y-2">
                {/** <details> is for collapsible info  */}
                {routes.map((item) => (
                    <details key={item.rdtId} className="rounded-md border border-slate-300 bg-background">
                        <summary className="cursor-pointer px-3 py-2 font-medium">{item.rdtId}</summary>
                        <ol className="divide-y divide-slate-200 px-3 text-sm">
                            {item.stops.map((stop) => (
                                <li key={stop.stopId} className="space-y-1 py-2">
                                    <p className="font-medium">{stop.stationCode}</p>
                                    <p>Arrival: {stop.arrivalTime?.replace('T', ' ') ?? 'Not set'}</p>
                                    <p>Departure: {stop.departureTime?.replace('T', ' ') ?? 'Not set'}</p>
                                </li>
                            ))}
                        </ol>
                    </details>
                ))}
            </div>
        </div>
    );
}
