type VisualizationStop = {
  stopId: number;
  stationCode: string;
  arrivalTime: string | null;
  departureTime: string | null;
};

type Props = {
  stops: VisualizationStop[];
  highlightedStopId?: number;
};

export default function RouteStopVisualization({ stops, highlightedStopId }: Props) {
  return (
    <div className="mb-6 overflow-x-auto">
      <ol className="flex">
        {stops.map((stop, index) => {
          const isFirst = index === 0;
          const isLast = index === stops.length - 1;
          const isHighlighted = stop.stopId === highlightedStopId;
          const dotColor = isFirst || isLast ? 'bg-rail-blue' : 'bg-white';
          const highlight = isHighlighted ? 'ring-4 ring-rail-yellow' : '';

          return (
            <li key={stop.stopId} className="min-w-max grow basis-24 text-center">
              <div className="mb-1 whitespace-nowrap px-2 text-xs tabular-nums text-slate-600">
                <p>Arr. {stop.arrivalTime ?? 'Not set'}</p>
                <p>Dep. {stop.departureTime ?? 'Not set'}</p>
              </div>
              <div className="flex items-center">
                <span className={`h-0.5 flex-1 ${isFirst ? '' : 'bg-rail-blue'}`} />
                <span className={`size-4 rounded-full border-2 border-rail-blue ${dotColor} ${highlight}`} />
                <span className={`h-0.5 flex-1 ${isLast ? '' : 'bg-rail-blue'}`} />
              </div>
              <span className={`mt-1 block text-sm ${isHighlighted ? 'font-bold text-rail-blue' : 'font-medium'}`}>
                {stop.stationCode}
              </span>
            </li>
          );
        })}
      </ol>
    </div>
  );
}