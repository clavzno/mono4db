type NavigationPage = {
  href: string;
  label: string;
};

type HeaderProps = {
  pages: readonly NavigationPage[];
  currentHref: string;
};

export const Header = ({ pages, currentHref }: HeaderProps) => (
  <header className="bg-rail-blue text-white">
    <nav aria-label="Main navigation" className="mx-auto flex max-w-6xl flex-wrap gap-x-5 px-4 sm:gap-x-8 sm:px-8">
      {pages.map((page) => (
        <a
          key={page.href}
          href={page.href}
          aria-current={page.href === currentHref ? 'page' : undefined}
          className="border-b-4 border-transparent py-3 text-sm font-semibold hover:text-rail-yellow focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-rail-yellow aria-[current=page]:border-rail-yellow"
        >
          {page.label}
        </a>
      ))}
    </nav>
  </header>
);
