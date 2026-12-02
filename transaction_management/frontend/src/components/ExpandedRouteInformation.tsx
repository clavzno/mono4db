import type { RouteStop } from '../api/routes';
import RefreshButton from './RefreshButton';
import RouteStopVisualization from './RouteStopVisualization';

type Props = {
    rdtId: number;
    stops: RouteStop[];
    onRefresh: () => void;
    isRefreshing: boolean;
    refreshError: string;
};

export default function ExpandedRouteInformation({ rdtId, stops, onRefresh, isRefreshing, refreshError }: Props) {
    return (
        <section className="mt-6 min-w-0 max-w-xl rounded-lg border border-slate-300 bg-white p-4 sm:p-6 lg:col-span-3 lg:max-w-none">
            <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
                <h2 className="text-xl font-bold text-rail-blue">ID {rdtId}</h2>
                <RefreshButton label="Refresh Route Info" onRefresh={onRefresh} isRefreshing={isRefreshing} />
            </div>
            {refreshError && <p className="mb-3 text-sm text-red-700">{refreshError}</p>}
            <RouteStopVisualization stops={stops} />
            <div className="overflow-x-auto rounded-md border border-slate-300">
                <table className="w-full whitespace-nowrap text-left text-sm">
                    <thead className="bg-rail-blue text-white">
                        <tr>
                            <th scope="col" className="px-3 py-3 font-semibold sm:px-4">Stop #</th>
                            <th scope="col" className="px-3 py-3 font-semibold sm:px-4">Station Code</th>
                            <th scope="col" className="px-3 py-3 font-semibold sm:px-4">Arrival</th>
                            <th scope="col" className="px-3 py-3 font-semibold sm:px-4">Departure</th>
                        </tr>
                    </thead>
                    <tbody className="divide-y divide-slate-200">
                        {stops.map((stop, index) => (
                            <tr key={stop.stopId}>
                                <td className="px-3 py-3 tabular-nums sm:px-4">{index + 1}</td>
                                <td className="px-3 py-3 font-medium sm:px-4">{stop.stationCode}</td>
                                <td className="px-3 py-3 tabular-nums sm:px-4">
                                    {stop.arrivalTime ?? 'Not set'}
                                </td>
                                <td className="px-3 py-3 tabular-nums sm:px-4">
                                    {stop.departureTime ?? 'Not set'}
                                </td>
                            </tr>
                        ))}
                    </tbody>
                </table>
            </div>
        </section>
    );
}