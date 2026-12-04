export type RouteStop = {
    stopId: number;
    stationCode: string;
    arrivalTime: string | null;
    departureTime: string | null;
};

export type Route = {
    rdtId: number;
    stops: RouteStop[];
};

type RoutesResponse = {
    data: {
        rdt_id: number;
        stops: {
            stop_id: number;
            station_code: string;
            arrival_time: string | null;
            departure_time: string | null;
        }[];
    }[];
};

export async function fetchRoutes(signal?: AbortSignal): Promise<Route[]> {
    let status: number | undefined;

    try {
        const response = await fetch('/api/routes', { cache: 'no-store', signal });
        status = response.status;
        if (!response.ok) throw new Error();

        const { data }: RoutesResponse = await response.json();
        return data.map((route) => ({
            rdtId: route.rdt_id,
            stops: route.stops.map((stop) => ({
                stopId: stop.stop_id,
                stationCode: stop.station_code,
                arrivalTime: stop.arrival_time,
                departureTime: stop.departure_time,
            })),
        }));
    } catch {
        throw new Error(status === 404
            ? "Route refresh is not available yet."
            : "Could not refresh routes. Try again.");
    }
}

export async function createRoute(stationCodes: string[]): Promise<number> {
    let status: number | undefined;

    try {
        const response = await fetch('/api/routes', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ station_codes: stationCodes }),
        });
        status = response.status;
        if (!response.ok) throw new Error();

        const result: { data?: { rdt_id?: number } } = await response.json();
        const routeId = result.data?.rdt_id;
        if (typeof routeId !== 'number' || !Number.isSafeInteger(routeId) || routeId <= 0) {
            throw new Error();
        }
        return routeId;
    } catch {
        throw new Error(status === 404 || status === 405 || status === 501
            ? "Route creation is not available yet."
            : "Could not confirm that the route was created.");
    }
}
