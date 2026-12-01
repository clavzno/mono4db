import { useState, type FormEvent } from 'react';
import StationCodeLegend from '../components/StationCodeLegend';

const stationCodes = ['ABC', 'DEF', 'GHI', 'JKL', 'MNO', 'PQR', 'STU'];
const stopCounts = [2, 3, 4, 5, 6, 7, 8, 9, 10];
const SHOW_ERROR_PREVIEW = true;

export const MakeRoute = () => {
    const [stopCount, setStopCount] = useState(3);
    const [feedback, setFeedback] = useState<{ text: string; isError: boolean } | null>(null);

    const stopLabels = [
        'Origin',
        ...Array.from({ length: stopCount - 2 }, (_, index) => `Stop #${index + 2}`),
        'Destination',
    ];

    function handleSubmit(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();

        const codes = new FormData(event.currentTarget)
            .getAll('stationCode')
            .map((value) => String(value).trim().toUpperCase());

        if (codes.some((code) => code === '')) {
            setFeedback({ text: 'Enter a station code for every stop.', isError: true });
            return;
        }

        const unknownCode = codes.find((code) => !stationCodes.includes(code));
        if (unknownCode) {
            setFeedback({ text: `Use a station code from the legend. ${unknownCode} is not listed.`, isError: true });
            return;
        }

        setFeedback({ text: 'Station codes are valid. Saving is not connected yet.', isError: false });
    }

    const message = SHOW_ERROR_PREVIEW
        ? { text: 'Enter a station code for every stop.', isError: true }
        : feedback;

    return (
        <section className="mx-auto max-w-6xl px-4 py-6 sm:px-8">
            <div className="grid items-start gap-6 lg:grid-cols-3">
                <div className="lg:col-span-2">
                    <h1 className="mb-4 text-2xl font-bold text-rail-blue">Create a New Route</h1>
                    <p className="mb-4">
                        Set arrival and departure times on the <strong>Edit Route Time</strong> page.
                    </p>

                    <form
                        noValidate
                        onSubmit={handleSubmit}
                        onChange={() => setFeedback(null)}
                        className="space-y-4 rounded-lg border border-slate-300 bg-white p-4 sm:p-6"
                    >
                        <label className="grid gap-2 sm:grid-cols-2 sm:items-center">
                            <span className="text-sm font-medium">Number of Stops</span>
                            <select
                                value={stopCount}
                                onChange={(event) => setStopCount(Number(event.target.value))}
                                className="rounded-md border border-slate-300 bg-white px-3 py-2"
                            >
                                {stopCounts.map((count) => (
                                    <option key={count} value={count}>{count}</option>
                                ))}
                            </select>
                        </label>

                        {stopLabels.map((label) => (
                            <label key={label} className="grid gap-2 sm:grid-cols-2 sm:items-center">
                                <span className="text-sm font-medium">{label} Station Code</span>
                                <input
                                    name="stationCode"
                                    type="text"
                                    required
                                    className="min-w-0 rounded-md border border-slate-300 px-3 py-2 uppercase"
                                />
                            </label>
                        ))}

                        <div className="flex flex-wrap items-center justify-end gap-4 pt-2">
                            {message && (
                                <p className={`mr-auto text-sm ${message.isError ? 'text-red-700' : 'text-foreground'}`}>
                                    {message.text}
                                </p>
                            )}
                            <button
                                type="submit"
                                className="cursor-pointer rounded-md bg-rail-yellow px-5 py-2 font-semibold text-foreground hover:bg-yellow-400"
                            >
                                Create Route
                            </button>
                        </div>
                    </form>
                </div>

                <StationCodeLegend stationCodes={stationCodes} />
            </div>
        </section>
    );
};