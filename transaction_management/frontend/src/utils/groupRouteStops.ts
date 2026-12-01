import type { RouteStop } from '../api/routes';

/* use departure if arrival is unset */
function stopTime(stop: RouteStop) {
    return stop.arrivalTime ?? stop.departureTime ?? '';
}

export function groupRouteStops(stops: RouteStop[]) {
    // keep stops with both times unset in a separate group
    const timedStops = stops.filter((stop) => stopTime(stop) !== '');
    const untimedStops = stops.filter((stop) => stopTime(stop) === '');

    // sort the timed stops before drawing the route line
    timedStops.sort((first, second) => stopTime(first).localeCompare(stopTime(second)));
    return { timedStops, untimedStops };
}
