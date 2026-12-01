type Props = {
    stationCodes: string[];
};

// this just reads from the JSON nalang because these never actually change
export default function StationCodeLegend({ stationCodes }: Props) {
    return (
        <aside className="rounded-lg border border-slate-300 bg-white p-4">
            <h2 className="mb-3 text-lg font-semibold text-rail-blue">
                List of Station Codes
            </h2>

            <ul className="grid max-h-96 grid-cols-2 gap-2 overflow-y-auto">
                {stationCodes.map((code) => (
                    <li key={code} className="rounded-md border border-slate-300 py-2 text-center text-sm">
                        {code}
                    </li>
                ))}
            </ul>
        </aside>
    );
}