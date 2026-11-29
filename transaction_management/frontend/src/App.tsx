import { useEffect, useState } from 'react';
import { Header } from './components/Header';
import { Home } from './pages/Home';
import { MakeRoute } from './pages/MakeRoute';
import { EditRouteTime } from './pages/EditRouteTime';
import { RouteIds } from './pages/RouteIds';

const pages = [
  { href: '#home', label: 'Home', Component: Home },
  { href: '#make-route', label: 'Make Route', Component: MakeRoute },
  { href: '#edit-route-time', label: 'Edit Route Time', Component: EditRouteTime },
  { href: '#route-ids', label: 'Route IDs', Component: RouteIds },
];

export const App = () => {
  const [hash, setHash] = useState(() => window.location.hash);

  useEffect(() => {
    const updateHash = () => setHash(window.location.hash);
    window.addEventListener('hashchange', updateHash);
    return () => window.removeEventListener('hashchange', updateHash);
  }, []);

  const currentPage = pages.find((page) => page.href === hash) ?? pages[0];
  const Page = currentPage.Component;

  return (
    <div className="min-h-screen bg-background text-foreground">
      <Header pages={pages} currentHref={currentPage.href} />
      <main aria-label={currentPage.label}>
        <Page />
      </main>
    </div>
  );
};
