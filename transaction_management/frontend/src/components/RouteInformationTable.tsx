type RouteSummary = {
    rdtId: number;
    stopCount: number;
    origin: string;
    destination: string;
};

type Props = {
    routes: RouteSummary[];
    onSelectRoute: (rdtId: number) => void;
};

export default function RouteInformationTable({ routes, onSelectRoute }: Props) {
    return (
        <div className="max-w-xl overflow-x-auto rounded-lg border border-slate-300 bg-white">
            {/** table header */}
            <table className="w-full whitespace-nowrap text-left text-sm">
                <thead className="bg-rail-blue text-white">
                    <tr>
                        <th scope="col" className="px-3 py-3 sm:px-4 font-semibold">RDT ID</th>
                        <th scope="col" className="px-3 py-3 sm:px-4 font-semibold">Stops</th>
                        <th scope="col" className="px-3 py-3 sm:px-4 font-semibold">Origin</th>
                        <th scope="col" className="px-3 py-3 sm:px-4 font-semibold">Destination</th>
                    </tr>
                </thead>
                <tbody className="divide-y divide-slate-200">
                    {routes.map((route) => (
                        <tr key={route.rdtId}>
                            {/** clickable id */}
                            <td className="px-3 py-3 sm:px-4">
                                <button
                                    type="button"
                                    onClick={() => onSelectRoute(route.rdtId)}
                                    className="cursor-pointer font-semibold text-rail-blue underline hover:no-underline"
                                >
                                    {route.rdtId}
                                </button>
                            </td>
                            <td className="px-3 py-3 sm:px-4">{route.stopCount}</td>
                            <td className="px-3 py-3 sm:px-4">{route.origin}</td>
                            <td className="px-3 py-3 sm:px-4">{route.destination}</td>
                        </tr>
                    ))}
                </tbody>
            </table>
        </div>
    );
}