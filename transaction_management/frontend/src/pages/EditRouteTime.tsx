import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import { fetchRoutes, type Route } from '../api/routes';
import ConfirmationDialog from '../components/ConfirmationDialog';
import PrimaryButton from '../components/PrimaryButton';
import RouteListLegend from '../components/RouteListLegend';
import RouteStopVisualization from '../components/RouteStopVisualization';

const formControlClasses = 'w-full min-w-0 rounded-md border border-slate-300 bg-white px-3 py-2 disabled:bg-slate-100';

// validation for editing arrival and departure times
function validateRouteSequence(
    route: Route, 
    selectedStop: {stopId: number; arrivalTime: string | null ; departureTime: string | null},
    newArrival: string | null,
    newDeparture: string | null
): string | null {
    
    const otherStops = route.stops
        .filter((s) => s.stopId !== selectedStop.stopId)
        .map((s) => {
            const anchor = s.arrivalTime ?? s.departureTime;
            const anchorTime = anchor ? Date.parse(anchor) : null;
            return { ...s, anchorTime };
        })

        .filter((s): s is typeof s & { anchorTime: number } => s.anchorTime !== null)
        .sort((a, b) => a.anchorTime - b.anchorTime);

    const newArrivalTime = newArrival ? Date.parse(newArrival) : null;
    const newDepartureTime = newDeparture ? Date.parse(newDeparture) : null;
    const editAnchorTime = newArrivalTime ?? selectedStop.arrivalTime ? Date.parse(newArrival ?? selectedStop.arrivalTime!) : newDepartureTime;

    if(editAnchorTime === null) return null;

    let prevStop: (typeof otherStops)[0] | null = null;
    let nextStop: (typeof otherStops)[0] | null = null;

    for (const s of otherStops){
        if (s.anchorTime <= editAnchorTime){
            prevStop = s;
        }
        else {
            nextStop = s;
            break;
        }
    }

    const gmtOptions: Intl.DateTimeFormatOptions = { 
        timeZone: 'UTC', 
        hour: '2-digit', 
        minute: '2-digit' 
    };

    if (newArrivalTime && prevStop){
        const prevLatest = Math.max(
            Date.parse(prevStop.arrivalTime ?? '0'),
            Date.parse(prevStop.departureTime ?? '0')
        );
        if (newArrivalTime < prevLatest) {
            return `Arrival cannot be before the previous stop (${prevStop.stationCode}) which ends at ${new Date(prevLatest).toLocaleTimeString([], gmtOptions)}.`;
        }
    }

    if (newDepartureTime && nextStop){
        const nextArrival = Date.parse(nextStop.arrivalTime ?? '0');
        if(nextArrival > 0 && newDepartureTime > nextArrival){
            return `Departure cannot be after the next stop (${nextStop.stationCode}) which arrives at ${new Date(nextArrival).toLocaleTimeString([], gmtOptions)}.`;
        }
    }

    return null;
}

function hasMissingTimes(route: Route) {
    return route.stops.some((stop) => stop.arrivalTime === null || stop.departureTime === null);
}

