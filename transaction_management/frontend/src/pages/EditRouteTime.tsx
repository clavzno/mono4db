import { useEffect, useRef, useState, type FormEvent } from 'react';
import { fetchRoutes, type Route } from '../api/routes';
import ConfirmationDialog from '../components/ConfirmationDialog';
import PrimaryButton from '../components/PrimaryButton';
import RouteListLegend from '../components/RouteListLegend';
import RouteStopVisualization from '../components/RouteStopVisualization';

const formControlClasses = 'w-full min-w-0 rounded-md border border-slate-300 bg-white px-3 py-2 disabled:bg-slate-100';

export const EditRouteTime = () => {
    const [routes, setRoutes] = useState<Route[]>([]);
    const [routeId, setRouteId] = useState('');
    const [stopId, setStopId] = useState('');
    const [error, setError] = useState('');
    const [isRefreshing, setIsRefreshing] = useState(true);
    const [refreshError, setRefreshError] = useState('');
    const [pendingTimes, setPendingTimes] = useState<{ arrivalTime: string; departureTime: string } | null>(null);
    const dialogRef = useRef<HTMLDialogElement>(null);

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

    const route = routes.find((item) => String(item.rdtId) === routeId);
    const stops = route?.stops ?? [];
    const stopIndex = stops.findIndex((stop) => String(stop.stopId) === stopId);
    const selectedStop = stops[stopIndex];
    // lock the form if either time has already been set
    const timesLocked = Boolean(selectedStop?.arrivalTime || selectedStop?.departureTime);

    async function refreshRoutes() {
        if (isRefreshing) return;

        setIsRefreshing(true);
        setRefreshError('');

        try {
            const updatedRoutes = await fetchRoutes();
            // keep the selection if the route and stop still exist
            const updatedRoute = updatedRoutes.find((item) => String(item.rdtId) === routeId);
            if (!updatedRoute) setRouteId('');
            if (!updatedRoute?.stops.some((stop) => String(stop.stopId) === stopId)) setStopId('');
            setRoutes(updatedRoutes);
        } catch (error) {
            setRefreshError(error instanceof Error ? error.message : 'Could not refresh routes. Try again.');
        } finally {
            setIsRefreshing(false);
        }
    }

    function handleSubmit(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();

        if (!selectedStop || timesLocked || isRefreshing) return;

        const data = new FormData(event.currentTarget);
        const arrivalTime = String(data.get('arrival') ?? '');
        const departureTime = String(data.get('departure') ?? '');
        // check the departure of the previous stop in the supplied route order
        const previousDeparture = stops[stopIndex - 1]?.departureTime;

        if (!arrivalTime || !departureTime) {
            setError("Enter both arrival and departure times.");
            return;
        }

        if (departureTime < arrivalTime) {
            setError("Departure cannot be before arrival.");
            return;
        }

        if (previousDeparture && arrivalTime < previousDeparture) {
            setError(`Arrival at stop ${stopIndex + 1} cannot be before departure from stop ${stopIndex}.`);
            return;
        }

        setError('');
        // hold both times until the user confirms
        setPendingTimes({ arrivalTime, departureTime });
        dialogRef.current?.showModal();
    }

    function saveTimes() {
        if (!route || !selectedStop || !pendingTimes || timesLocked) return;

        // update the frontend route data after confirmation
        setRoutes((currentRoutes) =>
            currentRoutes.map((item) =>
                item.rdtId === route.rdtId ? {
                    ...item,
                    stops: item.stops.map((stop) =>
                        stop.stopId === selectedStop.stopId ? { ...stop, ...pendingTimes } : stop,
                    )
                } : item,
            )
        );

        dialogRef.current?.close();
    }

    return (
        <section className="mx-auto grid max-w-6xl items-start gap-6 px-4 py-6 sm:px-8 lg:grid-cols-3">
            <div className="min-w-0 lg:col-span-2">
                <h1 className="mb-4 text-2xl font-bold text-rail-blue">Edit Route Time</h1>

                {/** show the route line once a route is selected */}
                {route && (
                    <div className="mb-4 rounded-lg border border-slate-300 bg-white px-3 pt-4">
                        <RouteStopVisualization
                            stops={stops}
                            highlightedStopId={selectedStop?.stopId}
                        />
                    </div>
                )}

                <p className="mb-4">Timestamps <strong>cannot be edited</strong> after setting them.</p>

                {/** we use noValidate here because we have our own handler */}
                <form
                    noValidate
                    onChange={() => setError('')}
                    onSubmit={handleSubmit}
                    className="space-y-4 rounded-lg border border-slate-300 bg-white p-4 sm:p-6"
                >
                    <div className="max-w-xs">
                        <label htmlFor="edit-time-route" className="mb-1 block text-sm font-medium">Route</label>
                        <select
                            id="edit-time-route"
                            value={routeId}
                            disabled={isRefreshing}
                            onChange={(event) => {
                                setRouteId(event.target.value);
                                setStopId('');
                            }}
                            className={formControlClasses}
                        >
                            <option value="">Select a route</option>
                            {routes.map((item) => (
                                <option key={item.rdtId} value={item.rdtId}>{item.rdtId}</option>
                            ))}
                        </select>
                    </div>

                    <div className="max-w-xs">
                        <label htmlFor="edit-time-stop" className="mb-1 block text-sm font-medium">Stop</label>
                        <select
                            id="edit-time-stop"
                            value={stopId}
                            onChange={(event) => setStopId(event.target.value)}
                            disabled={!route || isRefreshing}
                            className={formControlClasses}
                        >
                            <option value="">Select a stop</option>
                            {stops.map((stop, index) => (
                                <option key={stop.stopId} value={stop.stopId}>
                                    {index + 1}. {stop.stationCode}
                                </option>
                            ))}
                        </select>
                    </div>

                    {/** reset both fields when the selected stop or its saved times change */}
                    <fieldset key={`${stopId}:${selectedStop?.arrivalTime ?? ""}:${selectedStop?.departureTime ?? ""}`} disabled={!selectedStop || timesLocked || isRefreshing} className="grid min-w-0 gap-4 sm:grid-cols-2">
                        <label className="min-w-0">
                            <span className="mb-1 block text-sm font-medium">Arrival</span>
                            <input name="arrival" type="datetime-local" required defaultValue={selectedStop?.arrivalTime ?? ''} className={formControlClasses} />
                        </label>
                        <label className="min-w-0">
                            <span className="mb-1 block text-sm font-medium">Departure</span>
                            <input name="departure" type="datetime-local" required defaultValue={selectedStop?.departureTime ?? ''} className={formControlClasses} />
                        </label>
                    </fieldset>

                    <div className="flex flex-wrap items-center justify-end gap-4">
                        {error && <p className="mr-auto text-sm text-red-700">{error}</p>}
                        {timesLocked && <p className="mr-auto text-sm">This stop already has saved times.</p>}
                        <PrimaryButton type="submit" disabled={!selectedStop || timesLocked || isRefreshing}>
                            Save Arrival and Departure Time
                        </PrimaryButton>
                    </div>
                </form>
            </div>

            <RouteListLegend routes={routes} onRefresh={refreshRoutes} isRefreshing={isRefreshing} refreshError={refreshError} />

            <ConfirmationDialog
                dialogRef={dialogRef}
                onClose={() => setPendingTimes(null)}
                onConfirm={saveTimes}
            >
                Timestamps cannot be edited after setting them.
            </ConfirmationDialog>
        </section>
    );
};
