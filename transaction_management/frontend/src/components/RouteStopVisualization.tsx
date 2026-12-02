import type { RouteStop } from '../api/routes';
import { groupRouteStops } from '../utils/groupRouteStops';

type Props = {
  stops: RouteStop[];
  highlightedStopId?: number;
  hasKnownStopOrder?: boolean;
};

export default function RouteStopVisualization({ stops, highlightedStopId, hasKnownStopOrder = false }: Props) {
  const { timedStops, untimedStops } = groupRouteStops(stops);

  // only show a dotted gap if we know where the untimed stops go
  function hasUntimedGap(first: RouteStop, second: RouteStop) {
    if (!hasKnownStopOrder) return false;
    const firstIndex = stops.indexOf(first);
    const secondIndex = stops.indexOf(second);
    const between = stops.slice(Math.min(firstIndex, secondIndex) + 1, Math.max(firstIndex, secondIndex));
    return between.length > 0 && between.every((stop) => !stop.arrivalTime && !stop.departureTime);
  }

  return (
    <div className="mb-6">
      {/** stops with at least one time go on the route line */}
      {timedStops.length > 0 && (
        <div className="overflow-x-auto">
          <ol className="flex py-2">
            {timedStops.map((stop, index) => {
              const previousStop = timedStops[index - 1];
              const nextStop = timedStops[index + 1];
              const isHighlighted = stop.stopId === highlightedStopId;
              const isEndpoint = hasKnownStopOrder
                ? stop === stops[0] || stop === stops.at(-1)
                : !previousStop || !nextStop;
              const dotColor = isEndpoint ? 'bg-rail-blue' : 'bg-white';
              const highlight = isHighlighted ? 'ring-4 ring-rail-yellow' : '';
              const before = previousStop && (hasUntimedGap(previousStop, stop) ? 'border-dotted border-t-2' : 'border-t');
              const after = nextStop && (hasUntimedGap(stop, nextStop) ? 'border-dotted border-t-2' : 'border-t');

              return (
                <li key={stop.stopId} className="min-w-max grow basis-24 text-center">
                  {/** arrival and departure above the dot */}
                  <div className="mb-1 whitespace-nowrap px-2 text-xs tabular-nums text-slate-600">
                    <p>Arr. {stop.arrivalTime?.slice(11, 16) || stop.arrivalTime || 'Not set'}</p>
                    <p>Dep. {stop.departureTime?.slice(11, 16) || stop.departureTime || 'Not set'}</p>
                  </div>
                  {/** stop dot and the line on each side */}
                  <div className="flex items-center">
                    <span className={`flex-1 border-rail-blue ${before || ''}`} />
                    <span className={`size-4 rounded-full border-2 border-rail-blue ${dotColor} ${highlight}`} />
                    <span className={`flex-1 border-rail-blue ${after || ''}`} />
                  </div>
                  <span className={`mt-1 block text-sm ${isHighlighted ? 'font-bold text-rail-blue' : 'font-medium'}`}>
                    {stop.stationCode}
                  </span>
                </li>
              );
            })}
          </ol>
        </div>
      )}
      {/** stops with both times unset are below */}
      {untimedStops.length > 0 && (
        <div className="mt-4 border-t border-slate-200 pt-3">
          <p className="mb-2 text-sm font-medium">Stops with no times set</p>
          <ul className="flex flex-wrap gap-2">
            {untimedStops.map((stop) => (
              <li
                key={stop.stopId}
                className={`rounded-md border border-slate-300 px-2 py-1 text-sm ${stop.stopId === highlightedStopId ? 'bg-rail-yellow font-semibold' : 'bg-background'}`}
              >
                {stop.stationCode}
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}
