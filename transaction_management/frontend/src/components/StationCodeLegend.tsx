import { useState } from 'react';

type Props = {
    stationCodes: string[];
};

// this just reads from the JSON nalang because these never actually change
export default function StationCodeLegend({ stationCodes }: Props) {
    const [search, setSearch] = useState('');
    const query = search.trim().toUpperCase();
    const matchingCodes = stationCodes.filter((code) => code.toUpperCase().includes(query));

    return (
        <aside className="rounded-lg border border-slate-300 bg-white p-4">
            <h2 className="mb-3 text-lg font-semibold text-rail-blue">
                List of Station Codes
            </h2>

            <label className="mb-3 block text-sm font-medium">
                Search station codes
                <input
                    type="search"
                    value={search}
                    onChange={(event) => setSearch(event.target.value)}
                    className="mt-1 block w-full rounded-md border border-slate-300 px-3 py-2 text-sm"
                />
            </label>

            {matchingCodes.length > 0 ? (
                <ul className="grid max-h-96 grid-cols-2 gap-2 overflow-y-auto">
                    {matchingCodes.map((code) => (
                        <li key={code} className="rounded-md border border-slate-300 py-2 text-center text-sm">
                            {code}
                        </li>
                    ))}
                </ul>
            ) : (
                <p className="text-sm text-slate-600">No matching station codes.</p>
            )}
        </aside>
    );
}