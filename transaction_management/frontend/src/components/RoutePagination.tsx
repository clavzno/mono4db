import { Fragment } from 'react';

type Props = {
    currentPage: number;
    pageCount: number;
    onPageChange: (page: number) => void;
};

export default function RoutePagination({ currentPage, pageCount, onPageChange }: Props) {
    if (pageCount <= 1) return null;

    // keep the first and last pages available even when the route list is long
    const firstPage = Math.max(1, Math.min(currentPage - 2, pageCount - 4));
    const nearbyPages = Array.from({ length: Math.min(5, pageCount) }, (_, index) => firstPage + index);
    const pageNumbers = [...new Set([1, ...nearbyPages, pageCount])];

    return (
        <div className="mb-3 flex flex-wrap items-center gap-1">
            {pageNumbers.map((pageNumber, index) => (
                <Fragment key={pageNumber}>
                    {index > 0 && pageNumber - pageNumbers[index - 1] > 1 && (
                        <span className="px-1 text-sm text-slate-600">…</span>
                    )}
                    <button
                        type="button"
                        onClick={() => onPageChange(pageNumber)}
                        className={`min-w-8 rounded-md border border-slate-300 px-2 py-1 text-sm ${pageNumber === currentPage ? 'bg-rail-blue font-semibold text-white' : 'bg-white hover:bg-slate-100'}`}
                    >
                        {pageNumber}
                    </button>
                </Fragment>
            ))}
        </div>
    );
}
