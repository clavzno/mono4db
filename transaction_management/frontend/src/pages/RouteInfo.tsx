import { useState } from 'react';

import RouteInformationTable from '../components/RouteInformationTable';
import ExpandedRouteInformation from '../components/ExpandedRouteInformation';

const routes = [
    { rdtId: 1000, stopCount: 3, origin: 'ABC', destination: 'DEF' },
    { rdtId: 1001, stopCount: 4, origin: 'ABC', destination: 'JKL' },
    { rdtId: 1002, stopCount: 2, origin: 'GHI', destination: 'DEF' },
];

const sampleStops = [
    { stopId: 1, stationCode: 'ABC', arrivalTime: null, departureTime: '09:00' },
    { stopId: 2, stationCode: 'DEF', arrivalTime: '09:05', departureTime: '10:00' },
    { stopId: 3, stationCode: 'GHI', arrivalTime: '10:20', departureTime: '10:50' },
    { stopId: 4, stationCode: 'JKL', arrivalTime: '11:15', departureTime: null },
];

export const RouteInfo = () => {
    const [selectedRouteId, setSelectedRouteId] = useState<number | null>(null);

    return (
        <section className="mx-auto grid max-w-6xl items-start gap-6 px-4 py-6 sm:px-8 lg:grid-cols-2">
            {/** route info (clickable) */}
            <div className="min-w-0">
                <h1 className="mb-4 text-2xl font-bold text-rail-blue">
                    Route Information
                </h1>
                <p className="mb-4">Click a <strong>route ID</strong> (rdt_id) to view stop information.</p>
                <RouteInformationTable routes={routes} onSelectRoute={setSelectedRouteId} />
            </div>

            {/** expanded route info, should appear when a route is clicked. */}
            {selectedRouteId === 1001 && (
                <ExpandedRouteInformation rdtId={selectedRouteId} stops={sampleStops} />
            )}
        </section>
    );
};