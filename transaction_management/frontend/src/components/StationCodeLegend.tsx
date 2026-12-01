type Props = {
    stationCodes: string[];
};

export default function StationCodeLegend({ stationCodes }: Props) {
    return (
        <aside className="rounded-lg border border-slate-300 bg-white p-4">
            <h2 className="mb-3 text-lg font-semibold text-rail-blue">
                List of Station Codes
            </h2>

            <ul className="space-y-2">
                {stationCodes.map((code) => (
                    <li key={code} className="rounded-md border border-slate-300 py-2 text-center text-sm">
                        {code}
                    </li>
                ))}
            </ul>
        </aside>
    );
}