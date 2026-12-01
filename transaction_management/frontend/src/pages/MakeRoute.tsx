import { useState, type FormEvent } from 'react';
import { createRoute } from '../api/routes';
import PrimaryButton from '../components/PrimaryButton';
import StationCodeLegend from '../components/StationCodeLegend';
import stationCodes from '../data/stationCodes.json';

const stopCounts = [2, 3, 4, 5, 6, 7, 8, 9, 10];

export const MakeRoute = () => {
    const [stopCount, setStopCount] = useState(3);
    const [isSaving, setIsSaving] = useState(false);
    const [feedback, setFeedback] = useState<{ text: string; isError: boolean } | null>(null);

    // instead of showing "origin" and "destination", show the stop #, which does not determine the order
    const stopLabels = Array.from({ length: stopCount }, (_, index) => `Stop #${index + 1}`);

    async function handleSubmit(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();
        if (isSaving) return;

        const form = event.currentTarget;
        const codes = new FormData(form)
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

        setIsSaving(true);
        setFeedback(null);

        try {
            const routeId = await createRoute(codes);
            form.reset();
            setFeedback({ text: `Route ${routeId} created. Set its times on Edit Route Time.`, isError: false });
        } catch (error) {
            setFeedback({
                text: error instanceof Error ? error.message : 'Could not confirm that the route was created.',
                isError: true,
            });
        } finally {
            setIsSaving(false);
        }
    }

    return (
        <section className="mx-auto max-w-6xl px-4 py-6 sm:px-8">
            <div className="grid items-start gap-6 lg:grid-cols-3">
                <div className="lg:col-span-2">
                    <h1 className="mb-4 text-2xl font-bold text-rail-blue">Create a New Route</h1>
                    <p className="mb-4">
                        Stop order is determined by the arrival_time or departure_time of the stop. Set them in the <strong>Edit Route Time</strong> page. They can only be set once.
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
                                disabled={isSaving}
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
                                    disabled={isSaving}
                                    list="make-route-station-codes"
                                    type="text"
                                    required
                                    className="min-w-0 rounded-md border border-slate-300 px-3 py-2 uppercase"
                                />
                            </label>
                        ))}

                        <datalist id="make-route-station-codes">
                            {stationCodes.map((code) => <option key={code} value={code} />)}
                        </datalist>

                        <div className="flex flex-wrap items-center justify-end gap-4 pt-2">
                            {feedback && (
                                <p className={`mr-auto text-sm ${feedback.isError ? 'text-red-700' : 'text-foreground'}`}>
                                    {feedback.text}
                                </p>
                            )}
                            <PrimaryButton type="submit" disabled={isSaving}>{isSaving ? 'Creating…' : 'Create Route'}</PrimaryButton>
                        </div>
                    </form>
                </div>

                <StationCodeLegend stationCodes={stationCodes} />
            </div>
        </section>
    );
};