export const EditRouteTime = () => {
    const [routes, setRoutes] = useState<Route[]>([]);
    const [routeId, setRouteId] = useState('');
    const [stopId, setStopId] = useState('');
    const [error, setError] = useState('');
    const [isRefreshing, setIsRefreshing] = useState(true);
    const [refreshError, setRefreshError] = useState('');
    const [isSaving, setIsSaving] = useState(false);
    const [pendingTimes, setPendingTimes] = useState<{ arrivalTime: string | null; departureTime: string | null } | null>(null);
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

    const routesById = useMemo(() => new Map(routes.map((item) => [String(item.rdtId), item])), [routes]);
    const routesWithMissingTimes = useMemo(() => routes.filter(hasMissingTimes), [routes]);
    const matchingRoute = routesById.get(routeId.trim());
    const route = matchingRoute && hasMissingTimes(matchingRoute) ? matchingRoute : undefined;
    const stops = route?.stops ?? [];
    const stopIndex = stops.findIndex((stop) => String(stop.stopId) === stopId);
    const selectedStop = stops[stopIndex];
    // only fields that came back as null can be edited
    const timesLocked = Boolean(selectedStop?.arrivalTime && selectedStop?.departureTime);

    async function refreshRoutes() {
        if (isRefreshing || isSaving) return;

        setIsRefreshing(true);
        setRefreshError('');

        try {
            const updatedRoutes = await fetchRoutes();
            // Keep the typed route ID. Clear the selected stop if it is missing after refresh.
            const updatedRoute = updatedRoutes.find((item) => String(item.rdtId) === routeId.trim());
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

        if (!route || !selectedStop || timesLocked || isRefreshing || isSaving) return;

        const data = new FormData(event.currentTarget);
        const arrival = String(data.get('arrival') ?? '');
        const departure = String(data.get('departure') ?? '');

        if (!arrival && !departure) {
            setError('Enter at least one unset time.');
            return;
        }

        // keep the timetable wall time when sending a timestamp to Go
        const arrivalTime = selectedStop.arrivalTime ?? (arrival ? `${arrival}:00Z` : null);
        const departureTime = selectedStop.departureTime ?? (departure ? `${departure}:00Z` : null);

        if (arrivalTime && departureTime && Date.parse(departureTime) < Date.parse(arrivalTime)) {
            setError('Departure cannot be before arrival.');
            return;
        }

        const sequenceError = validateRouteSequence(route, selectedStop, arrivalTime, departureTime);

        if (sequenceError){
            setError(sequenceError);
            return;
        }

        setError('');
        // hold the proposed times until the user confirms
        setPendingTimes({ arrivalTime, departureTime });
        dialogRef.current?.showModal();
    }

    async function saveTimes() {
        if (!route || !selectedStop || !pendingTimes || timesLocked || isSaving) return;

        setIsSaving(true);
        dialogRef.current?.close();

        try {
            const response = await fetch(`/api/stops/${selectedStop.stopId}`, {
                method: 'PUT',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({
                    rdt_id: route.rdtId,
                    station_code: selectedStop.stationCode,
                    arrival_time: pendingTimes.arrivalTime,
                    departure_time: pendingTimes.departureTime,
                }),
            });
            if (!response.ok) {
                setError('Could not save the stop times.');
                return;
            }

            const result: { decision: string; data?: { arrival_time: string | null; departure_time: string | null } } = await response.json();
            if (result.decision !== 'commit' || !result.data) {
                setError('Could not confirm that the stop times were saved.');
                return;
            }

            // update the frontend route using the timestamps accepted by the server
            const { arrival_time: arrivalTime, departure_time: departureTime } = result.data;
            setRoutes((currentRoutes) => currentRoutes.map((item) => item.rdtId === route.rdtId
                ? {
                    ...item,
                    stops: item.stops.map((stop) => stop.stopId === selectedStop.stopId
                        ? { ...stop, arrivalTime, departureTime }
                        : stop),
                }
                : item,
            ));
        } catch {
            setError('Could not confirm that the stop times were saved.');
        } finally {
            setIsSaving(false);
        }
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
                <p className="mb-4">
                    The order is determined by a stop's arrival and/or departure time. Origin stops allow a null arrival time. Destination stops allow a null departure time.
                </p>

                {/** we use noValidate here because we have our own handler */}
                <form
                    noValidate
                    onChange={() => setError('')}
                    onSubmit={handleSubmit}
                    className="space-y-4 rounded-lg border border-slate-300 bg-white p-4 sm:p-6"
                >
                    <div className="max-w-xs">
                        <label htmlFor="edit-time-route" className="mb-1 block text-sm font-medium">Route</label>
                        <input
                            id="edit-time-route"
                            type="text"
                            inputMode="numeric"
                            placeholder="Enter a route ID"
                            value={routeId}
                            disabled={isRefreshing || isSaving}
                            onChange={(event) => {
                                setRouteId(event.target.value);
                                setStopId('');
                            }}
                            className={formControlClasses}
                        />
                        {routeId.trim() && !route && !isRefreshing && (!refreshError || routes.length > 0) && (
                            <p className={matchingRoute ? 'mt-1 text-sm' : 'mt-1 text-sm text-red-700'}>
                                {matchingRoute ? 'This route has no missing times.' : 'Route ID not found.'}
                            </p>
                        )}
                    </div>

                    <div className="max-w-xs">
                        <label htmlFor="edit-time-stop" className="mb-1 block text-sm font-medium">Stop</label>
                        <select
                            id="edit-time-stop"
                            value={stopId}
                            onChange={(event) => setStopId(event.target.value)}
                            disabled={!route || isRefreshing || isSaving}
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
                    <fieldset key={`${stopId}:${selectedStop?.arrivalTime ?? ""}:${selectedStop?.departureTime ?? ""}`} disabled={!selectedStop || timesLocked || isRefreshing || isSaving} className="grid min-w-0 gap-4 sm:grid-cols-2">
                        <label className="min-w-0">
                            <span className="mb-1 block text-sm font-medium">Arrival</span>
                            <input name="arrival" type="datetime-local" disabled={Boolean(selectedStop?.arrivalTime)} defaultValue={selectedStop?.arrivalTime?.slice(0, 16) ?? ''} className={formControlClasses} />
                        </label>
                        <label className="min-w-0">
                            <span className="mb-1 block text-sm font-medium">Departure</span>
                            <input name="departure" type="datetime-local" disabled={Boolean(selectedStop?.departureTime)} defaultValue={selectedStop?.departureTime?.slice(0, 16) ?? ''} className={formControlClasses} />
                        </label>
                    </fieldset>

                    <div className="flex flex-wrap items-center justify-end gap-4">
                        {error && <p className="mr-auto text-sm text-red-700">{error}</p>}
                        {timesLocked && <p className="mr-auto text-sm">This stop already has saved times.</p>}
                        <PrimaryButton type="submit" disabled={!selectedStop || timesLocked || isRefreshing || isSaving}>
                            {isSaving ? 'Saving…' : 'Save Arrival and Departure Time'}
                        </PrimaryButton>
                    </div>
                </form>
            </div>

            <RouteListLegend routes={routesWithMissingTimes} onRefresh={refreshRoutes} isRefreshing={isRefreshing} refreshError={refreshError} />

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
