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
    <nav className="mx-auto flex max-w-6xl flex-wrap gap-x-5 px-4 sm:gap-x-8 sm:px-8">
      {pages.map((page) => (
        <a
          key={page.href}
          href={page.href}
          className={`border-b-4 py-3 text-sm font-semibold hover:text-rail-yellow focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-rail-yellow ${page.href === currentHref ? 'border-rail-yellow' : 'border-transparent'}`}
        >
          {page.label}
        </a>
      ))}
    </nav>
  </header>
);
